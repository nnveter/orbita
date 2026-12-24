//go:build !windows

package main

import "os/exec"

// groupUsage adds up a program and its descendants that still run or were
// waited for.
func groupUsage(pid int) (seconds, mib float64) {
	list := procList()
	for _, p := range list {
		if p.pid == pid {
			seconds, mib = p.seconds, p.mib
		}
	}
	s, m := descendants(list, pid)
	return seconds + s, mib + m
}

func setCommandLine(*exec.Cmd, string) {}
