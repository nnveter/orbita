//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
)

const taskNice = 10

func lowPriority(*exec.Cmd) {}

// startedLow makes a task's program give way to the agent, hosted services
// and everything else on the computer. When memory runs out, the system
// stops the task first and not Main or a web server.
func startedLow(pid int) {
	syscall.Setpriority(syscall.PRIO_PROCESS, pid, taskNice)
	if runtime.GOOS == "linux" || runtime.GOOS == "android" {
		os.WriteFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid), []byte("500"), 0)
	}
}

// startGroup runs the program in a process group of its own.
func startGroup(cmd *exec.Cmd) (func(), error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	return sync.OnceFunc(func() { syscall.Kill(-pid, syscall.SIGKILL) }), nil
}
