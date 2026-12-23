package main

import "testing"

func testProcs() []proc { return procList() }

func TestParseStat(t *testing.T) {
	p, ok := parseStat([]byte("42 (a b) c) S 7 42 42 0 -1 0 0 0 0 0 150 50 100 0 20 0 1 0 5 999 256 0"), 1.0/256)
	if !ok || p.parent != 7 || p.seconds != 3 || p.mib != 1 {
		t.Fatal(p, ok)
	}
}
