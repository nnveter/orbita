package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Cancelling a task ends the processes its program started.
func TestCancelEndsTheWholeTree(t *testing.T) {
	py := python()
	if _, err := exec.LookPath(py); err != nil {
		t.Skip("no Python")
	}
	mark := filepath.Join(t.TempDir(), "alive")
	child := "import time,sys\nfor i in range(100):\n open(sys.argv[1],'a').write('x'); time.sleep(0.1)"
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, py, "-c", "import subprocess,sys,time\nsubprocess.Popen([sys.executable,'-c',sys.argv[1],sys.argv[2]])\ntime.sleep(60)", child, mark)
	cmd.WaitDelay = 2 * time.Second
	done := make(chan error, 1)
	go func() { done <- runLow(cmd) }()
	for i := 0; !fileExists(mark); i++ {
		if i > 100 {
			t.Fatal("the child did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("cancelled program reported success")
	}
	size := func() int64 {
		info, err := os.Stat(mark)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	a := size()
	time.Sleep(500 * time.Millisecond)
	if b := size(); a != b {
		t.Fatal("the child outlived the task")
	}
}
