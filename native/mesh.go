package main

// Communication between the parts of a distributed task. Parts of a group
// with Plan.Mesh start together and talk through their worker or Main:
// barriers, a key-value store, all-reduce of number vectors and gather.
// That suits synchronous algorithms such as data-parallel training with
// gradient averaging. Each part gets CLUSTER_MESH_URL, CLUSTER_MESH_TOKEN,
// CLUSTER_PART (1-based) and CLUSTER_PARTS.

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	meshWait    = 10 * time.Minute // longest wait for the other parts
	meshMaxKeys = 10000
	meshMaxBody = 8 << 20
)

// meshRound collects one contribution from every part.
type meshRound struct {
	parts  map[int][]byte
	done   chan struct{}
	result []byte
	err    string
}

type meshGroup struct {
	mu     sync.Mutex
	token  string
	parts  int
	rounds map[string]*meshRound
	kv     map[string][]byte
	kvWait map[string]chan struct{}
}

var (
	meshMu     sync.Mutex
	meshGroups = map[string]*meshGroup{}
)

// meshFor returns the state of a group, checking the token. Called with q
// locked.
func (q *queue) meshFor(group, token string) *meshGroup {
	root, ok := q.find(group)
	if !ok || root.Plan == nil || !root.Plan.Mesh || root.State != "pending" || root.MeshToken == "" ||
		subtle.ConstantTimeCompare([]byte(token), []byte(root.MeshToken)) != 1 {
		return nil
	}
	meshMu.Lock()
	defer meshMu.Unlock()
	g := meshGroups[group]
	if g == nil {
		g = newMeshGroup(root.MeshToken, root.Plan.Parts)
		meshGroups[group] = g
	}
	return g
}

func newMeshGroup(token string, parts int) *meshGroup {
	return &meshGroup{token: token, parts: parts, rounds: map[string]*meshRound{}, kv: map[string][]byte{}, kvWait: map[string]chan struct{}{}}
}

// dropMesh forgets the state of groups that ended.
func (q *queue) dropMesh() {
	meshMu.Lock()
	defer meshMu.Unlock()
	for id := range meshGroups {
		if j, ok := q.find(id); !ok || j.State != "pending" {
			delete(meshGroups, id)
		}
	}
}

// meshAPI serves /mesh/{group}/{barrier|allreduce|gather|kv/KEY}.
func (q *queue) meshAPI(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/mesh/")
	group, op, _ := strings.Cut(rest, "/")
	q.Lock()
	g := q.meshFor(group, r.Header.Get("X-Mesh-Token"))
	root, _ := q.find(group)
	q.Unlock()
	if g == nil {
		http.Error(w, "Группа не найдена, завершена или ключ обмена неверен", http.StatusForbidden)
		return
	}
	if root.MeshSite != nil {
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(meshWait + time.Minute))
		cw := &countWriter{ResponseWriter: w}
		if root.MeshSite.Origin == "" {
			q.meshOverTunnel(cw, r, *root.MeshSite)
		} else {
			forwardMesh(cw, r, root.MeshSite.Origin)
		}
		q.mainBytes.Add(uint64(max(0, r.ContentLength) + cw.bytes))
		return
	}
	cw := &countWriter{ResponseWriter: w}
	g.serve(cw, r, op)
	q.mainBytes.Add(uint64(max(0, r.ContentLength) + cw.bytes))
}

