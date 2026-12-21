package main

import (
	"testing"
	"time"
)

func TestClusterSettings(t *testing.T) {
	q, _ := newQueue(t)
	q.Lock()
	defer q.Unlock()
	base := Settings{Copies: 2, TrashDays: 7}
	for _, s := range []Settings{
		{Copies: 0, TrashDays: 7},
		{Copies: 2, TrashDays: 7, Domain: "not a domain"},
		{Copies: 2, TrashDays: 7, ChunkMiB: 8},
		{Copies: 2, TrashDays: 7, Versions: 500},
		{Copies: 2, TrashDays: 7, PublicURL: "ftp://x"},
	} {
		if _, err := q.clusterSettings(&s); err == nil {
			t.Fatal("accepted", s)
		}
	}
	s := base
	s.Domain, s.Versions, s.ScrubMinutes, s.SleepMinutes, s.ChunkMiB, s.HistoryDays = "Apps.Example.com.", -1, -1, 30, 128, 30
	if _, err := q.clusterSettings(&s); err != nil {
		t.Fatal(err)
	}
	if q.domain != "apps.example.com" || q.maxVersions() != 0 || q.scrubEvery() != 0 || q.sleepAfter() != 30*time.Minute || defaultChunkMiB.Load() != 128 {
		t.Fatal("settings not applied", q.domain, q.maxVersions(), q.scrubEvery(), q.sleepAfter(), defaultChunkMiB.Load())
	}
	if chunkSize(1<<20, 0) != 128<<20 {
		t.Fatal("default part size", chunkSize(1<<20, 0))
	}
	defer defaultChunkMiB.Store(0)

	// Finished tasks older than the history keeps are deleted.
	now := time.Now()
	old := now.Add(-40 * 24 * time.Hour).Unix()
	db := q.database
	db.Jobs = append(db.Jobs,
		Job{Task: Task{Kind: "pi"}, ID: "OLD", State: "done", Created: old, Finished: old},
		Job{Task: Task{Kind: "pi"}, ID: "NEW", State: "done", Created: now.Unix(), Finished: now.Unix()},
		Job{Task: Task{Kind: "pi"}, ID: "WAIT", State: "pending", Created: old})
	q.save(db)
	q.pruneHistory(now)
	var ids []string
	for _, j := range q.Jobs {
		ids = append(ids, j.ID)
	}
	if len(ids) != 2 || ids[0] != "NEW" || ids[1] != "WAIT" {
		t.Fatal("history", ids)
	}
}
