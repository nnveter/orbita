package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const splitChain = `orbita: 1
name: Части
params:
  - {name: source, type: file, required: true}
stages:
  - id: split
    type: split
    task: {program: {code: split}, environment: {files: ["${{ source }}"]}, resources: {memory_mib: 256}}
  - id: work
    type: parts
    after: [split]
    task:
      program: {code: work}
      input: {manifest: "${{ stages.split.job }}"}
      distribute: {merge: parts}
      environment: {env: {TOOLS: "${{ cluster.tools }}"}}
      resources: {cpu: 1, memory_mib: 256, timeout: 100}
  - id: reduce
    type: reduce
    after: [work]
    redo: 1
    task:
      program: {code: reduce}
      input: {from: "${{ stages.work.job }}"}
      environment: {files: ["${{ stages.work.files }}"], streams: ["${{ stages.split.inputs }}"]}
      resources: {memory_mib: 256}
`

// A splitter decides about the number, the needs and the order of the parts;
// results keep that order; the reducer sends one part back; Main restarts in
// the middle; a user repeats one part of the finished chain.
func TestManifestChain(t *testing.T) {
	r := newRobot(t, "a", "b")
	r.nodes[1].Tools = map[string][]string{"ffmpeg": {"7.1"}, "python": {"3.12"}}
	src := r.put("Данные/вход.bin", "0123456789")
	tries := map[string]int{}
	r.answer = func(j Job) Result {
		switch j.Stage {
		case "work":
			out, _ := json.Marshal(map[string]any{"id": j.PartID, "got": json.RawMessage(j.Input)})
			return Result{Output: string(out)}
		case "reduce":
			if r.count("reduce") == 1 {
				return Result{Error: "часть не годится", Redo: []string{"p-2"}}
			}
			if len(j.Attach) != 4 || !j.Attach[3].Stream {
				return Result{Error: fmt.Sprintf("files: %+v", j.Attach)}
			}
		}
		return Result{Output: "ok"}
	}
	r.files = func(j Job) map[string]string {
		switch j.Stage {
		case "split":
			return map[string]string{"manifest.json": `{"version": 1, "parts": [
				{"id": "p-3", "input": {"от": 0, "до": [1, 2]}, "weight": 6, "streams": ["вход.bin"], "bytes": [0, 5]},
				{"id": "p-1", "input": "просто текст 1", "weight": 1, "files": ["extra.txt"], "resources": {"cpu": 2, "memory_mib": 300, "timeout": 900, "labels": []}},
				{"id": "p-2", "input": 7, "weight": 3, "tools": ["ffmpeg>=7"], "resources": {"disk_mib": 0}}]}`, "extra.txt": "рядом"}
		case "work":
			tries[j.PartID]++
			return map[string]string{j.PartID + ".bin": strings.Repeat(j.PartID, tries[j.PartID])}
		}
		return nil
	}
	// The parts after "p-1" with text input answer with JSON as well.
	old := r.answer
	r.answer = func(j Job) Result {
		if j.PartID == "p-1" {
			return Result{Output: "строка"}
		}
		return old(j)
	}
	var out started
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: splitChain, Params: map[string]any{"source": src.Name}}, &out); err != nil {
		t.Fatal(err)
	}
	run := func() *ChainRun { return &r.q.Chains[0] }
	r.until("the parts to appear", func() bool { return run().stage("work").State == "running" })
	r.q.Lock()
	root, _ := r.q.find(run().stage("work").Job)
	parts := byGroup(r.q.Jobs)[root.ID]
	r.q.Unlock()
	if len(parts) != 3 || parts[0].PartID != "p-3" || parts[1].PartID != "p-1" || parts[2].PartID != "p-2" {
		t.Fatalf("parts: %+v", parts)
	}
	if p := parts[1]; p.Resources != (Resources{2, 300}) || p.Timeout != 900 || p.Input != "просто текст 1" || len(p.Attach) != 1 || p.Attach[0].Name != "extra.txt" {
		t.Errorf("%+v", p.Task)
	}
	if p := parts[0]; p.Resources != (Resources{1, 256}) || p.Input != `{"от":0,"до":[1,2]}` || len(p.Attach) != 1 || !p.Attach[0].Stream || p.Attach[0].Until != 5 || p.Attach[0].File != src.ID || len(p.Near) != 1 || p.Env["CLUSTER_PART_ID"] != "p-3" {
		t.Errorf("%+v", p.Task)
	}
	if root.Plan.PartCPU != 2 || root.Plan.PartMiB != 300 || root.Timeout != 900 {
		t.Errorf("the group is counted wrong: %+v", root.Plan)
	}
	if !strings.Contains(root.Env["TOOLS"], `"ffmpeg":1`) {
		t.Error("the stage does not know the devices:", root.Env)
	}

	// Main restarts: the parts and their borders are those of the manifest.
	q2, err := openQueue(r.q.file)
	if err != nil {
		t.Fatal(err)
	}
	q2.eagerRules = true
	q2.adoptBuffered() // the first look of the repair
	s := httptest.NewServer(q2.api("admin", "worker"))
	defer s.Close()
	r.q, r.url = q2, s.URL
	r.until("the end", func() bool { return run().State != "running" })
	if c := run(); c.State != "done" || c.stage("reduce").Redone != 1 || c.stage("split").Attempt != 1 {
		t.Fatalf("%s %+v", c.Error, c.Stages)
	}
	if r.count("work") != 4 || r.count("reduce") != 2 {
		t.Fatal("runs:", r.ran)
	}
	r.q.Lock()
	for _, p := range byGroup(r.q.Jobs)[root.ID] {
		if p.PartID == "p-2" {
			if p.Worker != "b" || len(p.Tries) != 2 {
				t.Errorf("p-2 ran on %s, %d attempts", p.Worker, len(p.Tries))
			}
		} else if len(p.Tries) != 1 {
			t.Error("another part ran again:", p.PartID)
		}
	}
	r.q.Unlock()
	check := func(tries int) {
		t.Helper()
		var list []partResult
		if err := json.Unmarshal([]byte(run().stage("work").Output), &list); err != nil {
			t.Fatal(err, run().stage("work").Output)
		}
		ids := []string{}
		for _, x := range list {
			ids = append(ids, x.ID)
			if len(x.Files) != 1 || x.Files[0].Name != x.ID+".bin" {
				t.Errorf("files of %s: %+v", x.ID, x.Files)
			}
		}
		if !slices.Equal(ids, []string{"p-3", "p-1", "p-2"}) || list[1].Output != "строка" || list[2].Attempts != tries {
			t.Fatalf("%+v", list)
		}
		if m, ok := list[0].Output.(map[string]any); !ok || m["id"] != "p-3" {
			t.Errorf("%+v", list[0].Output)
		}
		r.q.Lock()
		defer r.q.Unlock()
		f := r.q.storedFile(list[2].Files[0].File)
		if f == nil || !f.live() || f.Size != int64(3*tries) {
			t.Errorf("the file of p-2 is not that of its last attempt: %+v", f)
		}
	}
	check(2)

	if err := work(r.url, "admin", workRequest{Action: "chain-redo", ID: out.Chain, Stage: "work", workMore: workMore{Parts: []string{"p-9"}}}, nil); err == nil {
		t.Fatal("an unknown part was repeated")
	}
	if err := work(r.url, "admin", workRequest{Action: "chain-redo", ID: out.Chain, Stage: "work", workMore: workMore{Parts: []string{"p-2"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if run().State != "running" || run().stage("reduce").State != "waiting" {
		t.Fatalf("%+v", run().Stages)
	}
	r.until("the second end", func() bool { return run().State != "running" })
	if run().State != "done" || r.count("work") != 5 || r.count("reduce") != 3 || r.count("split") != 1 {
		t.Fatal(run().Error, r.ran)
	}
	check(3)
}

// A failed part leaves the chain failed; repeating what failed keeps the rest.
func TestRedoOfFailedParts(t *testing.T) {
	r := newRobot(t, "a")
	broken := true
	r.answer = func(j Job) Result {
		switch {
		case j.Stage == "split":
			return Result{Output: `{"version":1,"parts":[{"id":"1","weight":1},{"id":"2","weight":3},{"id":"3"}]}`}
		case j.PartID == "2" && broken:
			return Result{Error: "сбой"}
		}
		return Result{Output: j.PartID}
	}
	src := r.put("a.bin", "x")
	var out started
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: splitChain, Params: map[string]any{"source": src.ID}}, &out); err != nil {
		t.Fatal(err)
	}
	run := func() *ChainRun { return &r.q.Chains[0] }
	r.until("the failure", func() bool { return run().State == "failed" })
	broken = false
	before := r.count("work")
	if err := work(r.url, "admin", workRequest{Action: "chain-redo", ID: out.Chain, Stage: "work"}, nil); err != nil {
		t.Fatal(err)
	}
	var share *float64
	r.until("the end", func() bool {
		if root, ok := r.q.find(run().stage("work").Job); ok && share == nil && root.State == "pending" {
			share = r.q.workShare(r.q.partsOf(root.ID))
		}
		return run().State != "running"
	})
	if run().State != "done" || r.count("work") > before+2 {
		t.Fatal(run().Error, r.ran)
	}
	if share == nil || *share < 0.19 || *share > 0.41 { // 1 or 2 of 5: a part without a weight has 1
		t.Error("progress by weight:", share)
	}
}

func TestManifestIsChecked(t *testing.T) {
	r := newRobot(t, "a")
	part := `{"id": "%s"}`
	currentLimits.Store(&Limits{Queue: 2000, FileParts: 512, ProgramMiB: 1024, UnpackMiB: 4096, RepoMiB: 1024, BuildMiB: 2048, ArchiveMiB: 20 << 10, CheckpointMiB: 4096})
	defer currentLimits.Store(nil)
	many := make([]string, 2001)
	for i := range many {
		many[i] = fmt.Sprintf(part, fmt.Sprint("p", i))
	}
	for text, want := range map[string]string{
		`{"parts": [{"id": "1"}]}`:                                                                    "Версия",
		`{"version": 1, "parts": []}`:                                                                 "не содержит",
		`{"version": 1, "parts": [{"id": "1"}, {"id": "1"}]}`:                                         "уже используется",
		`{"version": 1, "parts": [{"id": "../x"}]}`:                                                   "id",
		`{"version": 1, "parts": [{"id": "1", "weight": -1}]}`:                                        "weight",
		`{"version": 1, "parts": [{"id": "1", "command": "rm"}]}`:                                     "command",
		`{"version": 1, "parts": [{"id": "1", "files": ["нет такого"]}]}`:                             "не найден",
		`{"version": 1, "parts": [{"id": "1", "tools": ["; rm"]}]}`:                                   "Требование",
		`{"version": 1, "parts": [{"id": "1", "resources": {"cpu": 99999}}]}`:                         "CPU",
		`{"version": 1, "parts": [{"id": "1", "resources": {"gpu": {"vendors": ["acme"]}}}]}`:         "acme",
		`{"version": 1, "parts": [{"id": "1", "input": "` + strings.Repeat("x", inlineInput) + `"}]}`: "64 КиБ",
		`{"version": 1, "parts": [` + strings.Join(many, ",") + `]}`:                                  "очереди",
		`{"version": 1, "parts": [{"id": "1"}]} {}`:                                                   "лишние",
		`не json`: "не прочитан",
	} {
		f := r.put("m.json", text)
		spec := "orbita: 1\nname: x\ntask: {program: {code: x}, input: {manifest: " + f.ID + "}, resources: {memory_mib: 256}}"
		if err := work(r.url, "admin", workRequest{Action: "launch", Text: spec}, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", clipName(text, 80), err)
		}
		var p taskPlan
		if work(r.url, "admin", workRequest{Action: "launch", Check: true, Text: spec}, &p); p.State != "invalid" {
			t.Errorf("%s: the check says %s", clipName(text, 80), p.State)
		}
	}
	r.t.Helper()
	// One part is a group too: the reducer sees the same shape.
	f := r.put("one.json", `{"version": 1, "parts": [{"id": "only", "input": [1]}]}`)
	var s started
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: "orbita: 1\nname: x\ntask: {program: {code: x}, input: {manifest: one.json}, distribute: {merge: parts}, resources: {memory_mib: 256}}"}, &s); err != nil {
		t.Fatal(f.Name, err)
	}
	r.step()
	if j, _ := r.q.find(s.ID); j.State != "done" || !strings.Contains(j.Output, `"id":"only"`) {
		t.Fatalf("%s %s", j.State, j.Output)
	}
	// A task outside of a chain repeats its parts in place too.
	if err := work(r.url, "admin", workRequest{Action: "chain-redo", ID: s.ID, workMore: workMore{Parts: []string{"only"}}}, nil); err != nil {
		t.Fatal(err)
	}
	r.step()
	if j, _ := r.q.find(s.ID); j.State != "done" || len(r.ran) != 2 {
		t.Fatalf("%s %v", j.State, r.ran)
	}
}

