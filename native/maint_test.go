package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// A device in maintenance takes no new chunks, and while it is away its
// copies are not replaced; when maintenance ends they are.
func TestMaintenance(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	a, b, c := storageNode("a"), storageNode("b"), storageNode("c")
	a.HWIDs, b.HWIDs, c.HWIDs = []string{"pc-a"}, []string{"pc-b"}, []string{"pc-c"}
	stopA := keepOnline(t, s.URL, a)
	stopB := keepOnline(t, s.URL, b)
	defer close(stopB)
	sa := startStorage(s.URL, "worker", a, t.TempDir())
	sb := startStorage(s.URL, "worker", b, t.TempDir())
	defer sb.stop()
	waitStores(t, q, "a", "b")
	upload := func(name string) StoredFile {
		req, _ := http.NewRequest("POST", s.URL+"/storage/upload?name="+name+"&replicas=2", strings.NewReader("line\n"))
		req.Header.Set("Authorization", "Bearer admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatal(err, resp.Status)
		}
		resp.Body.Close()
		q.Lock()
		defer q.Unlock()
		return q.Files[q.liveFile(q.Files, "", name)]
	}
	holders := func(f StoredFile) []string {
		q.Lock()
		defer q.Unlock()
		return slices.Sorted(slices.Values(q.Blobs[f.Chunks[0]].Holders))
	}
	f := upload("one.txt")
	if h := holders(f); !slices.Equal(h, []string{"a", "b"}) {
		t.Fatal("two copies", h)
	}

	// Maintenance of a for 4 hours: a new file goes to b only.
	var ok any
	if err := call(s.URL, "storage/maintenance", "admin", fsRequest{Name: "a", Replicas: 4}, &ok); err != nil {
		t.Fatal(err)
	}
	if h := holders(upload("two.txt")); !slices.Equal(h, []string{"b"}) {
		t.Fatal("a device in maintenance took a chunk", h)
	}

	// a goes away; c arrives: the copy on a is not replaced.
	sa.stop()
	close(stopA)
	time.Sleep(600 * time.Millisecond)
	q.Lock()
	delete(q.nodes, a.Session)
	delete(q.stores, a.Session)
	q.Unlock()
	stopC := keepOnline(t, s.URL, c)
	defer close(stopC)
	sc := startStorage(s.URL, "worker", c, t.TempDir())
	defer sc.stop()
	waitStores(t, q, "c")
	q.repairStorage(time.Now())
	if h := holders(f); slices.Contains(h, "c") {
		t.Fatal("a copy on a device in maintenance was replaced", h)
	}

	// Maintenance ends without a: its copy is restored on c.
	if err := call(s.URL, "storage/maintenance", "admin", fsRequest{Name: "a", Action: "off"}, &ok); err != nil {
		t.Fatal(err)
	}
	q.repairStorage(time.Now())
	if h := holders(f); !slices.Contains(h, "c") {
		t.Fatal("the copy was not restored after maintenance", h)
	}
}
