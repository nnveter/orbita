package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Everything kept besides files is listed with its reason, and what nothing
// needs any more can be deleted.
func TestCodeIsListedAndDeleted(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	mod := map[string]string{}
	for _, n := range []string{"done", "running", "template", "held", "chain", "old", "oldbuild", "live", "shared"} {
		body := []byte("program " + n)
		mod[n] = digest(body)
		if err := q.keepModule(body); err != nil {
			t.Fatal(err)
		}
	}
	q.Lock()
	db := q.database
	now := time.Now()
	db.Tenants = []Tenant{{ID: "u", Name: "user"}}
	db.Jobs = []Job{
		{ID: "j1", State: "done", Finished: 1, Task: Task{Name: "done", Module: mod["done"]}},
		{ID: "j2", State: "pending", Task: Task{Name: "running", Module: mod["running"]}},
		{ID: "j3", State: "done", Finished: 1, Task: Task{Name: "shared", Module: mod["shared"], Owner: "u"}},
		{ID: "j4", State: "done", Finished: 1, Task: Task{Name: "shared", Module: mod["shared"]}},
	}
	db.Templates = []Template{{ID: "t", Name: "tpl", Versions: []TemplateVersion{{N: 1, Modules: []string{mod["template"]}}}}}
	db.Chains = []ChainRun{{ID: "c", Name: "chain", State: "done", Modules: []string{mod["chain"]}}}
	db.Held = []heldModule{{mod["held"], "", "x.py", now.Add(time.Hour).Unix()}}
	db.Projects = []Project{{ID: "p", Name: "site", Production: "d2"}}
	db.Deployments = []Deployment{
		{ID: "d1", Project: "p", State: "ready", Code: mod["old"], Artifact: mod["oldbuild"], Created: 1},
		{ID: "d2", Project: "p", State: "ready", Code: mod["live"], Artifact: mod["live"], Created: 2},
	}
	err := q.save(db)
	q.adoptBuffered()
	v := q.usageView(nil)
	mine := "u"
	own := q.usageView(&mine)
	q.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if v.Code.Count != 9 || v.Loose.Count != 0 || v.Code.Free != 6 {
		t.Fatalf("listed %d, loose %d, free %d", v.Code.Count, v.Loose.Count, v.Code.Free)
	}
	if own.Code.Count != 1 || own.Code.Items[0].Keep == "" || len(own.Code.Items[0].Uses) != 1 {
		t.Fatalf("a user sees only their own uses: %+v", own.Code)
	}
	id := map[string]string{}
	for _, x := range v.Code.Items {
		for _, u := range x.Uses {
			id[u.Kind+u.ID] = x.Digest
		}
	}
	var out codeDropped
	for _, keep := range []string{"taskj2", "templatet"} {
		if err := call(s.URL, "storage/code-delete", "admin", fsRequest{IDs: []string{id[keep]}}, &out); err == nil || !strings.Contains(err.Error(), "невозможно") {
			t.Fatal(keep, "was deleted", err)
		}
	}
	if err := call(s.URL, "storage/code-delete", "admin", fsRequest{IDs: []string{id["taskj1"]}}, &out); err != nil || out.Deleted != 1 {
		t.Fatal(out, err)
	}
	if err := call(s.URL, "storage/code-delete", "admin", fsRequest{Action: "all"}, &out); err != nil || out.Deleted != 5 {
		t.Fatal(out, err)
	}
	q.repairStorage(now) // at once, without the grace of uploads
	for range 3 {
		q.repairBatch(now)
	}
	q.Lock()
	defer q.Unlock()
	if len(q.Jobs) != 1 || len(q.Chains) != 0 || len(q.Held) != 0 || len(q.Templates) != 1 || len(q.Deployments) != 1 || q.Deployments[0].ID != "d2" {
		t.Fatal("wrong records left", q.Jobs, q.Chains, q.Held, q.Deployments)
	}
	if v = q.usageView(nil); len(q.Blobs) != 3 || v.Code.Count != 3 || v.Loose.Count != 0 {
		t.Fatal("wrong programs left", len(q.Blobs), v.Code, v.Loose)
	}
}

// Without the rights to tasks or projects their code stays.
func TestCodeDeleteNeedsRights(t *testing.T) {
	q, _ := newQueue(t)
	body := []byte("x")
	if err := q.keepModule(body); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Jobs = []Job{{ID: "j", State: "done", Task: Task{Module: digest(body)}}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	q.adoptBuffered()
	no := func(codeUse) bool { return false }
	if _, err := q.dropCode([]string{q.Sealed[digest(body)]}, false, no, time.Now()); err == nil {
		t.Fatal("deleted without rights")
	}
	if n, err := q.dropCode(nil, true, no, time.Now()); err != nil || n.Deleted != 0 || len(q.Jobs) != 1 {
		t.Fatal(n, err)
	}
}

// Build results are not kept once their deployment is gone.
func TestBuildResultsAreLetGo(t *testing.T) {
	q, _ := newQueue(t)
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Jobs = []Job{{ID: "run", State: "pending"}, {ID: "taken", State: "done", Task: Task{Deploy: "ready"}}, {ID: "wait", State: "done", Task: Task{Deploy: "building"}}}
	db.Deployments = []Deployment{{ID: "ready", State: "ready"}, {ID: "building", State: "building"}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run", "taken", "wait", "gone"} {
		q.artifacts[id] = artifactRef{digest: digest([]byte(id))}
	}
	q.pruneArtifacts()
	if len(q.artifacts) != 2 || q.artifacts["run"].digest == "" || q.artifacts["wait"].digest == "" {
		t.Fatal(q.artifacts)
	}
}

// Deleted data on a device that never returns can be written off.
func TestForgetAwayDevice(t *testing.T) {
	q, _ := newQueue(t)
	q.Lock()
	db := q.database
	db.Files = []StoredFile{{ID: "f", Name: "f", Chunks: []string{"used", "twice"}, Replicas: 1}}
	q.nodes["b"] = presence{Node: Node{Name: "b", Session: "b", Storage: true}, Seen: time.Now()}
	db.stageBlob("twice", &Blob{Size: 1, Holders: []string{"gone", "b"}, PerChunk: true})
	db.stageBlob("used", &Blob{Size: 1, Holders: []string{"gone"}, PerChunk: true})
	db.stageBlob("waste", &Blob{Size: 1, Holders: []string{"gone"}, Freed: true, PerChunk: true})
	err := q.save(db)
	v := q.usageView(nil)
	q.Unlock()
	if err != nil || len(v.Away) != 1 || v.Away[0].Count != 1 {
		t.Fatal(err, v.Away)
	}
	q.Lock()
	delete(q.repair.grace, "gone")
	n, err := q.forgetAway("gone")
	q.Unlock()
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	q.repairStorage(time.Now())
	q.Lock()
	defer q.Unlock()
	if _, ok := q.Blobs["waste"]; ok || len(q.Blobs["used"].Holders) != 1 || len(q.Blobs["twice"].Holders) != 1 || q.Blobs["twice"].Holders[0] != "b" {
		t.Fatal(q.Blobs)
	}
}
