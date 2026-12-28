package main

// Limits of programs that run without a container. A task or a site gets a
// control group of its own with the CPU and memory it was given: beyond them
// it is slowed down or stopped, not the agent and the rest of the computer.
// The groups are used where they were handed to the agent: by a systemd unit
// with Delegate=yes, or on demand with ORBITA_CGROUPS=on.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const cgroupRoot = "/sys/fs/cgroup"

var (
	taskGroups  string // the folder for groups of tasks, "" without them
	taskGroupN  atomic.Uint64
	groupsReady sync.Once
)

// openGroups moves the agent into a group beside those of the tasks: a group
// with processes cannot share out its resources.
func openGroups() error {
	var fs unix.Statfs_t
	if err := unix.Statfs(cgroupRoot, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return errors.New("no cgroup v2")
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	_, path, ok := strings.Cut(strings.TrimSpace(string(b)), "0::")
	if !ok || strings.Contains(path, "..") {
		return errors.New("the group of the agent is unknown")
	}
	dir := filepath.Join(cgroupRoot, path)
	const own = "orbita-agent"
	if filepath.Base(dir) == own { // the agent has updated itself
		dir = filepath.Dir(dir)
	}
	if os.Getenv("ORBITA_CGROUPS") != "on" {
		mark := make([]byte, 8)
		if n, err := unix.Getxattr(dir, "user.delegate", mark); err != nil || string(mark[:n]) != "1" {
			return errors.New("the unit has no Delegate=yes")
		}
	}
	if err := os.Mkdir(filepath.Join(dir, own), 0o755); err != nil && !os.IsExist(err) {
		return err
	}
	pids, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return err
	}
	for _, pid := range strings.Fields(string(pids)) {
		if err := os.WriteFile(filepath.Join(dir, own, "cgroup.procs"), []byte(pid), 0); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0); err != nil {
		return err
	}
	// Left by an agent that was killed.
	old, _ := filepath.Glob(filepath.Join(dir, "orbita-task-*"))
	for _, g := range old {
		endGroup(g)
	}
	taskGroups = dir
	// The system may still refuse to start a program in a group.
	probe := exec.Command("sh", "-c", ":")
	done := confine(probe, Resources{1, 128})
	err = probe.Run()
	done()
	if err != nil {
		taskGroups = ""
	}
	return err
}

func useGroups() {
	groupsReady.Do(func() {
		if runtime.GOOS != "linux" || inDocker && os.Getenv("ORBITA_CGROUPS") != "on" {
			return
		}
		if err := openGroups(); err != nil {
			log.Printf("programs outside containers run without hard limits of CPU and memory: %v", err)
			return
		}
		log.Print("programs outside containers are limited by control groups")
	})
}

// confine starts cmd in a group with these limits. The returned function ends
// whatever is left in the group and tells what limit stopped the program.
func confine(cmd *exec.Cmd, r Resources) func() string {
	if taskGroups == "" {
		return func() string { return "" }
	}
	dir := filepath.Join(taskGroups, fmt.Sprintf("orbita-task-%d-%d", os.Getpid(), taskGroupN.Add(1)))
	failed := func(err error) func() string {
		log.Printf("no group for %s: %v", filepath.Base(cmd.Path), err)
		return func() string { return "" }
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return failed(err)
	}
	limits := map[string]string{"pids.max": "4096"}
	if r.MiB > 0 {
		limits["memory.max"], limits["memory.oom.group"] = strconv.FormatInt(bytesOf(r.MiB), 10), "1"
	}
	if r.CPU > 0 {
		limits["cpu.max"] = fmt.Sprintf("%d 100000", r.CPU*100000)
	}
	for name, v := range limits {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0); err != nil {
			os.Remove(dir)
			return failed(err)
		}
	}
	// Without it a program would first fill the swap of the whole computer.
	if r.MiB > 0 {
		os.WriteFile(filepath.Join(dir, "memory.swap.max"), []byte("0"), 0)
	}
	f, err := os.Open(dir)
	if err != nil {
		os.Remove(dir)
		return failed(err)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(f.Fd())
	return func() string {
		f.Close()
		why := ""
		if b, _ := os.ReadFile(filepath.Join(dir, "memory.events")); r.MiB > 0 {
			for _, line := range strings.Split(string(b), "\n") {
				if n, ok := strings.CutPrefix(line, "oom_kill "); ok && n != "0" {
					why = "программа превысила выделенную память (" + gibText(r.MiB) + ") и остановлена"
				}
			}
		}
		endGroup(dir)
		return why
	}
}

func endGroup(dir string) {
	os.WriteFile(filepath.Join(dir, "cgroup.kill"), []byte("1"), 0)
	for range 50 {
		if err := os.Remove(dir); err == nil || os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// hideKeys closes the memory and environment of this process to programs of
// the same user: tasks run under it, and the keys are there.
func hideKeys() { unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) }
