//go:build !linux

package main

import (
	"log"
	"os/exec"
)

func setIsolation() string { return "" }

func isolate(*exec.Cmd, []string, ...string) error { return nil }

func isolateCLI([]string) { log.Fatal("isolation is made of features of Linux") }
