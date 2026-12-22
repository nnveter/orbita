package main

import (
	"os/exec"
	"runtime"
	"sync"
)

// runLow runs a task's program below normal priority, so heavy work never
// starves Main, the agent's heartbeat or web services on this computer.
// Nothing the program started outlives it.
func runLow(cmd *exec.Cmd) error {
	lowPriority(cmd)
	kill, err := startTree(cmd)
	if err != nil {
		return err
	}
	defer kill()
	startedLow(cmd.Process.Pid)
	return cmd.Wait()
}

// startTree starts a command whose end, or the returned function, also ends
// every process it started: a killed "npm start" must not leave node behind.
func startTree(cmd *exec.Cmd) (kill func(), err error) {
	own := func() {}
	if cmd.Cancel != nil {
		cmd.Cancel = func() error {
			own()
			return cmd.Process.Kill()
		}
	}
	var mu sync.Mutex
	mu.Lock() // a cancellation waits until the tree is known
	inner := func() {}
	own = func() {
		mu.Lock()
		defer mu.Unlock()
		inner()
	}
	defer mu.Unlock()
	if inner, err = startGroup(cmd); err != nil {
		inner = func() {}
		return nil, err
	}
	return own, nil
}

// lowGoroutine does the same for work inside the agent. The goroutine keeps
// its thread, and the thread ends with it.
func lowGoroutine() {
	runtime.LockOSThread()
	lowThread()
}
