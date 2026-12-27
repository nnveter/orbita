package main

// What Main knows about runs: their attempts, live reports, logs and
// checkpoints.

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const maxTries = 30

// attempt is one try to run a task or part.
type attempt struct {
	Worker            string `json:",omitempty"`
	Started, Finished int64
	MS                int64   `json:",omitempty"`
	Kind              string  `json:",omitempty"` // failureKinds, "" when it succeeded
	Error             string  `json:",omitempty"`
	Why               string  `json:",omitempty"` // this device
	Use               *runUse `json:",omitempty"`
	From              string  `json:",omitempty"` // checkpoint it went on from
}

func (j *Job) trimTries() {
	if n := len(j.Tries); n > maxTries {
		j.Tries = j.Tries[n-maxTries:]
	}
}

// checkpoint is the last complete state a program saved.
type checkpoint struct {
	File, Name string
	At, Size   int64
	Key        string // of the program, parameters and data it belongs to
}

// liveRun is what a running program reported.
type liveRun struct {
	runReport
	Use runUse `json:"use"`
	at  time.Time
}

// checkpointKey changes with anything that would make a state useless.
func (q *queue) checkpointKey(j Job) string {
	env := map[string]string{}
	for k, v := range j.Env {
		if k != "CLUSTER_TRIAL" {
			env[k] = v
		}
	}
	files := []string{}
	for _, a := range q.allAttached(j) {
		files = append(files, a.Name+"="+a.File)
	}
	slices.Sort(files)
	stream := ""
	if j.Stream != nil {
		stream = j.Stream.ID
	}
	b, _ := json.Marshal([]any{j.Kind, j.Module, j.Command, j.Image, j.Args, j.Profile, j.Folder, j.Setup, j.Input, stream, j.Blob, j.Slice, j.Vars, env, files, j.Packages})
	return digest(b)
}

// guessKind sorts errors of agents that do not say what went wrong.
func guessKind(r Result) string {
	switch e := r.Error; {
	case e == "" || r.Fail != "":
		return r.Fail
	case strings.Contains(e, "тайм-аут") || strings.Contains(e, "deadline exceeded"):
		return "timeout"
	case strings.Contains(e, "входные данные недоступны") || strings.Contains(e, "кусок файла недоступен") || strings.Contains(e, "не удалось загрузить модуль"):
		return "network"
	case strings.Contains(e, "библиотеки Python") || strings.Contains(e, "executable file not found") || strings.Contains(e, "не выполняет загружаемый код"):
		return "environment"
	case strings.Contains(e, noRoomText) || strings.Contains(e, "exit status 137") || noMemory.MatchString(e):
		return "resources"
	}
	return "program"
}

// retryable tells whether another try makes sense by the rules of the task.
func (t Task) retryable(kind string) bool {
	return t.Retry == nil || len(t.Retry.On) == 0 || slices.Contains(t.Retry.On, kind)
}

// retryAt spaces attempts out: the delay doubles, up to an hour.
func (t Task) retryAt(attempts int, now time.Time) int64 {
	if t.Retry == nil || t.Retry.Delay == 0 {
		return 0
	}
	d := t.Retry.Delay
	for range min(attempts-1, 12) {
		d *= 2
	}
	return now.Unix() + int64(min(d, max(3600, t.Retry.Delay)))
}

// loseLeases notes devices that went away in the middle of a run. Called
// with q locked, before the leases are dropped.
func (q *queue) loseLeases(ids []string, now time.Time) {
	var db *database
	for _, id := range ids {
		i := q.position(id)
		if i < 0 || q.Jobs[i].State != "pending" {
			continue
		}
		if db == nil {
			c := q.edit()
			db = &c
		}
		l := q.leases[id]
		j := db.touch(i)
		name := q.nodes[l.Owner].Name
		if name == "" {
			name = q.lastNames[l.Owner]
		}
		if j.Spec == "" && j.Retry != nil && (len(j.Retry.On) > 0 || j.Retries > 0) {
			// The task says itself which errors are worth another try and when:
			// a lost device is one of them, counted once like any other.
			q.settle(db, i, Result{Error: "Main: устройство " + name + " перестало отвечать", Fail: "agent"}, name, now)
			continue
		}
		try := attempt{Worker: name, Started: l.Started.Unix(), Finished: now.Unix(), Kind: "agent", Error: "устройство перестало отвечать", Why: l.Why}
		if x, ok := q.live[id]; ok {
			use := x.Use
			try.Use = &use
			q.addMoved(db, j, use)
		}
		j.Tries = append(slices.Clone(j.Tries), try)
		j.trimTries()
	}
	if db != nil {
		q.finishGroups(db, now)
		q.logErr(q.save(*db))
	}
}

