package main

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// sample is the CPU time and memory of the agent with everything it runs.
// A container has a cgroup of its own; elsewhere, also on Android, the
// processes are added up.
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
	return treeSample(procList())
}

// procList reads /proc. Android shows only the processes of the same app.
func procList() []proc {
	dir, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(-1)
	page := float64(os.Getpagesize()) / (1 << 20)
	var out []proc
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + name + "/stat")
		if err != nil {
			continue
		}
		if p, ok := parseStat(b, page); ok {
			p.pid = pid
			out = append(out, p)
		}
	}
	return out
}

// parseStat reads /proc/PID/stat; the name in brackets may hold anything.
func parseStat(b []byte, pageMiB float64) (proc, bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return proc{}, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 22 {
		return proc{}, false
	}
	num := func(k int) float64 { v, _ := strconv.ParseFloat(f[k], 64); return v }
	const ticks = 100 // USER_HZ on every architecture Go supports here
	return proc{parent: int(num(1)), seconds: (num(11) + num(12) + num(13) + num(14)) / ticks, mib: num(21) * pageMiB}, true
}
