//go:build !linux

package main

import (
	"context"
	"errors"
	"os"
	"runtime"
)

func canMount(bool) (bool, string) {
	return false, map[string]string{"windows": "в Windows", "darwin": "в macOS", "android": "в Android"}[runtime.GOOS] + " папки готовятся копией"
}

func (a mountAPI) mount(context.Context, string) (func(bool) error, error) {
	return nil, errors.New("не поддерживается")
}

func unmountUnder(string) {}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	p.Release()
	return true
}