/* From agents */

// leasedJob checks that a device may speak about a run. It takes the lock.
func (q *queue) leasedJob(r *http.Request, key string) (Job, lease, bool) {
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	defer q.Unlock()
	j, ok := q.find(r.URL.Query().Get("job"))
	l := q.leases[j.ID]
	return j, l, ok && j.State == "pending" && l.Owner == session && session != "" && q.nodes[session].Key == key
}

func (q *queue) runAgent(w http.ResponseWriter, r *http.Request, what, key string) {
	j, l, ok := q.leasedJob(r, key)
	if !ok {
		http.Error(w, "Задача не найдена", http.StatusForbidden)
		return
	}
	switch what {
	case "run-log":
		b, err := readAllLimit(r.Body, 512<<10)
		if err != nil {
			http.Error(w, "Фрагмент журнала больше 512 КиБ", http.StatusBadRequest)
			return
		}
		if err := q.appendRunLog(j.ID, l.Started, b); err != nil {
			log.Print(err)
			http.Error(w, "Не удалось сохранить журнал", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "run-report":
		var x liveRun
		if json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&x) != nil || len(x.Metrics) > maxMetrics || len(x.Step) > 1000 || len(x.Message) > 5000 {
			http.Error(w, "Некорректный отчёт", http.StatusBadRequest)
			return
		}
		x.at = time.Now()
		q.Lock()
		if q.live == nil {
			q.live = map[string]liveRun{}
		}
		q.live[j.ID] = x
		q.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "run-files", "run-file", "run-put", "run-remove", "run-move":
		q.mountAgent(w, r, what, j)
	case "run-checkpoint":
		q.receiveCheckpoint(w, r, j)
	}
}

func (q *queue) receiveCheckpoint(w http.ResponseWriter, r *http.Request, j Job) {
	name := r.URL.Query().Get("name")
	if !j.Checkpoints || !safeName.MatchString(name) {
		http.Error(w, "Контрольные точки для задачи не включены", http.StatusBadRequest)
		return
	}
	q.Lock()
	limit := q.storageLimit(j.Owner)
	key := q.checkpointKey(j)
	q.Unlock()
	if limit <= 0 || r.ContentLength > limit {
		http.Error(w, "Превышен лимит хранилища учётной записи", http.StatusBadRequest)
		return
	}
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	part := ""
	if j.Index > 0 {
		part = fmt.Sprintf("-%04d", j.Index)
	}
	f := StoredFile{ID: randomID(), Name: path.Join(own(checkpointFolder), j.root()+part, name+".zip"), Owner: j.Owner, Replicas: 2, Created: time.Now().Unix()}
	out, err := q.upload(r.Context(), r.Body, f, chunkSize(r.ContentLength, 0), limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q.Lock()
	i := q.position(j.ID)
	old := ""
	if i >= 0 && q.Jobs[i].State == "pending" {
		db := q.edit()
		db.touch(i)
		if c := db.Jobs[i].Checkpoint; c != nil {
			old = c.File
		}
		db.Jobs[i].Checkpoint = &checkpoint{File: out.ID, Name: name, At: time.Now().Unix(), Size: out.Size, Key: key}
		if err = q.save(db); err == nil && old != "" && old != out.ID {
			// Only now is the previous one useless.
			db := q.database
			if q.removeFiles(&db, func(f StoredFile) bool { return f.ID == old && !q.checkpointUsed(old) }) > 0 {
				q.logErr(q.save(db))
			}
		}
	}
	q.Unlock()
	if err != nil {
		http.Error(w, "Не удалось сохранить", http.StatusInternalServerError)
		return
	}
	q.kickStorage()
	writeReply(w, map[string]string{"File": out.ID}, nil)
}

const checkpointFolder = "Контрольные точки"

// checkpointUsed: a repeated task may go on from the state of another.
func (q *queue) checkpointUsed(file string) bool {
	return slices.ContainsFunc(q.Jobs, func(j Job) bool { return j.Checkpoint != nil && j.Checkpoint.File == file })
}

/* Logs: one file for an attempt, a JSON line for a line */

func (q *queue) runLogPrefix(job string) string { return q.file + ".runlog." + job + "." }

func (q *queue) appendRunLog(job string, started time.Time, b []byte) error {
	logMu.Lock()
	defer logMu.Unlock()
	file := q.runLogPrefix(job) + strconv.FormatInt(started.Unix(), 10)
	size := int64(0)
	if info, err := os.Stat(file); err == nil {
		size = info.Size()
	}
	limit := int64(maxRunLog)
	if n := q.logLimit.Load(); n > 0 {
		limit = n
	}
	if size >= limit {
		return nil
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(sc.Bytes(), &l) != nil || !slices.Contains([]string{"out", "err", "sys", "event"}, l.S) {
			continue
		}
		x, _ := json.Marshal(l)
		if size+int64(out.Len()+len(x)) > limit {
			x, _ = json.Marshal(logLine{T: time.Now().UnixMilli(), S: "sys", M: fmt.Sprintf("Журнал сокращён: превышен объём %d МиБ", limit>>20)})
			out.Write(x)
			out.WriteString(strings.Repeat(" ", int(max(0, limit-size-int64(out.Len())))) + "\n") // the file counts as full
			break
		}
		out.Write(x)
		out.WriteByte('\n')
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(out.Bytes())
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}

// removeRunLogs deletes the logs of tasks in one walk over the folder, which
// may hold those of a hundred thousand others.
func (q *queue) removeRunLogs(jobs ...string) {
	if len(jobs) == 0 {
		return
	}
	gone := make(map[string]bool, len(jobs))
	for _, id := range jobs {
		gone[id] = true
	}
	dir, base := filepath.Dir(q.file), filepath.Base(q.file)+".runlog."
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		// The name ends with the time of the start, an ID may have dots.
		rest, ok := strings.CutPrefix(e.Name(), base)
		if at := strings.LastIndexByte(rest, '.'); ok && at > 0 && gone[rest[:at]] {
			logMu.Lock()
			os.Remove(filepath.Join(dir, e.Name()))
			logMu.Unlock()
		}
	}
}

// removeRunFiles deletes the logs and the long results of deleted tasks.
// Thousands of files take seconds: that much is done without the lock. The
// IDs are never used again. Called with q locked.
func (q *queue) removeRunFiles(removed []Job) {
	logs, outputs := make([]string, 0, len(removed)), []string{}
	for i := range removed {
		j := &removed[i]
		logs = append(logs, j.ID)
		if j.Stored {
			outputs = append(outputs, q.outputPath(j.ID))
		}
	}
	remove := func() {
		for _, f := range outputs {
			os.Remove(f)
		}
		q.removeRunLogs(logs...)
	}
	if len(removed) > 100 {
		go remove()
	} else {
		remove()
	}
}

// pruneRunLogs deletes logs older than the settings allow, once an hour.
func (q *queue) pruneRunLogs(days int, now time.Time) {
	if days <= 0 {
		return
	}
	dir, base := filepath.Dir(q.file), filepath.Base(q.file)+".runlog."
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), base) {
			if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > time.Duration(days)*24*time.Hour {
				logMu.Lock()
				os.Remove(filepath.Join(dir, e.Name()))
				logMu.Unlock()
			}
		}
	}
}

