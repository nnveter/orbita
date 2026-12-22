package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

// unlocked fails when the lock of the queue is not free for a second.
func unlocked(t *testing.T, q *queue, when string) {
	t.Helper()
	for range 100 {
		if q.TryLock() {
			q.Unlock()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the lock is held " + when)
}

func TestServiceDeletedDuringRequest(t *testing.T) {
	q, _ := newQueue(t)
	db := q.database
	db.Services = []Service{{ID: "svc", Name: "site", Kind: "static", Replicas: 1, Resources: Resources{0, 64}, Health: "/"}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	n := node("a", 2)
	q.nodes[n.Session] = presence{Node: n, Seen: time.Now()}
	q.hosts[n.Session] = &hostInfo{tunnels: make(chan net.Conn)} // nobody answers
	q.replicas["r"] = &replica{ID: "r", Service: "svc", Session: n.Session, State: "running", Served: true}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		q.proxy(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/", nil), "svc", "")
	}()
	for asked := false; !asked; time.Sleep(time.Millisecond) {
		q.Lock()
		asked = q.traffic["svc"] != nil && q.traffic["svc"].Requests == 1
		q.Unlock()
	}
	q.Lock()
	_, err := q.changeService(role{admin: true}, serviceRequest{Action: "delete", ID: "svc"}, time.Now())
	q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	cancel() // the device never answered
	select {
	case p := <-done:
		if p != nil {
			t.Fatal("panic", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request hangs")
	}
	unlocked(t, q, "after the request")
}

func TestSlowBodyDoesNotBlockMain(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	for _, path := range []string{"/hosting/service", "/hosting/admin", "/hosting/replicalog", "/storage/fs", "/action", "/poll"} {
		c, err := net.Dial("tcp", s.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer admin\r\nContent-Length: 1000\r\n\r\n{", path)
		time.Sleep(50 * time.Millisecond)
		unlocked(t, q, "while the body of "+path+" arrives")
		c.Close()
	}
}

func TestVisitorAddress(t *testing.T) {
	defer func() { trustedProxies = nil }()
	if err := trustProxies("172.19.0.1, 10.0.0.0/8"); err != nil {
		t.Fatal(err)
	}
	if trustProxies("nonsense") == nil {
		t.Fatal("accepted nonsense")
	}
	for _, c := range []struct{ peer, header, want string }{
		{"127.0.0.1:1", "203.0.113.5", "203.0.113.5"},
		{"172.19.0.1:1", "203.0.113.5", "203.0.113.5"},
		{"172.19.0.1:1", "", "172.19.0.1"},
		{"172.19.0.2:1", "203.0.113.5", "172.19.0.2"},               // not a proxy
		{"127.0.0.1:1", "1.1.1.1, 203.0.113.5", "203.0.113.5"},      // the visitor lies
		{"127.0.0.1:1", "203.0.113.5, 10.1.2.3", "203.0.113.5"},     // a chain of proxies
		{"127.0.0.1:1", "203.0.113.5, garbage", "127.0.0.1"},        // nothing to believe
		{"[::1]:1", "2001:db8::1", "2001:db8::1"},                   //
		{"172.19.0.1:1", "::ffff:203.0.113.5", "203.0.113.5"},       //
		{"198.51.100.1:1", "127.0.0.1, 172.19.0.1", "198.51.100.1"}, //
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.header != "" {
			r.Header.Set("X-Forwarded-For", c.header)
		}
		if got := remoteAddr(r); got != c.want {
			t.Error(c, got)
		}
	}
	ip, err := defaultGateway(strings.NewReader("Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth1\t000014AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\neth0\t00000000\t010013AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"))
	if err != nil || ip != netip.MustParseAddr("172.19.0.1") {
		t.Fatal(ip, err)
	}
}

func TestPrivateURL(t *testing.T) {
	for target, want := range map[string]bool{"http://127.0.0.1/x": true, "https://10.1.2.3": true, "https://[::1]:8080/": true, "https://203.0.113.5/x": false, "": false, "::": false} {
		if privateURL(target) != want {
			t.Error(target)
		}
	}
}

func TestJobIndexFollowsQueue(t *testing.T) {
	q, _ := newQueue(t)
	set := func(jobs ...Job) {
		t.Helper()
		db := q.database
		db.Jobs = jobs
		if err := q.save(db); err != nil {
			t.Fatal(err)
		}
		var want []int
		for i, j := range jobs {
			if got, ok := q.find(j.ID); !ok || got.ID != j.ID || got.State != j.State {
				t.Fatal("find", j.ID, got.ID)
			}
			if j.State == "pending" {
				want = append(want, i)
			}
		}
		if !slices.Equal(q.index().pending, want) {
			t.Fatal("pending", q.index().pending, want)
		}
		if _, ok := q.find("none"); ok {
			t.Fatal("found a job that does not exist")
		}
	}
	a, b, c := Job{ID: "a", State: "pending"}, Job{ID: "b", State: "pending"}, Job{ID: "c", State: "done"}
	set(a, b, c)
	b.State = "done"
	set(a, b, c)
	set(b, c)
	if _, ok := q.find("a"); ok {
		t.Fatal("deleted job is found")
	}
	set(b, c, a)
	q.leases["a"], q.leases["c"] = lease{Owner: "s"}, lease{Owner: "s"}
	if got := q.leased("s"); !slices.Equal(got, []int{2}) || len(q.leased("other")) != 0 {
		t.Fatal("leased", got)
	}
}

// patch applies a delta as merge() in web/app.js does.
func patch(t *testing.T, state map[string]any, d panelDelta) map[string]any {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Set            map[string]any
		Gone, JobsGone []string
		Files, Jobs    []any
		AllJobs        *[]any
	}
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatal(err)
	}
	old := state["Storage"].(map[string]any)["Files"]
	for k, v := range in.Set {
		state[k] = v
	}
	for _, k := range in.Gone {
		delete(state, k)
	}
	if in.Files != nil {
		old = in.Files
	}
	state["Storage"].(map[string]any)["Files"] = old
	id := func(j any) string { return j.(map[string]any)["ID"].(string) }
	jobs := slices.DeleteFunc(state["Jobs"].([]any), func(j any) bool { return slices.Contains(in.JobsGone, id(j)) })
	for _, j := range in.Jobs {
		if i := slices.IndexFunc(jobs, func(x any) bool { return id(x) == id(j) }); i >= 0 {
			jobs[i] = j
		} else {
			jobs = append(jobs, j)
		}
	}
	if in.AllJobs != nil {
		jobs = *in.AllJobs
	}
	state["Jobs"] = jobs
	return state
}

func TestPanelDelta(t *testing.T) {
	q, _ := newQueue(t)
	decode := func(v *panelView) map[string]any {
		t.Helper()
		b, err := v.whole()
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	step := func(change func(db *database)) panelDelta {
		t.Helper()
		old := q.snapshot("")
		state := decode(old)
		q.Lock()
		db := q.database
		db.Jobs, db.Files = slices.Clone(q.Jobs), slices.Clone(q.Files)
		change(&db)
		if err := q.save(db); err != nil {
			t.Fatal(err)
		}
		q.Unlock()
		v := q.snapshot("")
		d := v.since(old)
		got, _ := json.Marshal(patch(t, state, d))
		want, _ := json.Marshal(decode(v))
		if string(got) != string(want) {
			t.Fatalf("the panel shows\n%s\ninstead of\n%s", got, want)
		}
		return d
	}
	job := func(id string) Job { return Job{ID: id, State: "done", Task: Task{Name: id, Kind: "pi"}} }
	step(func(db *database) {
		db.Jobs = append(db.Jobs, job("a"), job("b"), job("c"))
		db.Files = append(db.Files, StoredFile{ID: "f", Name: "x.txt"})
	})
	if d := step(func(db *database) { db.Jobs[1].Name = "new" }); len(d.Jobs) != 1 || d.Files != nil || d.AllJobs != nil {
		t.Fatal("one changed task must be sent alone", d)
	}
	if d := step(func(db *database) { db.Jobs = append(db.Jobs[1:], job("d")) }); len(d.Jobs) != 1 || !slices.Equal(d.JobsGone, []string{"a"}) {
		t.Fatal("deleted and added tasks", d)
	}
	step(func(db *database) { db.Files = db.Files[:0] })
	// A role may open older tasks: they appear in the middle of the list.
	v, w := *q.snapshot(""), *q.snapshot("")
	v.order = []string{"b", "d"}
	v.jobs = map[string]json.RawMessage{"b": w.jobs["b"], "d": w.jobs["d"]}
	if d := w.since(&v); d.AllJobs == nil || len(*d.AllJobs) != 3 {
		t.Fatal("the order of tasks is lost", d)
	}
	if d := w.since(&w); d.Set != nil || d.Jobs != nil {
		t.Fatal("nothing changed", d)
	}

	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", s.URL+"/events?delta=1", nil)
	req.Header.Set("Authorization", "Bearer admin")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var first, second string
	dec := newEventReader(r.Body)
	first, second = dec(), dec()
	if !strings.Contains(first, `"Jobs":[{`) || !strings.HasPrefix(second, `{"Delta":`) || strings.Contains(second, `"Files"`) {
		t.Fatal("events", first, second)
	}
}

func newEventReader(r io.Reader) func() string {
	rest := ""
	return func() string {
		buf := make([]byte, 64<<10)
		for {
			if ev, after, ok := strings.Cut(rest, "\n\n"); ok {
				rest = after
				return strings.TrimPrefix(ev, "data: ")
			}
			n, err := r.Read(buf)
			rest += string(buf[:n])
			if err != nil {
				return rest
			}
		}
	}
}

func TestNewClusterKeepsHistoryFor30Days(t *testing.T) {
	q, file := newQueue(t)
	if q.Settings.HistoryDays != newHistoryDays {
		t.Fatal(q.Settings.HistoryDays)
	}
	db := q.database
	db.Settings.HistoryDays = 0
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	if q, err := openQueue(file); err != nil || q.Settings.HistoryDays != 0 {
		t.Fatal("the setting of an existing cluster changed", err)
	}
}
