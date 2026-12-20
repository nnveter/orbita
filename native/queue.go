package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const leaseTTL = 30 * time.Second
const maxModule = 8 << 20
const maxOutput = 64 << 10

var safeName = regexp.MustCompile("^[\\p{L}0-9._-]{1,64}$")

type Resources struct{ CPU, MiB int }

func (r Resources) valid() bool           { return r.CPU >= 1 && r.CPU <= 4096 && r.MiB >= 128 && r.MiB <= 1<<30 }
func (r Resources) fits(c Resources) bool { return r.CPU <= c.CPU && r.MiB <= c.MiB }

type Task struct {
	Stream *source `json:",omitempty"`
	Resources
	Name, Kind, Target, Profile, Input, Module string
	Timeout                                    int
	Steps                                      int64
	GPU                                        bool
}

func (t Task) valid() bool {
	if !t.Resources.valid() || len(t.Name) > 160 || t.Timeout < 0 || t.Timeout > 86400 || t.Target != "" && !safeName.MatchString(t.Target) {
		return false
	}
	switch t.Kind {
	case "", "pi":
		return t.Steps >= int64(t.CPU) && t.Steps <= 10_000_000_000 && !t.GPU && t.Module == ""
	case "wasm":
		return len(t.Module) == 64 && safeName.MatchString(t.Module) && !t.GPU && t.CPU == 1
	case "local":
		return safeName.MatchString(t.Profile) && t.Module == ""
	}
	return false
}

