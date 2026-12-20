package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
)

func sample() (float64, float64) {
	var seconds, memory float64
	if b, e := os.ReadFile("/sys/fs/cgroup/cpu.stat"); e == nil {
		var usec float64
		fmt.Sscanf(string(b), "usage_usec %f", &usec)
		seconds = usec / 1e6
	}
	if b, e := os.ReadFile("/sys/fs/cgroup/memory.current"); e == nil {
		fmt.Sscan(strings.TrimSpace(string(b)), &memory)
		if seconds > 0 {
			return seconds, memory / (1 << 20)
		}
	}
	var r syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &r)
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(r.Utime.Nano()+r.Stime.Nano()) / 1e9, float64(m.Sys) / (1 << 20)
}