func (g *meshGroup) serve(w http.ResponseWriter, r *http.Request, op string) {
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(meshWait + time.Minute))
	body, err := io.ReadAll(io.LimitReader(r.Body, meshMaxBody+1))
	if err != nil || len(body) > meshMaxBody {
		http.Error(w, "Сообщение больше 8 МиБ", http.StatusRequestEntityTooLarge)
		return
	}
	query := r.URL.Query()
	if key, ok := strings.CutPrefix(op, "kv/"); ok {
		g.keyValue(w, r, key, body)
		return
	}
	part, _ := strconv.Atoi(query.Get("part"))
	name := query.Get("name")
	if part < 1 || part > g.parts || name == "" || len(name) > 200 {
		http.Error(w, "Укажите part от 1 до числа частей и name", http.StatusBadRequest)
		return
	}
	var reduce func(map[int][]byte, int) ([]byte, string)
	switch op {
	case "barrier":
		reduce = func(map[int][]byte, int) ([]byte, string) {
			return []byte(`{"parts":` + strconv.Itoa(g.parts) + `}`), ""
		}
	case "gather":
		reduce = gather
	case "allreduce":
		kind := query.Get("op")
		if kind == "" {
			kind = "sum"
		}
		if kind != "sum" && kind != "max" && kind != "min" && kind != "mean" {
			http.Error(w, "op: sum, mean, max или min", http.StatusBadRequest)
			return
		}
		reduce = func(in map[int][]byte, n int) ([]byte, string) { return allReduce(in, n, kind) }
	default:
		http.NotFound(w, r)
		return
	}
	out, msg := g.round(r, op+"/"+name, part, body, reduce)
	if msg != "" {
		http.Error(w, msg, http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

// round adds a part's contribution and waits until every part has sent
// its own, then returns the common result.
func (g *meshGroup) round(r *http.Request, name string, part int, body []byte, reduce func(map[int][]byte, int) ([]byte, string)) ([]byte, string) {
	g.mu.Lock()
	rd := g.rounds[name]
	if rd == nil {
		if len(g.rounds) >= meshMaxKeys {
			g.mu.Unlock()
			return nil, "Слишком много шагов обмена; используйте повторяющиеся имена"
		}
		rd = &meshRound{parts: map[int][]byte{}, done: make(chan struct{})}
		g.rounds[name] = rd
	}
	select {
	case <-rd.done:
		g.mu.Unlock()
		return rd.result, rd.err
	default:
	}
	rd.parts[part] = body
	if len(rd.parts) == g.parts {
		rd.result, rd.err = reduce(rd.parts, g.parts)
		rd.parts = nil
		close(rd.done)
	}
	g.mu.Unlock()
	select {
	case <-rd.done:
		return rd.result, rd.err
	case <-r.Context().Done():
		return nil, "Соединение закрыто"
	case <-time.After(meshWait):
		return nil, "Не все части пришли к этому шагу за 10 минут"
	}
}

func gather(in map[int][]byte, n int) ([]byte, string) {
	out := make([]string, n)
	for i := 1; i <= n; i++ {
		out[i-1] = string(in[i])
	}
	b, _ := json.Marshal(out)
	return b, ""
}

func allReduce(in map[int][]byte, n int, op string) ([]byte, string) {
	var acc []float64
	for i := 1; i <= n; i++ {
		var v []float64
		if json.Unmarshal(in[i], &v) != nil {
			return nil, "Часть " + strconv.Itoa(i) + " прислала не массив чисел JSON"
		}
		if acc == nil {
			acc = v
			continue
		}
		if len(v) != len(acc) {
			return nil, "Части прислали массивы разной длины"
		}
		for k := range acc {
			switch op {
			case "max":
				acc[k] = max(acc[k], v[k])
			case "min":
				acc[k] = min(acc[k], v[k])
			default:
				acc[k] += v[k]
			}
		}
	}
	if op == "mean" {
		for k := range acc {
			acc[k] /= float64(n)
		}
	}
	b, _ := json.Marshal(acc)
	return b, ""
}

// keyValue stores and reads small values shared by the parts; a read with
// wait=SECONDS blocks until the key appears.
func (g *meshGroup) keyValue(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	if key == "" || len(key) > 200 {
		http.Error(w, "Ключ от 1 до 200 символов", http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	switch r.Method {
	case "PUT", "POST":
		if _, ok := g.kv[key]; !ok && len(g.kv) >= meshMaxKeys {
			g.mu.Unlock()
			http.Error(w, "Слишком много ключей", http.StatusBadRequest)
			return
		}
		g.kv[key] = body
		if c := g.kvWait[key]; c != nil {
			close(c)
			delete(g.kvWait, key)
		}
		g.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	case "GET":
	default:
		g.mu.Unlock()
		http.Error(w, "GET, PUT или POST", http.StatusMethodNotAllowed)
		return
	}
	v, ok := g.kv[key]
	wait, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	if !ok && wait > 0 {
		c := g.kvWait[key]
		if c == nil {
			c = make(chan struct{})
			g.kvWait[key] = c
		}
		g.mu.Unlock()
		select {
		case <-c:
		case <-time.After(time.Duration(min(wait, int(meshWait.Seconds()))) * time.Second):
		case <-r.Context().Done():
		}
		g.mu.Lock()
		v, ok = g.kv[key]
	}
	g.mu.Unlock()
	if !ok {
		http.Error(w, "Ключ не найден", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(v)
}

// gangReady tells whether the parts of a gang group not yet running fit
// the free room of the devices that may run them, so they start together.
// Called with q locked.
func (q *queue) gangReady(root Job, waiting int) bool {
	need := Resources{max(1, root.Plan.PartCPU), root.Plan.PartMiB}
	var sample Job
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if j.Parent == root.ID && j.Spec == "" {
			sample = *j
			break
		}
	}
	slots := 0
	for session, p := range q.nodes {
		if q.Paused[p.Name] || !q.eligible(sample, p.Node) {
			continue
		}
		free := p.Resources
		if held := q.reserved(session); held != (Resources{}) {
			free.CPU -= held.CPU
			free.MiB -= held.MiB
		}
		if need.CPU > 0 && need.MiB > 0 {
			slots += max(0, min(free.CPU/need.CPU, free.MiB/need.MiB, q.taskSlots(p.Name)-len(q.leased(session))))
		}
	}
	return slots >= waiting
}
