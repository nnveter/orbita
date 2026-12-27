package main

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func work(url, key string, a workRequest, out any) error {
	if out == nil {
		out = new(any)
	}
	return call(url, "work", key, a, out)
}

// addUser makes an invited user with compute and storage and returns the key.
func addUser(t *testing.T, q *queue, id string, programs bool, perms ...string) string {
	t.Helper()
	key := strings.Repeat(id[:1], 40)
	q.Lock()
	defer q.Unlock()
	db := q.database
	u := Tenant{ID: id, Name: id, Key: digest([]byte(key)), Quota: Quota{Access: []string{accessCompute, accessStorage}, Programs: programs, CPU: 64, MiB: 65536, DiskMiB: Unlimited, Tasks: 50, CPUHours: Unlimited, StorageMiB: 1000}}
	if len(perms) > 0 {
		db.Roles = append(slices.Clone(q.Roles), Role{ID: "role-" + id, Name: "role " + id, Perms: perms})
		u.Roles = []string{"role-" + id}
	}
	db.Tenants = append(slices.Clone(q.Tenants), u)
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	return key
}

const sweepSpec = `orbita: 1
name: Сетка
task:
  program:
    code: |
      import os
      print(os.environ["PARAM_LEARNING_RATE"])
    command: python main.py --lr {learning_rate} --batch {batch_size}
  input:
    matrix:
      learning_rate: [0.1, 0.01, 0.001]
      batch_size: {from: 16, to: 48, step: 16}
      epochs: [5, 10]
      optimizer: [adam, "sgd; nesterov"]
  distribute: {merge: table, parallel: 4}
  resources: {cpu: 1, memory_mib: 256}
`

func TestThirtySixCombinations(t *testing.T) {
	q, url := newMain(t)
	var p taskPlan
	if err := work(url, "admin", workRequest{Action: "launch", Text: sweepSpec, Check: true}, &p); err != nil || p.Runs != 36 || p.Parallel != 4 {
		t.Fatalf("%v %+v", err, p)
	}
	if len(q.Jobs) != 0 {
		t.Fatal("a check made tasks")
	}
	var out started
	if err := work(url, "admin", workRequest{Action: "launch", Text: sweepSpec, RequestID: "r1"}, &out); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	seen := map[string]bool{}
	for _, j := range q.Jobs {
		if j.Parent == "" {
			continue
		}
		v := j.Vars
		seen[fmt.Sprint(v["learning_rate"], v["batch_size"], v["epochs"], v["optimizer"])] = true
		if j.Env["PARAM_LEARNING_RATE"] != v["learning_rate"] || inputColumns(j.Input)[0] != v["learning_rate"] || inputColumns(j.Input)[3] != v["optimizer"] {
			t.Fatalf("run %d: %v %q %v", j.Index, v, j.Input, j.Env)
		}
		if j.Command != "python main.py --lr {1} --batch {2}" {
			t.Fatal(j.Command)
		}
	}
	if len(seen) != 36 {
		t.Fatal("different runs:", len(seen))
	}
	// Results stay next to their parameters whatever the order of the runs.
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	for i := len(db.Jobs) - 1; i >= 0; i-- {
		if j := &db.Jobs[i]; j.Parent != "" {
			j.State, j.Output = "done", "score "+j.Vars["learning_rate"]+"/"+j.Vars["batch_size"]
			if j.Index == 7 {
				j.State, j.Error = "failed", "сбой"
			}
		}
	}
	for i := range db.Jobs {
		if db.Jobs[i].Plan != nil {
			c := *db.Jobs[i].Plan
			c.KeepGoing = true
			db.Jobs[i].Plan = &c
		}
	}
	q.finishGroups(&db, time.Now())
	if err := q.save(db); err != nil {
		t.Fatal(err)
	}
	root, _ := q.find(out.ID)
	text := q.output(root)
	q.Unlock()
	rows, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil || len(rows) != 37 {
		t.Fatal(err, len(rows))
	}
	for _, r := range rows[1:] {
		if r[5] == "done" && r[6] != "score "+r[1]+"/"+r[2] || r[0] == "7" && r[5] != "failed" {
			t.Fatal(r)
		}
	}
}

