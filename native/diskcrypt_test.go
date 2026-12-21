package main

import (
	"testing"
	"time"
)

func TestBitLockerState(t *testing.T) {
	for v, want := range map[string]string{"1": "on", "6": "on", "2": "off", "3": "off", "0": "off", "": "", "x": ""} {
		if got := bitLockerState(v); got != want {
			t.Errorf("%q: %q, want %q", v, got, want)
		}
	}
}

// With the rule on, code goes only to devices with an encrypted disk;
// imports and text search, which keep nothing plain on disk, go anywhere.
func TestRequireDiskCrypt(t *testing.T) {
	q, _ := newQueue(t)
	plain := Node{Resources: Resources{4, 4096}, Name: "plain", OS: "linux", Code: true, DiskMiB: 1000, ReadsBlobs: true, Hosting: true, DiskCrypt: "off"}
	sealed := plain
	sealed.Name, sealed.DiskCrypt = "sealed", "on"
	program := Job{Task: Task{Kind: "program", Resources: Resources{1, 128}}}
	grep := Job{Task: Task{Kind: "grep", Resources: Resources{1, 128}}}
	if !q.eligible(program, plain) {
		t.Fatal("without the rule any device runs code")
	}
	if _, err := q.hostingAdmin(hostingAdmin{Action: "require-disk-crypt", Shared: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !q.RequireDiskCrypt {
		t.Fatal("rule not saved")
	}
	if q.eligible(program, plain) || !q.eligible(program, sealed) || !q.eligible(grep, plain) {
		t.Fatal("the rule")
	}
	s := &Service{}
	if q.hostAllowed(s, presence{Node: plain}) || !q.hostAllowed(s, presence{Node: sealed}) {
		t.Fatal("services follow the rule")
	}
}