// logSource is the log of one attempt of one run.
type logSource struct {
	job     string
	Part    int    `json:",omitempty"`
	Stage   string `json:",omitempty"`
	Attempt int
	Started int64
	Worker  string `json:",omitempty"`
	State   string
	ended   int64 // 0 while it runs
}

type logEntry struct {
	logLine
	Part    int    `json:"part,omitempty"`
	Stage   string `json:"stage,omitempty"`
	Attempt int    `json:"attempt"`
	Worker  string `json:"worker,omitempty"`
}

// logSources lists the logs of a task, a group or a run of a chain. Called
// with q locked, so it takes from the tasks only what it returns: copies of a
// hundred thousand of them would hold every agent up.
func (q *queue) logSources(id string) []logSource {
	var out []logSource
	chain := q.chain(id) != nil
	add := func(j *Job) {
		if j.Plan != nil {
			return
		}
		stage := ""
		if chain {
			stage = j.Stage
		}
		for n := range j.Tries {
			t := &j.Tries[n]
			state := "done"
			if t.Kind != "" {
				state = "failed"
			}
			out = append(out, logSource{job: j.ID, Part: j.Index, Stage: stage, Attempt: n + 1, Started: t.Started, ended: max(1, t.Finished), Worker: t.Worker, State: state})
		}
		if j.State != "pending" {
			return
		}
		if l, ok := q.leases[j.ID]; ok {
			out = append(out, logSource{job: j.ID, Part: j.Index, Stage: stage, Attempt: len(j.Tries) + 1, Started: l.Started.Unix(), Worker: q.nodes[l.Owner].Name, State: "running"})
		}
	}
	if !chain {
		i := q.position(id)
		if i < 0 {
			return nil
		}
		root := &q.Jobs[i]
		if root.Plan == nil {
			add(root)
			return out
		}
		if g := q.index().parts[id]; g != nil {
			out = make([]logSource, 0, min(len(g.at), g.done+g.failed+len(q.leases)))
		}
	}
	for i := range q.Jobs {
		if j := &q.Jobs[i]; chain && j.Chain == id || !chain && j.Parent == id {
			add(j)
		}
	}
	return out
}

