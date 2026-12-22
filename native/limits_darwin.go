package main

import (
	"runtime"
	"syscall"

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

// sample adds up the agent and the programs it ran.
func sample() (float64, float64) {
	var self, children syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &self)
	syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children)
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	seconds := float64(self.Utime.Nano()+self.Stime.Nano()+children.Utime.Nano()+children.Stime.Nano()) / 1e9
	return seconds, float64(m.Sys) / (1 << 20)
}
