package main

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// Code of the panel in PowerShell: input, words that are not Latin, exit codes
// and what is said of a failure, with every version there is on this machine.
func TestPowerShellStage(t *testing.T) {
	kept := toolbox.found
	defer func() { toolbox.found = kept }()
	for _, name := range []string{"pwsh", "powershell"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Log(name, "is not installed")
			continue
		}
		t.Run(name, func(t *testing.T) {
			toolbox.found = map[string][]foundTool{"powershell": {{"7.0", []string{name}}}}
			r := newRobot(t, "a")
			r.nodes[0].Tools = map[string][]string{"powershell": {"7.0"}}
			r.answer = func(j Job) Result {
				if j.Editor != "ps1" || j.Command != "" || j.File != "main.ps1" {
					t.Errorf("%q %q %q", j.Editor, j.Command, j.File)
				}
				return execute(context.Background(), j, nil, r.url, "worker", r.nodes[0])
			}
			stage := func(id, more, code string) string {
				return "  - id: " + id + "\n" + more + "    task:\n      resources: {memory_mib: 512, timeout: 60}\n      input: {text: 'мир'}\n      program:\n        language: ps1\n        code: |\n          " + strings.ReplaceAll(code, "\n", "\n          ") + "\n"
			}
			id := r.launch(workRequest{Text: "orbita: 1\nname: x\nstages:\n" +
				stage("good", "", "$t = [Console]::In.ReadToEnd()\nWrite-Output \"Привет, $($t.Trim())\"\n"+map[bool]string{true: "cmd /c exit 2", false: "sh -c 'exit 2'"}[runtime.GOOS == "windows"]) +
				stage("code", "", "Write-Output 'итог'\nexit 3") +
				stage("bad", "", "$x = 1\nthrow 'Плохое число'")}).Chain
			r.until("the end", func() bool { return r.q.chain(id).State != "running" })
			r.q.Lock()
			defer r.q.Unlock()
			c := r.q.chain(id)
			if s := c.stage("good"); s.State != "done" || strings.TrimSpace(s.Output) != "Привет, мир" {
				t.Errorf("%s %q %s", s.State, s.Output, s.Error)
			}
			if s := c.stage("code"); s.State != "failed" || s.Error != "итог (exit status 3)" {
				t.Errorf("%s %q", s.State, s.Error)
			}
			if s := c.stage("bad"); s.State != "failed" || s.Error != "Плохое число (exit status 1)" || !strings.Contains(s.Output, "main.ps1:2") {
				t.Errorf("%s %q\n%s", s.State, s.Error, s.Output)
			}
		})
	}
}

func TestPowerShellNeedsItsDevice(t *testing.T) {
	j := Job{Task: Task{Kind: "program", File: "main.ps1", Editor: "ps1"}}
	for _, c := range []struct {
		os   string
		have map[string][]string
		want string
	}{
		{"linux", map[string][]string{"python": {"3.12"}}, "не установлен PowerShell"},
		{"linux", map[string][]string{"powershell": {"7.4.1"}}, ""},
		{"windows", map[string][]string{"python": {"3.12"}}, ""}, // an agent of an earlier version
		{"linux", nil, ""},
	} {
		if got := lacksTool(j, Node{OS: c.os, Tools: c.have}); got != c.want {
			t.Errorf("%s %v: %q", c.os, c.have, got)
		}
	}
	j.Tools = []string{"powershell>=7"}
	if lacksTool(j, Node{OS: "windows", Tools: map[string][]string{"powershell": {"5.1.26100"}}}) == "" {
		t.Error("an old version passed")
	}
}

func TestShellError(t *testing.T) {
	for in, want := range map[string]string{
		"итог\nException: /w/main.ps1:5\nLine |\n   5 |  throw \"Плохо\"\n     |  ~~~~~~~~~~~~~\n     | Плохо\n":                                                   "Плохо",
		"Get-Item: /w/main.ps1:1\nLine |\n   1 |  Get-Item x\n     |  ~~~~~~~~~~\n     | Cannot find path '/w/x' because it\n     | does not exist.":               "Cannot find path '/w/x' because it does not exist.",
		"до\r\n\r\nПлохо\r\nAt C:\\w\\main.ps1:5 char:27\r\n+ throw \"Плохо\"\r\n+ ~~~~\r\n    + CategoryInfo : x\r\n    + FullyQualifiedErrorId : Плохо\r\n \r\n": "Плохо",
		"просто\nпоследняя": "последняя",
	} {
		if got := shellError(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
