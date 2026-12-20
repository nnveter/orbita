package main

import (
	"os"
	"testing"
)

// Tests use their own work folder instead of the user's agent cache.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "orbita-test-*")
	if err != nil {
		panic(err)
	}
	workRoot = dir
	applyLimits = false
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
