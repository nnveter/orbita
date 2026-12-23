//go:build !windows

package main

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// proc is a process as far as the load meter cares. seconds includes the
// children it has already waited for.
type proc struct {
	pid, parent  int
	seconds, mib float64
}

// treeSample adds up the agent and all its descendants. A finished child moves
// from the list to what the agent has waited for, so the sum does not drop.
func treeSample(list []proc) (float64, float64) {
	seconds, mib := selfUsage()
	s, m := descendants(list, os.Getpid())
	return seconds + s, mib + m
}

func descendants(list []proc, root int) (seconds, mib float64) {
	children := map[int][]proc{}
	for _, p := range list {
		children[p.parent] = append(children[p.parent], p)
	}
	next, seen := []int{root}, map[int]bool{root: true}
	for len(next) > 0 {
		pid := next[0]
		next = next[1:]
		for _, p := range children[pid] {
			if !seen[p.pid] {
				seen[p.pid] = true
				seconds, mib = seconds+p.seconds, mib+p.mib
				next = append(next, p.pid)
			}
		}
	}
	return seconds, mib
}

// parsePS reads "pid ppid rss time" lines of ps; time is [[H:]M:]S.cc, rss KiB.
func parsePS(out string) []proc {
	var list []proc
	for _, line := range strings.Split(out, "\n") {
		var p proc
		var rss float64
		var at string
		if n, _ := fmt.Sscan(line, &p.pid, &p.parent, &rss, &at); n != 4 {
			continue
		}
		p.seconds, p.mib = clock(at), rss/1024
		list = append(list, p)
	}
	return list
}

func clock(s string) float64 {
	days, rest, ok := strings.Cut(s, "-")
	if !ok {
		days, rest = "0", s
	}
	total, _ := strconv.ParseFloat(days, 64)
	total *= 24
	parts := strings.Split(rest, ":")
	if len(parts) == 3 {
		h, _ := strconv.ParseFloat(parts[0], 64)
		total, parts = total+h, parts[1:]
	}
	total *= 3600
	for i, unit := range []float64{1, 60} {
		if k := len(parts) - 1 - i; k >= 0 {
			v, _ := strconv.ParseFloat(parts[k], 64)
			total += v * unit
		}
	}
	return total
}

func selfUsage() (seconds, mib float64) {
	var self, children syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &self)
	syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children)
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(self.Utime.Nano()+self.Stime.Nano()+children.Utime.Nano()+children.Stime.Nano()) / 1e9, float64(m.Sys) / (1 << 20)
}
