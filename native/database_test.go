package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Main never falls back to a file: without a database it does not start and
// leaves the folder as it was.
func TestMainNeedsDatabase(t *testing.T) {
	for _, ha := range []bool{false, true} {
		file := filepath.Join(t.TempDir(), "jobs.json")
		if _, err := openController(t.Context(), file, " ", "admin", "worker", ha); !errors.Is(err, errNoDatabase) {
			t.Fatal(err)
		}
		if list, _ := os.ReadDir(filepath.Dir(file)); len(list) != 0 {
			t.Fatal("files were left", list)
		}
	}
}
