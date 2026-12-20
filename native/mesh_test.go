package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func meshGroupFor(t *testing.T, q *queue, parts int) Job {
	t.Helper()
	batch := make([]string, parts)
	for i := range batch {
		batch[i] = "x"
	}
	q.Lock()
	defer q.Unlock()
	out, err := q.submit(request{Task: Task{Kind: "local", Profile: "p", Resources: Resources{parts, parts * 256}, Timeout: 60},
		Plan: Plan{Mode: "distributed", PartMiB: 256, Mesh: true}, Batch: batch}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return out.(Job)
}

func TestMeshExchange(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	root := meshGroupFor(t, q, 3)
	call := func(method, path, token, body string) (int, string) {
		req, _ := http.NewRequest(method, s.URL+"/mesh/"+root.ID+path, strings.NewReader(body))
		req.Header.Set("X-Mesh-Token", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := call("POST", "/barrier?part=1&name=x", "wrong", ""); code != 403 {
		t.Fatal("a wrong exchange key", code)
	}
	var wg sync.WaitGroup
	results := make([]string, 3)
	gathered := make([]string, 3)
	for i := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			part := string(rune('1' + i))
			_, results[i] = call("POST", "/allreduce?part="+part+"&name=g1&op=mean", root.MeshToken, `[`+part+`, 10]`)
			_, gathered[i] = call("POST", "/gather?part="+part+"&name=w", root.MeshToken, "p"+part)
			call("POST", "/barrier?part="+part+"&name=end", root.MeshToken, "")
		}()
	}
	wg.Wait()
	for i := range 3 {
		var v []float64
		json.Unmarshal([]byte(results[i]), &v)
		if len(v) != 2 || v[0] != 2 || v[1] != 10 {
			t.Fatal("allreduce mean", results[i])
		}
		if gathered[i] != `["p1","p2","p3"]` {
			t.Fatal("gather", gathered[i])
		}
	}
	// A reader waits for a key another part writes.
	got := make(chan string)
	go func() { _, v := call("GET", "/kv/model?wait=10", root.MeshToken, ""); got <- v }()
	time.Sleep(100 * time.Millisecond)
	call("PUT", "/kv/model", root.MeshToken, "weights")
	if v := <-got; v != "weights" {
		t.Fatal("kv", v)
	}
}

// Parts that exchange data start together or not at all.
func TestGangStart(t *testing.T) {
	q, _ := newQueue(t)
	root := meshGroupFor(t, q, 3)
	now := time.Now()
	small := node("small", 2)
	small.Profiles = []string{"p"}
	if got, _ := q.poll(Poll{Node: small}, now, "k"); len(got) != 0 {
		t.Fatal("two free slots for three parts: nothing may start", len(got))
	}
	big := node("big", 4)
	big.Profiles = []string{"p"}
	got, _ := q.poll(Poll{Node: big}, now, "k")
	if len(got) != 3 || got[0].MeshToken != root.MeshToken || got[0].MeshParts != 3 {
		t.Fatal("all three parts start on the device with room", len(got))
	}
	q.Lock()
	_, err := q.submit(request{Task: Task{Kind: "local", Profile: "p", Resources: Resources{2, 512}, Timeout: 60},
		Plan: Plan{Mode: "distributed", PartMiB: 256, Mesh: true}, Batch: []string{"a", "b", "c"}}, now)
	q.Unlock()
	if err == nil {
		t.Fatal("an exchange group whose parts cannot all run at once was accepted")
	}
}