// The size is known before a huge list is made.
func TestHugeMatrixIsRefused(t *testing.T) {
	_, url := newMain(t)
	spec := "orbita: 1\ntask:\n  program: {code: 'print(1)'}\n  input:\n    matrix:\n      a: {from: 1, to: 1000000000}\n      b: {from: 1, to: 1000000000}\n"
	start := time.Now()
	var p taskPlan
	if err := work(url, "admin", workRequest{Action: "launch", Text: spec, Check: true}, &p); err != nil || p.State != "invalid" || p.Errors[0].Field != "task.input.matrix" || p.Errors[0].Line != 6 {
		t.Fatalf("%v %+v", err, p)
	}
	if time.Since(start) > time.Second {
		t.Fatal("the list was built")
	}
}

func TestRangeValues(t *testing.T) {
	r := RangeSpec{0.1, 0.5, 0.1}
	if got := strings.Join(r.values(), " "); got != "0.1 0.2 0.3 0.4 0.5" {
		t.Fatal(got)
	}
	r = RangeSpec{5, 1, -2}
	if got := strings.Join(r.values(), " "); got != "5 3 1" {
		t.Fatal(got)
	}
	if _, err := (RangeSpec{1, 5, -1}).count(); err == nil {
		t.Fatal("a range in the wrong direction")
	}
}

func TestSpecErrorsHaveLines(t *testing.T) {
	for text, want := range map[string]string{
		"orbita: 1\ntask:\n  program: {code: x}\n  resources:\n    cpu: много\n":          "5 task.resources.cpu",
		"orbita: 1\ntask:\n  program: {code: x}\n  resurces: {}\n":                        "4 task.resurces",
		"{\"orbita\": 1,\n \"task\": {\"program\": {\"code\": \"x\", \"image\": \"y\"}}}": "2 task.program",
		"orbita: 1\ntask:\n  program: {code: x\n":                                         "2 ",
		"orbita: 9\ntask:\n  program: {code: x}\n":                                        "1 orbita",
		"orbita: 1\nname: &a x\ntask: {program: {code: *a}}\n":                            "2 ",
	} {
		tree, err := parseDoc([]byte(text))
		if err == nil {
			_, err = decodeSpec(tree)
		}
		list, ok := err.(specErrors)
		if !ok || !strings.HasPrefix(fmt.Sprintf("%d %s", list[0].Line, list[0].Field), want) {
			t.Errorf("%q: %v, want %s", text, err, want)
		}
	}
}

