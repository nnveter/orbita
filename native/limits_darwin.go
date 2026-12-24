package main

import (
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

func capacity() (Resources, error) {
	size, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return Resources{}, err
	}
	return Resources{runtime.NumCPU(), int(size >> 20)}, nil
}

// macOS has no job objects or cgroups: GOMAXPROCS and the Go memory limit
// are set in main, programs get their budget in the environment.
func limit(Resources) error { return nil }

func lowThread() {}

// sample adds up the agent and the programs it runs, long-running services too.
func sample() (float64, float64) {
	return treeSample(procList())
}

func procList() []proc {
	return parsePS(output(3*time.Second, "ps", "-A", "-o", "pid=,ppid=,rss=,time="))
}
