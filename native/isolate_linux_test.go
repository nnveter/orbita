package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func init() {
	beforeIsolated = func() {
		for p := workRoot; os.Geteuid() == 0 && p != os.TempDir() && within(p, os.TempDir()); p = filepath.Dir(p) {
			os.Chmod(p, 0o755)
		}
	}
}

func TestVisible(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"a/x", "a/keys", "b", "c/deep/keys"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	hide := []string{root + "/a/keys", root + "/c"}
	got := strings.ReplaceAll(strings.Join(visible(root, hide), " "), root, "")
	if got != "/a/x /b" {
		t.Error(got)
	}
	if v := visible(root+"/c/deep", hide); len(v) != 0 {
		t.Error("below a hidden folder", v)
	}
	if v := visible(root+"/b", hide); len(v) != 1 {
		t.Error(v)
	}
}

func TestIsolation(t *testing.T) {
	if landlockVersion() < 1 {
		t.Skip("the kernel has no Landlock")
	}
	home := t.TempDir()
	os.Mkdir(filepath.Join(home, ".ssh"), 0o755)
	os.WriteFile(filepath.Join(home, ".ssh", "id"), []byte("PRIVATE"), 0o644)
	os.WriteFile(filepath.Join(home, "data.txt"), []byte("open"), 0o644)
	os.Chmod(home, 0o755)
	os.Chmod(filepath.Dir(home), 0o755)
	t.Setenv("HOME", home)
	secret := filepath.Join(workDir("."), "device-name")
	os.WriteFile(secret, []byte("AGENT-FILE"), 0o644)
	defer os.Remove(secret)
	if os.Geteuid() == 0 {
		os.Chmod(workRoot, 0o755)
	}
	dir, err := os.MkdirTemp(workDir("tmp"), "iso-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	os.WriteFile(filepath.Join(dir, "in.txt"), []byte("mine"), 0o600)
	run := func(script string) string {
		t.Helper()
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir, cmd.Env = dir, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + dir}
		if err := wrapIsolated(cmd, nil, []string{dir}); err != nil {
			t.Fatal(err)
		}
		out, _ := cmd.CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	victim := exec.Command("sleep", "60")
	victim.Env = []string{"KEY=hidden-key"}
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { victim.Process.Kill(); victim.Wait() }()
	pid := strconv.Itoa(victim.Process.Pid)
	for script, want := range map[string]string{
		"cat in.txt; echo new > out.txt; cat out.txt; mkdir -p d/e; mv out.txt d/e/; ls d/e": "minenew|out.txt",
		"echo x > /dev/null && t=$(mktemp) && echo tmp > $t && cat $t && rm $t":              "tmp",
		"sh -c 'python3 --version >/dev/null 2>&1; echo child'":                              "child",
		"cat " + home + "/data.txt": "open",
	} {
		if got := strings.ReplaceAll(run(script), "\n", "|"); got != want {
			t.Errorf("%s: %q, want %q", script, got, want)
		}
	}
	for script, bad := range map[string]string{
		"cat " + home + "/.ssh/id":                                "PRIVATE",
		"cat " + secret:                                           "AGENT-FILE",
		"tr '\\0' '\\n' < /proc/" + pid + "/environ":              "hidden-key",
		"echo x > " + home + "/planted; cat " + home + "/planted": "x",
		"sh -c 'cat " + home + "/.ssh/id'":                        "PRIVATE",
		"ln -s " + home + "/.ssh/id link; cat link":               "PRIVATE",
	} {
		if got := run(script); strings.Contains(strings.ReplaceAll(got, script, ""), bad) && !strings.Contains(got, "denied") {
			t.Errorf("%s: %s", script, got)
		}
	}
	if fileExists(filepath.Join(home, "planted")) {
		t.Error("wrote outside of the task")
	}
	if os.Geteuid() == 0 {
		if got := run("id -u; id -G; cat /proc/self/status | grep CapEff"); !strings.HasPrefix(got, strconv.Itoa(taskUID)) || !strings.Contains(got, "0000000000000000") {
			t.Error("the program keeps rights of root:", got)
		}
		run("kill -9 " + pid)
		if victim.Process.Signal(syscall.Signal(0)) != nil {
			t.Error("a process outside the task was killed")
		}
		// Files of the program belong to it, those linked from the cache do not.
		if st, _ := os.Stat(filepath.Join(dir, "in.txt")); st.Sys().(*syscall.Stat_t).Uid != taskUID {
			t.Error("the input is closed to the program")
		}
	}
	// A program that does not exist is told as before.
	cmd := exec.Command(filepath.Join(dir, "missing"))
	wrapIsolated(cmd, nil, []string{dir})
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "no such file") {
		t.Error(string(out), err)
	}
}
