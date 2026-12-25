package main

import (
	"errors"
	"os"
	"testing"
)

func init() { selfCheck = os.Getenv("ORBITA_TEST_LOAD") == "" }

// A failed save takes changes in place back, and a change that was not
// announced is noticed.
func TestJobsChangeInPlace(t *testing.T) {
	q, _ := newQueue(t)
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Jobs = []Job{{ID: "G", State: "pending", Plan: &Plan{Parts: 2}}, {ID: "a", Parent: "G", State: "pending"}, {ID: "b", Parent: "G", State: "pending"}}
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	db = q.edit()
	db.touch(1).State = "done"
	if err := q.save(db); err != nil || len(q.index().pending) != 2 || q.index().parts["G"].done != 1 {
		t.Fatal(err, q.index().pending)
	}
	file := q.file
	q.file = t.TempDir() + "/no/such/folder/jobs.json"
	db = q.edit()
	db.touch(2).State = "failed"
	if err := q.save(db); err == nil || q.Jobs[2].State != "pending" || len(q.index().pending) != 2 {
		t.Fatal("the change must be taken back", err, q.Jobs[2].State)
	}
	q.file = file
	again, err := openQueue(file)
	if err != nil || again.Jobs[1].State != "done" || again.Jobs[2].State != "pending" {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Error(errors.New("a change without touch went unnoticed"))
		}
	}()
	db = q.edit()
	db.Jobs[2].State = "done"
	q.save(db)
}
