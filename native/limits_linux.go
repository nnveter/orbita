package main

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func capacity() (Resources, error) {
	var info syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info); err != nil {
		return Resources{}, err
	}
	cap := Resources{runtime.NumCPU(), int(info.Totalram * uint64(info.Unit) >> 20)}
	if b, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
		if size, e := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); e == nil {
			cap.MiB = min(cap.MiB, int(size>>20))
		}
	}
	if b, err := os.ReadFile("/sys/fs/cgroup/cpu.max"); err == nil {
		var quota, period int64
		if _, e := fmt.Sscan(string(b), &quota, &period); e == nil && period > 0 {
			cap.CPU = min(cap.CPU, int(quota/period))
		}
	}
	return cap, nil
}

// Docker sets the hard limits. GOMAXPROCS and the Go GC budget are set in main.
func limit(Resources) error { return nil }
