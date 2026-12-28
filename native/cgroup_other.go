//go:build !linux

package main

import "os/exec"

func useGroups() {}

func hideKeys() {}

func confine(*exec.Cmd, Resources) func() string { return func() string { return "" } }
