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
	// Tests compare texts with those in the code, whatever the language of the
	// computer they run on.
	os.Setenv("ORBITA_LANG", sourceLang)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