// The parts of a user stay within what the user may do, whatever the
// splitter writes.
func TestManifestRespectsRights(t *testing.T) {
	r := newRobot(t, "a", "own")
	key := addUser(t, r.q, "u", true)
	r.q.Lock()
	r.q.Shared["a"] = true
	r.q.Unlock()
	secret := r.put("Личное/тайна.txt", "x")
	r.step()
	for text, want := range map[string]string{
		`{"id": "1", "resources": {"device": "own"}}`:          "недоступно",
		`{"id": "1", "resources": {"gpu": {"memory_mib": 1}}}`: "видеокарт",
		`{"id": "1", "resources": {"memory_mib": 90000000}}`:   "лимит",
		`{"id": "1", "files": ["` + secret.ID + `"]}`:          "не найден",
		`{"id": "1", "streams": ["Личное/тайна.txt"]}`:         "не найден",
	} {
		f, err := r.q.storeText("u", "m.json", []byte(`{"version": 1, "parts": [`+text+`]}`))
		if err != nil {
			t.Fatal(err)
		}
		spec := "orbita: 1\nname: x\ntask: {program: {code: x}, input: {manifest: " + f.ID + "}, resources: {memory_mib: 256}}"
		if err := work(r.url, key, workRequest{Action: "launch", Text: spec}, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// Files of attempts that did not count never reach the result: not those of
// a run that was lost after sending them, nor those of a slow part whose
// copy was faster, nor a file that arrives too late.
func TestOutputsOfOneAttempt(t *testing.T) {
	r := newRobot(t, "a", "b")
	send := func(n Node, j Job, name, text string) int {
		req, _ := http.NewRequest("POST", r.url+"/storage/output?job="+j.ID+"&name="+name, strings.NewReader(text))
		req.Header.Set("Authorization", "Bearer worker")
		req.Header.Set("X-Orbita-Session", n.Session)
		req.Header.Set("X-Orbita-Name", n.Name)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	poll := func(n Node, results map[string]Result) []Job {
		var jobs []Job
		if err := call(r.url, "poll", "worker", Poll{Node: n, Results: results}, &jobs); err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	var s started
	r.put("m.json", `{"version": 1, "parts": [{"id": "1"}, {"id": "2"}]}`)
	if err := work(r.url, "admin", workRequest{Action: "launch", Text: "orbita: 1\nname: Итог\ntask: {program: {code: x}, input: {manifest: m.json}, distribute: {merge: parts}, resources: {cpu: 2, memory_mib: 256}, control: {retries: 2}}"}, &s); err != nil {
		t.Fatal(err)
	}
	a, b := r.nodes[0], r.nodes[1]
	first := poll(a, nil)[0]
	if send(a, first, "out.bin", "старый") != 200 || send(a, first, "только-старый.bin", "x") != 200 {
		t.Fatal("not accepted")
	}
	poll(a, map[string]Result{first.ID: {Error: "сеть", Fail: "network"}})
	var again Job
	for _, n := range []Node{b, a} { // another device goes first
		for _, j := range poll(n, nil) {
			if j.ID == first.ID && again.ID == "" {
				again = j
				if send(n, j, "out.bin", "новый файл") != 200 {
					t.Fatal("the second attempt was refused")
				}
				// Meanwhile a copy of the part runs and wins.
				r.q.Lock()
				c := Job{Task: j.Task, ID: "COPY-OF-SLOW", Parent: j.Parent, Index: j.Index, State: "pending", Spec: j.ID}
				db := r.q.database
				db.Jobs = append(slices.Clone(r.q.Jobs), c)
				if err := r.q.save(db); err != nil {
					t.Fatal(err)
				}
				r.q.leases[c.ID] = lease{Owner: a.Session, Until: time.Now().Add(time.Minute), Started: time.Now()}
				r.q.Unlock()
				if send(a, c, "out.bin", "быстрая копия") != 200 {
					t.Fatal("the copy was refused")
				}
				poll(a, map[string]Result{c.ID: {Output: "копия"}})
				if send(n, j, "out.bin", "опоздал") != 403 {
					t.Fatal("a file of the loser was accepted")
				}
			}
		}
	}
	r.q.Lock()
	defer r.q.Unlock()
	root, _ := r.q.find(s.ID)
	var got []string
	for _, o := range root.Outputs {
		f := r.q.storedFile(o.File)
		got = append(got, f.Name+"="+readLocked(t, r.q, *f))
	}
	if !slices.Equal(got, []string{fmt.Sprintf("Итог/part-%04d/out.bin=быстрая копия", first.Index)}) {
		t.Fatal(got)
	}
	left := 0
	for _, f := range r.q.Files {
		if strings.HasPrefix(f.Name, "Итог/") {
			left++
		}
	}
	if left != 1 {
		t.Error("files of the losers stay:", left)
	}
}

func readLocked(t *testing.T, q *queue, f StoredFile) string {
	t.Helper()
	q.Unlock()
	defer q.Lock()
	return readStored(t, q, f)
}

// A device that has just connected and still tries its encoders is waited
// for; one that has said it cannot is not.
func TestVariantsWaitForNewDevices(t *testing.T) {
	r := newRobot(t, "a")
	r.nodes[0].Tools = map[string][]string{"python": {"3.12"}, "ffmpeg": {"7.1"}, mediaPending: {"0"}}
	r.answer = func(j Job) Result {
		if j.Stage == "split" {
			return Result{Output: `{"version":1,"parts":[{"id":"1","input":{"x":1}}],"variants":[{"tools":["ffmpeg.av1_nvenc"],"input":{"by":"card"}},{"tools":["ffmpeg.libx264"],"input":{"by":"cpu","x":2},"resources":{"cpu":2}}]}`}
		}
		return Result{Output: "ok"}
	}
	src := r.put("a.bin", "x")
	id := r.launch(workRequest{Action: "launch", Text: splitChain, Params: map[string]any{"source": src.ID}}).Chain
	stage := func() StageRun { return *r.q.chain(id).stage("work") }
	r.until("a note", func() bool {
		return strings.Contains(stage().Note, "выполняет проверку программ")
	})
	r.nodes[0].Tools = map[string][]string{"python": {"3.12"}, "ffmpeg": {"7.1"}, "ffmpeg.libx264": {"7.1"}}
	r.until("the parts", func() bool { return stage().Job != "" })
	p := byGroup(r.q.Jobs)[stage().Job][0]
	if p.Input != `{"by":"cpu","x":1}` || p.CPU != 2 || !slices.Equal(p.Tools, []string{"ffmpeg.libx264"}) {
		t.Fatalf("%s %+v %v", p.Input, p.Resources, p.Tools)
	}
	r.nodes[0].Tools = map[string][]string{"python": {"3.12"}, "ffmpeg": {"7.1"}}
	r.until("the end", func() bool { return r.q.chain(id).State != "running" })
	id = r.launch(workRequest{Action: "launch", Text: splitChain, Params: map[string]any{"source": src.ID}}).Chain
	r.until("a refusal", func() bool { return stage().State == "failed" })
	if !strings.Contains(stage().Error, "нет ffmpeg.libx264") {
		t.Fatal(stage().Error)
	}
}