// YAML, JSON and back keep everything, comments aside.
func TestFormatsRoundTrip(t *testing.T) {
	_, url := newMain(t)
	var out struct{ Text string }
	if err := work(url, "admin", workRequest{Action: "format", Text: sweepSpec, Format: "json"}, &out); err != nil {
		t.Fatal(err)
	}
	js := out.Text
	if err := work(url, "admin", workRequest{Action: "format", Text: js}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Text != strings.TrimSpace(out.Text)+"\n" || !strings.Contains(out.Text, "code: |\n") {
		t.Fatal(out.Text)
	}
	a, _ := parseDoc([]byte(sweepSpec))
	b, err := parseDoc([]byte(out.Text))
	if err != nil {
		t.Fatal(err)
	}
	x, _ := nodeJSON(a)
	y, _ := nodeJSON(b)
	if !bytes.Equal(x, y) {
		t.Fatalf("%s\n%s", x, y)
	}
}

const paramSpec = `orbita: 1
name: Шаблон
params:
  - {name: count, title: Сколько, type: number, required: true, min: 1, max: 10, integer: true}
  - {name: word, type: string, default: да}
  - {name: key, type: secret}
task:
  program:
    code: "print('v1')"
    command: python main.py --n ${{ count }} --word ${{ word }}
  input: {text: "${{ word }}"}
  environment:
    env: {NOTE: "слово: ${{ word }}"}
    secrets: {TOKEN: "${{ key }}", OWN: author-key}
  resources: {cpu: "${{ count }}", memory_mib: 256}
`

func TestTemplateRightsAndApproval(t *testing.T) {
	q, url := newMain(t)
	author := addUser(t, q, "author", true)
	plain := addUser(t, q, "plain", false)
	approver := addUser(t, q, "zapprover", false, permTemplates)
	save := func(key, name, value string) {
		t.Helper()
		if err := work(url, key, workRequest{Action: "secret-save", Secret: &secretRequest{Name: name, Value: value}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	save(author, "author-key", "author-secret-value")
	save(plain, "my-key", "plain-secret-value")
	save("admin", "admin-key", "admin-secret-value")
	var made struct {
		ID       string
		Version  int
		Approved bool
	}
	if err := work(url, author, workRequest{Action: "template-save", Save: &templateRequest{Text: paramSpec}}, &made); err != nil {
		t.Fatal(err)
	}
	if err := work(url, plain, workRequest{Action: "template-save", Save: &templateRequest{Text: paramSpec}}, nil); err == nil {
		t.Fatal("a template without the right to run code")
	}
	run := workRequest{Action: "launch", Template: made.ID, Params: map[string]any{"count": 2, "key": "my-key"}}
	if work(url, plain, run, nil) == nil {
		t.Fatal("run without access")
	}
	access := workRequest{Action: "template-access", ID: made.ID, Save: &templateRequest{Access: map[string][]string{"plain": {"run"}}}}
	if work(url, plain, access, nil) == nil {
		t.Fatal("access was changed by a stranger")
	}
	if err := work(url, author, access, nil); err != nil {
		t.Fatal(err)
	}
	if work(url, plain, run, nil) == nil {
		t.Fatal("an unapproved version ran")
	}
	if work(url, author, workRequest{Action: "template-approve", ID: made.ID, Version: 1}, nil) == nil {
		t.Fatal("the author approved own code")
	}
	if err := work(url, approver, workRequest{Action: "template-approve", ID: made.ID, Version: 1}, nil); err != nil {
		t.Fatal(err)
	}
	var out started
	if err := work(url, plain, run, &out); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	j, _ := q.find(out.ID)
	names := map[string]string{}
	for k, id := range j.Secrets {
		names[k] = q.secretByID(id).Name
	}
	q.Unlock()
	if j.Command != "python main.py --n 2 --word да" || j.CPU != 2 || j.Owner != "plain" || names["TOKEN"] != "my-key" || names["OWN"] != "author-key" || j.Env["PARAM_COUNT"] != "2" || j.Env["PARAM_KEY"] != "" {
		t.Fatalf("%+v %v", j.Task, names)
	}
	// The runner sees neither the source nor secrets of others.
	var d struct{ Text string }
	if err := work(url, plain, workRequest{Action: "template", ID: made.ID}, &d); err != nil || d.Text != "" {
		t.Fatal("the source is shown", err)
	}
	for _, a := range []workRequest{{Action: "export", ID: out.ID}, {Action: "template-copy", ID: made.ID}, {Action: "diff", ID: made.ID, Version: 1, Other: 1}} {
		if work(url, plain, a, nil) == nil {
			t.Fatal(a.Action, "gave the source away")
		}
	}
	if call(url, "action", plain, request{Action: "source", ID: out.ID}, new(any)) == nil {
		t.Fatal("the code was given away")
	}
	var detail Job
	if err := call(url, "action", plain, request{Action: "detail", ID: out.ID}, &detail); err != nil || detail.Command != "" || detail.Doc != "" {
		t.Fatal("details show the source", err)
	}
	for _, key := range []string{"admin-key", "author-key", "runner/author-key"} {
		bad := run
		bad.Params = map[string]any{"count": 2, "key": key}
		if work(url, plain, bad, nil) == nil {
			t.Fatal("got the secret", key)
		}
	}
	for _, p := range []map[string]any{{"count": 11}, {"count": 2.5}, {"count": "x"}, {}, {"count": 1, "image": "evil"}, {"count": 1, "word": `a" --evil`}, {"count": 1, "word": "--evil"}, {"count": 1, "word": "${{ key }}"}} {
		bad := run
		bad.Params = p
		if work(url, plain, bad, nil) == nil {
			t.Fatal("accepted", p)
		}
	}
	// Changed settings keep the approval, changed code does not.
	edit := func(text string) {
		t.Helper()
		if err := work(url, author, workRequest{Action: "template-save", ID: made.ID, Save: &templateRequest{Text: text}}, &made); err != nil {
			t.Fatal(err)
		}
	}
	edit(strings.Replace(paramSpec, "memory_mib: 256", "memory_mib: 512", 1))
	if made.Version != 2 || !made.Approved {
		t.Fatalf("%+v", made)
	}
	edit(strings.Replace(paramSpec, "'v1'", "'v2'", 1))
	if made.Version != 3 || made.Approved {
		t.Fatalf("%+v", made)
	}
	if err := work(url, plain, run, &out); err != nil || out.TemplateVersion != 2 {
		t.Fatal("the newest approved version should run", err, out.TemplateVersion)
	}
	bad := run
	bad.Version = 3
	if work(url, plain, bad, nil) == nil {
		t.Fatal("the new code ran without approval")
	}
	if err := work(url, author, workRequest{Action: "template-restore", ID: made.ID, Version: 1}, &made); err != nil || made.Version != 4 || !made.Approved {
		t.Fatal(err, made)
	}
	stale := workRequest{Action: "template-save", ID: made.ID, Save: &templateRequest{Text: paramSpec, Version: 2}}
	if work(url, author, stale, nil) == nil {
		t.Fatal("changes of others were overwritten")
	}
}

// Parameters never reach what decides which code runs.
func TestParametersCannotReplaceCode(t *testing.T) {
	q, _ := newQueue(t)
	base := "orbita: 1\nname: x\nparams: [{name: p, type: string, default: v}]\ntask:\n  program:\n    %s\n%s"
	for _, x := range [][2]string{
		{"code: 'print(${{ p }})'", ""},
		{"image: '${{ p }}'", ""},
		{"git: {repo: 'a/${{ p }}'}\n    command: python a.py", ""},
		{"git: {repo: a/b, token: '${{ p }}'}\n    command: python a.py", ""},
		{"code: x\n    command: '${{ p }} main.py'", ""},
		{"code: x\n    command: python ${{ p }}", ""},
		{"code: x\n    command: python -c ${{ p }}", ""},
		{"code: x\n    command: sh -c \"echo ${{ p }}\"", ""},
		{"code: x", "  environment: {setup: 'pip install ${{ p }}'}\n"},
		{"code: x", "  environment: {packages: ['${{ p }}']}\n"},
		{"code: x", "  environment: {env: {LD_PRELOAD: '${{ p }}'}}\n"},
		{"code: x", "  environment: {secrets: {A: '${{ p }}'}}\n"},
		{"code: x", "  environment: {secrets: {A: runner/github}}\n"},
	} {
		text := fmt.Sprintf(base, x[0], x[1])
		q.Lock()
		_, _, err := q.checkTemplate(text, "")
		q.Unlock()
		if err == nil {
			t.Errorf("accepted:\n%s", text)
		}
	}
}

func TestBuiltinTemplates(t *testing.T) {
	q, url := newMain(t)
	list := builtinTemplates()
	if len(list) != 10*len(languages()) {
		t.Fatal("templates:", len(list))
	}
	plain := addUser(t, q, "plain", false)
	for _, b := range list {
		text := b.Versions[0].Text
		h := templateHead(text)
		if h.about == nil || h.about.Inputs == "" || h.about.Outputs == "" || h.about.Needs == "" || h.about.Devices == "" || h.about.Limits == "" {
			t.Error(b.ID, "is not described")
		}
		q.Lock()
		_, _, err := q.checkTemplate(text, "")
		q.Unlock()
		if err != nil {
			t.Error(b.ID, err)
		}
		if strings.HasPrefix(b.ID, builtinID+"github") != h.open {
			t.Error(b.ID, "open")
		}
	}
	id := builtinID + "training"
	run := workRequest{Action: "launch", Template: id, Check: true}
	var p taskPlan
	if work(url, plain, run, &p); p.State != "invalid" {
		t.Fatal("a builtin template needs approval too", p)
	}
	if err := work(url, "admin", workRequest{Action: "template-approve", ID: id}, nil); err != nil {
		t.Fatal(err)
	}
	if err := work(url, plain, run, &p); err != nil || p.Runs != 12 {
		t.Fatalf("%v %+v", err, p)
	}
	if work(url, "admin", workRequest{Action: "template-approve", ID: builtinID + "github"}, nil) == nil {
		t.Fatal("a template with a free program was approved")
	}
}

func TestSecretsStayOnMain(t *testing.T) {
	q, url := newMain(t)
	value := "s3cr3t-value-42"
	if err := work(url, "admin", workRequest{Action: "secret-save", Secret: &secretRequest{Name: "db", Value: value}}, nil); err != nil {
		t.Fatal(err)
	}
	spec := "orbita: 1\nname: s\ntask:\n  program: {code: 'print(1)'}\n  environment: {secrets: {DB: db}}\n"
	var out started
	if err := work(url, "admin", workRequest{Action: "launch", Text: spec}, &out); err != nil {
		t.Fatal(err)
	}
	n := node("a", 2)
	n.Code, n.Level = true, agentLevel
	poll := func() []Job {
		t.Helper()
		var jobs []Job
		if err := call(url, "poll", "worker", Poll{Node: n}, &jobs); err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	if len(poll()) != 0 {
		t.Fatal("a secret went to a device nobody trusts")
	}
	if err := call(url, "action", "admin", request{Action: "trust", Task: Task{Name: "a"}}, new(any)); err != nil {
		t.Fatal(err)
	}
	jobs := poll()
	if len(jobs) != 1 || jobs[0].SecretEnv["DB"] != value {
		t.Fatal("the trusted device got no value")
	}
	for _, path := range []string{"status", "work", "action"} {
		body := any(nil)
		switch path {
		case "work":
			body = workRequest{Action: "secrets"}
		case "action":
			body = request{Action: "detail", ID: out.ID}
		}
		var raw json.RawMessage
		if err := call(url, path, "admin", body, &raw); err != nil || bytes.Contains(raw, []byte(value)) {
			t.Fatal(path, "shows the value", err)
		}
	}
	for _, f := range []string{"yaml", "json"} {
		var text struct{ Text string }
		if err := work(url, "admin", workRequest{Action: "export", ID: out.ID, Format: f}, &text); err != nil || strings.Contains(text.Text, value) || !strings.Contains(text.Text, "db") {
			t.Fatal(err, text.Text)
		}
	}
	q.Lock()
	b, _ := json.Marshal(q.database)
	id := q.Secrets[0].ID
	q.Unlock()
	if bytes.Contains(b, []byte(value)) {
		t.Fatal("the value is stored in the open")
	}
	// Revoked: the waiting task gets a clear reason.
	if err := work(url, "admin", workRequest{Action: "secret-delete", ID: id}, nil); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	if j, _ := q.find(out.ID); q.missingSecret(j) != "DB" {
		t.Fatal("the task does not know its secret is gone")
	}
}

func TestMaskWriter(t *testing.T) {
	var got bytes.Buffer
	m := newMask(map[string]string{"A": "password1", "B": "xy", "C": "line-one\nline-two"}, func(b []byte) { got.Write(b) })
	for _, s := range []string{"a pass", "word1 b xy ", "line-", "two c", " tail"} {
		m.Write([]byte(s))
	}
	m.flush()
	if want := "a " + secretMask + " b xy " + secretMask + " c tail"; got.String() != want {
		t.Fatalf("%q", got.String())
	}
}

func fakeRepo(t *testing.T, q *queue) *map[string]string {
	t.Helper()
	refs := map[string]string{"main": strings.Repeat("a", 40), "dev": strings.Repeat("b", 40)}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/repos/me/app")
		if r.Header.Get("Authorization") != "Bearer gh-token" {
			http.Error(w, `{"message":"no"}`, 404)
			return
		}
		switch {
		case p == "":
			fmt.Fprint(w, `{"default_branch":"main","private":true}`)
		case strings.HasPrefix(p, "/commits/"):
			ref := strings.TrimPrefix(p, "/commits/")
			sha := refs[ref]
			if len(ref) == 40 {
				sha = ref
			}
			if sha == "" {
				http.Error(w, `{"message":"no ref"}`, 404)
				return
			}
			fmt.Fprintf(w, `{"sha":%q,"commit":{"message":"m","author":{"name":"n"}}}`, sha)
		case strings.HasPrefix(p, "/zipball/"):
			z := zip.NewWriter(w)
			f, _ := z.Create("me-app-abc/src/run.py")
			fmt.Fprintf(f, "print(%q)", strings.TrimPrefix(p, "/zipball/"))
			z.Close()
		case strings.HasPrefix(p, "/compare/"):
			fmt.Fprint(w, `{"files":[{"filename":"docs/readme.md"}]}`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	t.Cleanup(s.Close)
	q.gh = newGitHub(s.URL)
	return &refs
}

func TestTaskFromGitHub(t *testing.T) {
	q, url := newMain(t)
	refs := fakeRepo(t, q)
	work(url, "admin", workRequest{Action: "secret-save", Secret: &secretRequest{Name: "gh", Value: "gh-token"}}, nil)
	spec := "orbita: 1\nname: repo\ntask:\n  program: {git: {repo: https://github.com/me/app, ref: dev, token: gh}, command: python run.py, folder: src}\n"
	var first, same, last started
	if err := work(url, "admin", workRequest{Action: "launch", Text: spec}, &first); err != nil {
		t.Fatal(err)
	}
	if first.Git == nil || first.Git.SHA != strings.Repeat("b", 40) || first.Folder != "src" {
		t.Fatalf("%+v", first.Git)
	}
	rd, _, err := q.openModule(first.Module)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.ReadFrom(rd)
	rd.Close()
	z, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil || z.File[0].Name != "src/run.py" {
		t.Fatal(err, z)
	}
	(*refs)["dev"] = strings.Repeat("c", 40)
	if err := work(url, "admin", workRequest{Action: "relaunch", ID: first.ID}, new(any)); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	same.Submitted = &Submitted{Job: q.Jobs[len(q.Jobs)-1]}
	q.Unlock()
	if err := work(url, "admin", workRequest{Action: "relaunch", ID: first.ID, Latest: true}, &last); err != nil {
		t.Fatal(err)
	}
	if same.Git.SHA != first.Git.SHA || same.Module != first.Module || last.Git.SHA != strings.Repeat("c", 40) {
		t.Fatal("same:", same.Git, "latest:", last.Git)
	}
	if work(url, "admin", workRequest{Action: "launch", Text: strings.Replace(spec, ", token: gh", "", 1)}, nil) == nil {
		t.Fatal("a private repository opened without its token")
	}
}

// A task written back as a description makes the same task.
func TestExportMakesTheSameTask(t *testing.T) {
	q, url := newMain(t)
	r := pyTask("Экспорт")
	r.Binary = []byte("print('export')\n")
	r.Mode, r.Batch, r.Merge = "distributed", []string{"1", "два", "3; 4"}, "lines"
	r.CPU, r.MiB, r.PartCPU, r.PartMiB, r.KeepGoing = 4, 1024, 2, 512, true
	r.Env, r.Labels, r.Retries, r.Priority, r.Timeout, r.Packages, r.OutputDir = map[string]string{"A": "б"}, []string{"ssd"}, 2, 3, 100, []string{"numpy"}, "out/dir"
	var a Job
	if err := call(url, "submit", "admin", r, &a); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"yaml", "json"} {
		var text struct{ Text string }
		if err := work(url, "admin", workRequest{Action: "export", ID: a.ID, Format: format}, &text); err != nil {
			t.Fatal(err)
		}
		var b started
		if err := work(url, "admin", workRequest{Action: "launch", Text: text.Text}, &b); err != nil {
			t.Fatal(err, text.Text)
		}
		x, y := a, b.Job
		x.ID, x.Created, x.Doc, y.ID, y.Created, y.Doc = "", 0, "", "", 0, ""
		m, _ := json.Marshal(x)
		n, _ := json.Marshal(y)
		if !bytes.Equal(m, n) {
			t.Fatalf("%s:\n%s\n%s", format, m, n)
		}
	}
	q.Lock()
	defer q.Unlock()
	if got := pendingNames(q); len(got) != 3 {
		t.Fatal(got)
	}
}

func TestTrialRunsOneVariant(t *testing.T) {
	q, url := newMain(t)
	spec := sweepSpec + "  control: {after: []}\nschedule: {cron: \"0 3 * * *\"}\n"
	var out started
	if err := work(url, "admin", workRequest{Action: "launch", Text: spec, Trial: &trialPick{Index: 5}}, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Trial || out.Plan != nil || out.Vars["learning_rate"] != "0.1" || out.Vars["epochs"] != "5" || out.Vars["batch_size"] != "32" || !strings.HasPrefix(out.OutputDir, "Пробные запуски/") {
		t.Fatalf("%+v", out.Job)
	}
	if len(q.Schedules) != 0 || len(q.Jobs) != 1 {
		t.Fatal("a trial started more than one run")
	}
}
