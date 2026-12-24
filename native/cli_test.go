package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestProjectIsPackedWithoutSecrets(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"main.py": "print(1)", "src/lib.py": "x=1", "src/data/big.bin": "no", "src/keep.log": "yes", "logs/a.log": "no", ".gitignore": "*.log\n/src/data/\n!keep.log\n", "src/.gitignore": "tmp*\n", "src/tmp1": "no",
		".env": "KEY=1", ".env.example": "KEY=", "deploy/prod.env": "S=1", "certs/site.pem": "no", "allowed.key": "public", ".orbitaignore": "!allowed.key\ndocs/**/draft?.md\n",
		"docs/a/draft1.md": "no", "docs/draft2.md": "no", "docs/ok.md": "yes", ".git/config": "no", "venv/bin/python": "no", "node_modules/x/index.js": "no", "src/__pycache__/lib.pyc": "no", "данные/файл.txt": "yes",
	})
	data, secrets, err := packProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range z.File {
		names = append(names, f.Name)
	}
	want := []string{".env.example", "allowed.key", "docs/ok.md", "main.py", "src/keep.log", "src/lib.py", "данные/файл.txt"}
	if !slices.Equal(names, want) {
		t.Errorf("packed %v\nwant   %v", names, want)
	}
	if slices.Sort(secrets); !slices.Equal(secrets, []string{".env", "certs/site.pem", "deploy/prod.env"}) {
		t.Error("secrets:", secrets)
	}
	if again, _, _ := packProject(dir); !bytes.Equal(again, data) {
		t.Error("the same project makes another archive")
	}
}

func TestRunFromCommandLine(t *testing.T) {
	q, url := newMain(t)
	c := runClient{url, "admin"}
	dir := writeTree(t, map[string]string{
		"app/main.py": "print('app')", "app/.env": "S=1", "step.py": "print('step')",
		"task.yaml":  "orbita: 1\nname: Проект\nparams:\n  - {name: n, type: number, required: true}\ntask:\n  program: {file: app, command: python main.py}\n  input: {text: 'n=${{ params.n }}'}\n",
		"chain.yaml": "orbita: 1\nname: Цепь\nstages:\n  - {id: a, task: {program: {file: step.py}}}\n  - {id: b, after: [a], task: {program: {file: app, command: python main.py}}}\n",
		"wrong.yaml": "orbita: 1\nname: x\ntask:\n  program: {file: app}\n  resources: {cpu: много}\n",
	})
	params := paramFlags{}
	if err := params.Set("n=5"); err != nil {
		t.Fatal(err)
	}
	start := func(file string, check bool) (workRequest, error) {
		req := workRequest{Action: "launch", RequestID: file, Check: check}
		if file == "task.yaml" {
			req.Params = params
		}
		return req, c.prepare(&req, filepath.Join(dir, file), "")
	}
	req, err := start("task.yaml", true)
	var plan taskPlan
	if err == nil {
		err = c.work(req, &plan)
	}
	if err != nil || plan.State == "invalid" || len(q.Jobs) != 0 || len(q.Held) != 0 {
		t.Fatal("check:", err, plan.Text, len(q.Jobs), len(q.Held))
	}
	if req, err = start("task.yaml", false); err != nil {
		t.Fatal(err)
	}
	var out started
	if err := c.work(req, &out); err != nil {
		t.Fatal(err)
	}
	if j := q.Jobs[0]; j.File != "project.zip" || j.Module == "" || j.Input != "n=5" || j.Command != "python main.py" {
		t.Errorf("task: %+v", j.Task)
	}
	if req, err = start("chain.yaml", false); err != nil {
		t.Fatal(err)
	}
	if err := c.work(req, &out); err != nil || out.Chain == "" {
		t.Fatal(err, out)
	}
	if req, err = start("wrong.yaml", false); err != nil || !req.Check {
		t.Fatal("a wrong file was sent:", err)
	}
	if err := c.work(req, &plan); err != nil || plan.State != "invalid" || plan.Errors[0].Line != 5 {
		t.Error("wrong line:", err, plan.Errors)
	}
	if err := c.work(workRequest{Action: "launch", Text: "orbita: 1\nname: x\ntask: {what: 1}\n"}, &out); err == nil || !strings.HasPrefix(err.Error(), "строка 3, task.what") {
		t.Error("the answer has no line:", err)
	}
}

// The files in examples are valid.
func TestExamples(t *testing.T) {
	_, url := newMain(t)
	c := runClient{url, "admin"}
	files, _ := filepath.Glob("examples/*.yaml")
	if len(files) < 3 {
		t.Fatal("examples are gone")
	}
	for _, f := range files {
		req := workRequest{Action: "launch", Check: true, Params: map[string]any{"text": "a b"}}
		if !strings.Contains(f, "chain") {
			req.Params = nil
		}
		var p taskPlan
		err := c.prepare(&req, f, "")
		if err == nil {
			err = c.work(req, &p)
		}
		if err != nil || p.State == "invalid" {
			t.Errorf("%s: %v %+v", f, err, p.Errors)
		}
	}
	a, _ := os.ReadFile("sdk/orbita.py")
	if b, _ := os.ReadFile("examples/project/orbita.py"); !bytes.Equal(a, b) {
		t.Error("examples/project/orbita.py differs from sdk/orbita.py: copy it")
	}
}
