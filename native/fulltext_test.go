package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type fullAgent struct{ *realAgent }

func newFullAgent(t *testing.T) fullAgent {
	a := newRealAgent(t)
	call(a.url, "action", "admin", request{Action: "trust", Task: Task{Name: "real"}}, new(any))
	return fullAgent{a}
}

func (a fullAgent) finish(text string) Job {
	a.t.Helper()
	j := a.launch(text)
	for range 300 {
		if now := a.job(j.ID); now.State != "pending" {
			if now.State != "done" {
				a.t.Fatal(now.State, now.Error)
			}
			return now
		}
		if len(a.run(a.t.Context())) == 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	a.t.Fatal("the task does not end")
	return j
}

func (a fullAgent) download(id string) string {
	a.t.Helper()
	req, _ := http.NewRequest("POST", a.url+"/download", strings.NewReader(`{"ID":"`+id+`"}`))
	req.Header.Set("Authorization", "Bearer admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 {
		a.t.Fatal(resp.Status, err)
	}
	return string(b)
}

// What does not fit into a result is a file: of one task, of a merged group
// and for the task that reads them.
func TestLongOutputs(t *testing.T) {
	a := newFullAgent(t)
	line := func(n int) string {
		return fmt.Sprintf("%d Строка \"с кавычками\", <и> знаками %s", n, strings.Repeat("ы", 40))
	}
	code := func(lines int) string {
		return fmt.Sprintf(`
    code: |
      import sys
      sys.stdout.reconfigure(encoding="utf-8", newline="\n")
      n = int(sys.stdin.read())
      for i in range(%d):
          print(f'{n * 100000 + i} Строка "с кавычками", <и> знаками ' + "ы" * 40)
`, lines)
	}
	const lines = 12000 // 1.5 MiB
	whole := func(n int) string {
		var b strings.Builder
		for i := range lines {
			b.WriteString(line(n*100000+i) + "\n")
		}
		return b.String()
	}
	one := a.finish("orbita: 1\nname: Один/раз\ntask:\n  program:" + code(lines) + "  input: {text: \"7\"}\n  resources: {memory_mib: 256}\n")
	if one.Full == "" || !one.Cut || one.FullSize != int64(len(whole(7))) || !isCut(one.Output) && !one.Stored {
		t.Fatal(one.Full, one.Cut, one.FullSize)
	}
	if got := a.download(one.ID); got != whole(7) {
		t.Fatal(len(got))
	}
	next := a.finish("orbita: 1\nname: Дальше\ntask:\n  program:\n    code: |\n      import sys, hashlib\n      print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())\n  input: {from: " + one.ID + "}\n  resources: {memory_mib: 256}\n")
	if got := strings.TrimSpace(a.download(next.ID)); got != digest([]byte(whole(7))) {
		t.Fatal(got)
	}
	for _, how := range []string{"lines", "json", "table", "parts"} {
		j := a.finish("orbita: 1\nname: Части " + how + "\ntask:\n  program:" + code(lines) + "  input: {values: [\"1\", \"2\", \"3\"]}\n  distribute: {merge: " + how + "}\n  resources: {memory_mib: 256}\n")
		if j.Full == "" || len(a.job(j.ID).Outputs) != 0 {
			t.Fatal(how, j.Full, j.Outputs)
		}
		got := a.download(j.ID)
		var texts []string
		switch how {
		case "lines":
			if got != strings.TrimRight(whole(1)+whole(2)+whole(3), "\n") {
				t.Fatal(len(got))
			}
			continue
		case "json":
			if err := json.Unmarshal([]byte(got), &texts); err != nil {
				t.Fatal(err)
			}
		case "table":
			rows, err := csv.NewReader(strings.NewReader(got)).ReadAll()
			if err != nil || len(rows) != 4 {
				t.Fatal(err, len(rows))
			}
			for _, r := range rows[1:] {
				texts = append(texts, r[len(r)-1]+"\n")
			}
		case "parts":
			var list []partResult
			if err := json.Unmarshal([]byte(got), &list); err != nil {
				t.Fatal(err)
			}
			for _, p := range list {
				texts = append(texts, p.Output.(string)+"\n")
			}
		}
		if !slices.Equal(texts, []string{whole(1), whole(2), whole(3)}) {
			t.Fatal(how, len(texts))
		}
	}
	// Texts of deleted tasks go, those moved elsewhere stay.
	count := func() (n int) {
		a.q.Lock()
		defer a.q.Unlock()
		for i := range a.q.Files {
			if fullOf(a.q.Files[i].Name) != "" {
				n++
			}
		}
		return n
	}
	before := count()
	if err := call(a.url, "action", "admin", request{Action: "delete", ID: one.ID}, new(any)); err != nil {
		t.Fatal(err)
	}
	a.q.Lock()
	a.q.pruneFull(time.Now().Add(time.Hour))
	a.q.Unlock()
	if after := count(); before != 1+4*4 || after != before-1 {
		t.Fatal(before, after)
	}
}

// Long results are merged the same way as short ones.
func TestMergeWriters(t *testing.T) {
	texts := []string{"plain ы\n\n", `{"a": [1, 2.50]}` + "\n", " \n", strings.Repeat("ы", 70000) + "\r\n", "x", `[1] 2`, "\"q\""}
	for _, how := range []string{"lines", "json", "table", "parts"} {
		root := Job{ID: "r", Plan: &Plan{Merge: how, Parts: len(texts)}}
		var short, long []Job
		for i, s := range texts {
			j := Job{ID: fmt.Sprint(i), Index: i + 1, State: "done", Result: Result{Output: s}}
			if i == 4 {
				j.State, j.Error = "failed", "bad, \"very\""
			}
			short = append(short, j)
			j.Full = "f"
			long = append(long, j)
		}
		open := func(j Job) io.ReadSeekCloser { return nopSeekCloser{strings.NewReader(j.Output)} }
		var a, b bytes.Buffer
		if _, err := writeMerged(&a, root, short, open); err != nil {
			t.Fatal(err)
		}
		if _, err := writeMerged(&b, root, long, open); err != nil {
			t.Fatal(err)
		}
		if how == "parts" {
			var x, y []partResult
			if json.Unmarshal(a.Bytes(), &x) != nil || json.Unmarshal(b.Bytes(), &y) != nil {
				t.Fatal(b.String())
			}
			p, _ := json.Marshal(x)
			r, _ := json.Marshal(y)
			a.Reset()
			b.Reset()
			a.Write(p)
			// A blank text is left out when short and empty when long.
			b.Write(bytes.Replace(r, []byte(`"output":"",`), nil, 1))
		}
		if how == "table" {
			x, _ := csv.NewReader(&a).ReadAll()
			y, err := csv.NewReader(&b).ReadAll()
			if err != nil || fmt.Sprint(x) != fmt.Sprint(y) {
				t.Fatal(err)
			}
			continue
		}
		if a.String() != b.String() {
			t.Fatalf("%s:\n%.300s\n%.300s", how, a.String(), b.String())
		}
	}
}

// A chain joins outputs of any size: they pass through Main as a stream.
func TestLongChainMerge(t *testing.T) {
	a := newFullAgent(t)
	const lines = 40_000 // 2.6 MiB each
	stage := func(id, char string) string {
		return fmt.Sprintf("  - id: %s\n    task:\n      program:\n        code: |\n          import sys\n          sys.stdout.reconfigure(encoding='utf-8', newline='\\n')\n          for i in range(%d): print(i, '%s' * 30, '\"<и>')\n      resources: {memory_mib: 256}\n", id, lines, char)
	}
	whole := func(char string) string {
		var b strings.Builder
		for i := range lines {
			fmt.Fprintf(&b, "%d %s \"<и>\n", i, strings.Repeat(char, 30))
		}
		return b.String()
	}
	run := func(text string) ChainRun {
		t.Helper()
		var s started
		if err := work(a.url, "admin", workRequest{Action: "launch", Text: text}, &s); err != nil {
			t.Fatal(err)
		}
		for range 600 {
			a.q.Lock()
			a.q.runChains(time.Now())
			c := *a.q.chain(s.Chain)
			a.q.Unlock()
			if c.State != "running" {
				return c
			}
			if len(a.run(t.Context())) == 0 {
				time.Sleep(20 * time.Millisecond)
			}
		}
		t.Fatal("the chain does not end")
		return ChainRun{}
	}
	read := func(id string) string {
		t.Helper()
		a.q.Lock()
		f := a.q.storedFile(id)
		if f == nil {
			a.q.Unlock()
			t.Fatal("no file")
		}
		c := *f
		a.q.Unlock()
		rd := a.q.openFile(c)
		defer rd.Close()
		b, err := io.ReadAll(rd)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	head := "orbita: 1\nname: Большая\nstages:\n" + stage("one", "а") + stage("two", "б")
	c := run(head + "  - id: lines\n    after: [one, two]\n    merge: {how: lines, to: Итог/все.txt}\n  - id: json\n    after: [one, two]\n    merge: {how: json}\n  - id: again\n    after: [lines, json]\n    merge: {how: lines}\n")
	if c.State != "done" {
		t.Fatal(c.State, c.Error, c.Stages)
	}
	joined := whole("а") + strings.TrimRight(whole("б"), "\n")
	x := c.stage("lines")
	if !x.Cut || len(x.Output) > maxStageOutput || len(x.Files) != 1 || x.Files[0].File != x.Full || read(x.Full) != joined {
		t.Fatal(x.Cut, len(x.Output), x.Files, x.Full)
	}
	var list []string
	y := c.stage("json")
	if err := json.Unmarshal([]byte(read(y.Full)), &list); err != nil || len(list) != 2 || strings.TrimSpace(list[0]) != strings.TrimSpace(whole("а")) || strings.TrimSpace(list[1]) != strings.TrimSpace(whole("б")) {
		t.Fatal(err, len(list))
	}
	if got := read(c.stage("again").Full); got != joined+"\n"+read(y.Full) {
		t.Fatal(len(got))
	}
	a.q.Lock()
	a.q.pruneFull(time.Now().Add(time.Hour))
	kept := a.q.storedFile(y.Full) != nil
	a.q.Unlock()
	if !kept {
		t.Fatal("the text of a run that is there must stay")
	}
	if c = run(head + "  - id: sum\n    after: [one, two]\n    merge: {how: sum}\n"); c.State != "failed" || !strings.Contains(c.stage("sum").Error, "не число") {
		t.Fatal(c.State, c.stage("sum").Error)
	}
}
