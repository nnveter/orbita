package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// The loop and the end of a task read the events at the same time: each
// event counts once.
func TestEventsAreReadOnce(t *testing.T) {
	r := &runner{dir: t.TempDir(), mask: func(s string) string { return s }}
	f, err := os.Create(filepath.Join(r.dir, "progress"))
	if err != nil {
		t.Fatal(err)
	}
	const n = 300
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					r.readEvents()
				}
			}
		})
	}
	for i := range n {
		fmt.Fprintf(f, "{\"Message\":\"m%d\"}\n", i)
	}
	f.Close()
	close(stop)
	wg.Wait()
	r.sentFiles()
	if len(r.lines) != n {
		t.Fatal("events", len(r.lines))
	}
}
