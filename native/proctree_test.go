//go:build !windows

package main

import (
	"os/exec"
	"testing"
	"time"
)

func TestProcessTree(t *testing.T) {
	list := parsePS("    1     0  1024   0:01.50\n   10     1  2048   1:02.25\n   11    10  4096 1-02:03:04\n   12    99  8192   9:00.00\nbroken line\n")
	if len(list) != 4 {
		t.Fatal(list)
	}
	if s, m := descendants(list, 1); s != 62.25+93784 || m != 6 {
		t.Fatal(s, m)
	}
}

// The load of a program the agent runs is seen while it runs.
func TestLoadIncludesPrograms(t *testing.T) {
	cmd := exec.Command("sh", "-c", "while :; do :; done")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	before, _ := treeSample(testProcs())
	time.Sleep(1500 * time.Millisecond)
	after, mib := treeSample(testProcs())
	if after-before < 0.5 || mib <= 0 {
		t.Fatalf("busy program not seen: %.2f s, %.1f MiB", after-before, mib)
	}
}