const (
	logReaders = 8
	logBatch   = 64
	logTime    = 10 * time.Second // to look for lines before an answer
	logSkew    = 5000             // ms between the clocks of devices and Main
)

// readRunLogs merges logs by time. keep tells which lines are wanted; only
// the last limit of them are returned. The latest logs are read first, and
// those that ended before the lines found are not opened at all: a group may
// have a hundred thousand of them. unread counts logs left out for want of
// time, which only a limit allows.
func (q *queue) readRunLogs(list []logSource, keep func(logSource, logLine) bool, limit int) (out []logEntry, more bool, unread int) {
	list = slices.Clone(list)
	if limit > 0 {
		end := func(s logSource) int64 {
			if s.ended == 0 {
				return math.MaxInt64
			}
			return s.ended
		}
		slices.SortStableFunc(list, func(a, b logSource) int { return cmp.Compare(end(b), end(a)) })
	}
	byTime := func(a, b logEntry) int {
		return cmp.Or(cmp.Compare(a.T, b.T), cmp.Compare(a.Part, b.Part), cmp.Compare(a.Attempt, b.Attempt))
	}
	start := time.Now()
	for at := 0; at < len(list); at += logBatch {
		if limit > 0 && at > 0 {
			if len(out) >= limit && list[at].ended > 0 && list[at].ended*1000+logSkew < out[0].T {
				more = true
				break
			}
			if time.Since(start) > logTime {
				more, unread = true, len(list)-at
				break
			}
		}
		batch := list[at:min(at+logBatch, len(list))]
		got, cut := make([][]logEntry, len(batch)), make([]bool, len(batch))
		var next atomic.Int64
		var wg sync.WaitGroup
		for range min(logReaders, len(batch)) {
			wg.Go(func() {
				for i := int(next.Add(1)) - 1; i < len(batch); i = int(next.Add(1)) - 1 {
					got[i], cut[i] = q.readRunLog(batch[i], keep, limit)
				}
			})
		}
		wg.Wait()
		for i := range got {
			out, more = append(out, got[i]...), more || cut[i]
		}
		if limit > 0 {
			slices.SortStableFunc(out, byTime)
			if len(out) > limit {
				out, more = slices.Clone(out[len(out)-limit:]), true
			}
		}
	}
	slices.SortStableFunc(out, byTime)
	return out, more, unread
}

func (q *queue) readRunLog(s logSource, keep func(logSource, logLine) bool, limit int) (mine []logEntry, more bool) {
	logMu.Lock()
	f, err := os.Open(q.runLogPrefix(s.job) + strconv.FormatInt(s.Started, 10))
	logMu.Unlock()
	if err != nil {
		return nil, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(bytes.TrimSpace(sc.Bytes()), &l) != nil || !keep(s, l) {
			continue
		}
		mine = append(mine, logEntry{logLine: l, Part: s.Part, Stage: s.Stage, Attempt: s.Attempt, Worker: s.Worker})
		if limit > 0 && len(mine) > 2*limit {
			mine, more = slices.Clone(mine[len(mine)-limit:]), true
		}
	}
	return mine, more
}

// runText is the output of a running task for older ways to read it.
func (q *queue) runText(id string) string {
	list, _, _ := q.readRunLogs(q.logSources(id), func(_ logSource, l logLine) bool { return l.S == "out" || l.S == "err" }, 2000)
	var b strings.Builder
	for _, l := range list {
		b.WriteString(l.M)
		b.WriteByte('\n')
	}
	return b.String()
}

// dropCheckpoints deletes the states of tasks that are gone, unless another
// task goes on from them. Called with q locked, after the tasks are removed.
func (q *queue) dropCheckpoints(gone []Job) {
	files := map[string]bool{}
	for _, j := range gone {
		if j.Checkpoint != nil && !q.checkpointUsed(j.Checkpoint.File) {
			files[j.Checkpoint.File] = true
		}
	}
	if len(files) == 0 {
		return
	}
	db := q.database
	if q.removeFiles(&db, func(f StoredFile) bool { return files[f.ID] }) > 0 {
		q.logErr(q.save(db))
	}
}
