package main

import (
	"os"
	"testing"
)

// Tests use their own work folder instead of the user's agent cache.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "isolate" { // a program of a test starts through it
		isolateCLI(os.Args[2:])
	}
	dir, err := os.MkdirTemp("", "orbita-test-*")
	if err != nil {
		panic(err)
	}
	workRoot = dir
	applyLimits = false
	// Tests compare texts with those in the code, whatever the language of the
	// computer they run on.
	os.Setenv("ORBITA_LANG", sourceLang)
	// The same tests with every program isolated and with writing behind.
	startBehind = os.Getenv("ORBITA_TEST_BEHIND") == "1"
	if s := setIsolation(); os.Getenv("ORBITA_ISOLATION") == "on" && s != "on" {
		panic("isolation does not work here: " + s)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
