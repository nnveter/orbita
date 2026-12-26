package main

import "golang.org/x/sys/windows"

// privileged: the agent was started as an administrator.
func privileged() bool { return windows.GetCurrentProcessToken().IsElevated() }
