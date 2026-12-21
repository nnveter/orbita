//go:build !windows

package main

import (
	"os"
	"syscall"
)

// execSelf replaces the running agent with its new file, keeping the PID.
func execSelf(exe string) error { return syscall.Exec(exe, os.Args, os.Environ()) }
