//go:build !windows

package main

import "os"

// privileged: the agent has all rights over the computer. Root inside a
// container has them only over the container.
func privileged() bool { return os.Geteuid() == 0 && !inDocker }