type Result struct {
	Pi            float64
	Output, Error string
	DurationMS    int64
}
type Job struct {
	InputBytes int64  `json:",omitempty"`
	Plan       *Plan  `json:",omitempty"`
	Parent     string `json:",omitempty"`
	Index      int    `json:",omitempty"`
	Task
	ID, Worker, State string
	Created, Finished int64
	Result
}
type Node struct {
	InputStream bool
	Resources
	Name, OS, Session string
	Profiles          []string
	GPU               string
	UsedCPU, UsedMiB  float64
}
type Poll struct {
	Node
	Results map[string]Result
}
type lease struct {
	Owner          string
	Until, Started time.Time
}
type presence struct {
	Node
	Seen time.Time
	Key  string
}
type database struct {
	Jobs   []Job
	Keys   map[string]string
	Paused map[string]bool
}
type queue struct {
	sync.Mutex
	file string
	database
	leases map[string]lease
	nodes  map[string]presence
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func openQueue(file string) (*queue, error) {
	q := &queue{file: file, database: database{[]Job{}, map[string]string{}, map[string]bool{}}, leases: map[string]lease{}, nodes: map[string]presence{}}
	b, e := os.ReadFile(file)
	if errors.Is(e, os.ErrNotExist) {
		return q, q.save(q.database)
	}
	if e != nil {
		return nil, e
	}
	if strings.HasPrefix(strings.TrimSpace(string(b)), "[") {
		if e = json.Unmarshal(b, &q.Jobs); e != nil {
			return nil, e
		}
		for i := range q.Jobs {
			j := &q.Jobs[i]
			j.Kind = "pi"
			j.Timeout = 300
			j.Name = "π"
			j.State = "pending"
			if j.Pi != 0 {
				j.State = "done"
			}
		}
	} else if e = json.Unmarshal(b, &q.database); e != nil {
		return nil, e
	}
	if q.Keys == nil || q.Paused == nil {
		return nil, errors.New("invalid database")
	}
	return q, nil
}
func atomicWrite(file string, data []byte) error {
	f, e := os.CreateTemp(filepath.Dir(file), ".queue-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e == nil {
		e = os.Rename(f.Name(), file)
	}
	return e
}
func (q *queue) save(db database) error {
	data, e := json.Marshal(db)
	if e != nil {
		return e
	}
	if e = atomicWrite(q.file, data); e == nil {
		q.database = db
	}
	return e
}
func (q *queue) expire(now time.Time) {
	for id, l := range q.leases {
		if !l.Until.After(now) {
			delete(q.leases, id)
		}
	}
	for id, p := range q.nodes {
		if !p.Seen.Add(leaseTTL).After(now) {
			delete(q.nodes, id)
		}
	}
}
func (q *queue) poll(p Poll, now time.Time, key string) ([]Job, error) {
	for session, old := range q.nodes {
		if (old.Name == p.Name && session != p.Session) || (session == p.Session && (old.Key != key || old.Name != p.Name || old.Resources != p.Resources)) {
			return nil, bad("Имя устройства уже занято. После отключения подождите 30 секунд.")
		}
	}
	q.nodes[p.Session] = presence{p.Node, now, key}
	if len(p.Results) > 0 {
		db := q.database
		db.Jobs = nil
		for i, j := range q.Jobs {
			r, ok := p.Results[j.ID]
			if !ok || q.leases[j.ID].Owner != p.Session || j.State != "pending" {
				continue
			}
			if len(r.Output) > maxOutput*2 || len(r.Error) > 8192 || r.DurationMS < 0 {
				return nil, bad("invalid result")
			}
			if db.Jobs == nil {
				db.Jobs = slices.Clone(q.Jobs)
			}
			if j.Kind == "pi" && r.Error == "" && (r.Pi < 3 || r.Pi > 4) {
				r.Error = "invalid pi"
			}
			j.State = "done"
			if r.Error != "" {
				j.State = "failed"
			}
			j.Result = r
			j.Worker = p.Name
			j.Finished = now.Unix()
			db.Jobs[i] = j
		}
		if db.Jobs != nil {
			q.finishGroups(&db, now)
			if err := q.save(db); err != nil {
				return nil, err
			}
		}
	}
	// Group budgets span all machines. Outstanding leases survive heartbeats.
	type limit struct {
		left    int
		started bool
		busy    map[string]bool
	}
	limits := map[string]*limit{}
	for _, j := range q.Jobs {
		if j.Plan != nil && j.State == "pending" {
			limits[j.ID] = &limit{left: min(j.CPU, j.MiB/j.Plan.PartMiB), busy: map[string]bool{}}
		}
	}
	for _, part := range q.Jobs {
		if g := limits[part.Parent]; g != nil {
			if part.State == "done" {
				g.started = true
			}
			if l, ok := q.leases[part.ID]; ok && part.State == "pending" {
				g.left--
				g.busy[l.Owner] = true
			}
		}
	}
	free := p.Resources
	gpu := p.GPU != ""
	assigned := []Job{}
	take := func(j Job) {
		l := q.leases[j.ID]
		if l.Owner == "" {
			l.Started = now
		}
		l.Owner = p.Session
		l.Until = now.Add(leaseTTL)
		q.leases[j.ID] = l
		free.CPU -= j.CPU
		free.MiB -= j.MiB
		if j.GPU {
			gpu = false
		}
		assigned = append(assigned, j)
	}
	for _, j := range q.Jobs {
		if j.State != "pending" {
			delete(q.leases, j.ID)
			continue
		}
		if q.leases[j.ID].Owner == p.Session {
			take(j)
		}
	}
	if !q.Paused[p.Name] {
		for _, j := range q.Jobs {
			if len(assigned) >= 32 {
				break
			}
			if j.Stream != nil && !p.InputStream {
				continue
			}
			if j.Plan != nil || j.State != "pending" || q.leases[j.ID].Owner != "" || j.Target != "" && j.Target != p.Name || !j.Resources.fits(free) || j.GPU && !gpu {
				continue
			}
			if j.Kind == "local" && !slices.Contains(p.Profiles, j.Profile) {
				continue
			}
			if j.Parent != "" {
				g := limits[j.Parent]
				if g == nil || g.left <= 0 {
					continue
				}
				// Leave room in the first wave for other eligible machines to poll.
				if !g.started && g.busy[p.Session] && now.Unix()-j.Created < 3 {
					reserve := 0
					for id, n := range q.nodes {
						if (j.Stream == nil || n.InputStream) && !g.busy[id] && !q.Paused[n.Name] && (j.Target == "" || j.Target == n.Name) && j.Resources.fits(n.Resources) && (!j.GPU || n.GPU != "") && (j.Kind != "local" || slices.Contains(n.Profiles, j.Profile)) {
							reserve++
						}
					}
					if g.left <= reserve {
						continue
					}
				}
				g.left--
				g.busy[p.Session] = true
			}
			take(j)
		}
	}
	return assigned, nil
}

type nodeStatus struct {
	Name, OS, GPU                string
	Profiles                     []string
	Total, Free                  Resources
	UsedCPU, UsedMiB             float64
	Seen                         int64
	Paused, GPUFree, InputStream bool
}
type summary struct {
	Progress
	Job
	Started int64
}

func (q *queue) status() any {
	nodes := map[string]*nodeStatus{}
	list := []*nodeStatus{}
	for session, p := range q.nodes {
		n := &nodeStatus{p.Name, p.OS, p.GPU, p.Profiles, p.Resources, p.Resources, p.UsedCPU, p.UsedMiB, p.Seen.Unix(), q.Paused[p.Name], p.GPU != "", p.InputStream}
		nodes[session] = n
		list = append(list, n)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	jobs := []summary{}
	groups := byGroup(q.Jobs)
	for _, j := range q.Jobs {
		j.Input = ""
		j.Output = ""
		var start int64
		if l, ok := q.leases[j.ID]; ok {
			if n := nodes[l.Owner]; n != nil {
				start = l.Started.Unix()
				j.State = "running"
				j.Worker = n.Name
				n.Free.CPU -= j.CPU
				n.Free.MiB -= j.MiB
				if j.GPU {
					n.GPUFree = false
				}
			}
		}
		if j.Parent != "" {
			continue
		}
		var progress Progress
		if j.Plan != nil {
			v := q.groupView(j, groups[j.ID], false)
			j = v.Job
			progress = v.Progress
			start = j.Created
		}
		jobs = append(jobs, summary{progress, j, start})
	}
	keys := []string{}
	for k := range q.Keys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return map[string]any{"Nodes": list, "Jobs": jobs, "Keys": keys}
}
