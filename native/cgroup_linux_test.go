package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Needs a control group of its own: a privileged container or a unit with
// Delegate=yes, and ORBITA_CGROUP_TEST=1.
func TestGroupsLimitPrograms(t *testing.T) {
	if os.Getenv("ORBITA_CGROUP_TEST") != "1" {
		t.Skip("set ORBITA_CGROUP_TEST=1 where control groups may be made")
	}
	t.Setenv("ORBITA_CGROUPS", "on")
	if err := openGroups(); err != nil {
		t.Fatal(err)
	}
	run := func(script string, r Resources) (string, string, error) {
		cmd := exec.Command("sh", "-c", script)
		done := confine(cmd, r)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), done(), err
	}
	if out, why, err := run("echo fine", Resources{1, 64}); out != "fine" || why != "" || err != nil {
		t.Fatal(out, why, err)
	}
	if _, why, err := run("tail -c 200M /dev/zero | tail -c 199M > /dev/null", Resources{1, 64}); why == "" || err == nil {
		t.Error("memory beyond the limit", why, err)
	}
	// A child that left the process group ends with the task.
	out, _, _ := run("setsid sleep 300 >/dev/null 2>&1 & echo $!", Resources{1, 64})
	time.Sleep(100 * time.Millisecond)
	if pid, _ := strconv.Atoi(out); pid == 0 {
		t.Error(out)
	} else if b, _ := os.ReadFile("/proc/" + out + "/stat"); strings.Contains(string(b), "(sleep)") && !strings.Contains(string(b), ") Z") {
		t.Error("a process outlived its task", string(b))
	}
	start := time.Now()
	used := func() float64 {
		cmd := exec.Command("sh", "-c", "for i in 1 2 3 4; do (timeout 2 sh -c 'while :; do :; done') & done; wait")
		done := confine(cmd, Resources{1, 64})
		cmd.Run()
		done()
		return (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Seconds()
	}()
	if took := time.Since(start).Seconds(); used > took*1.4 {
		t.Errorf("one CPU was given, %.1f used in %.1f s", used, took)
	}
}
