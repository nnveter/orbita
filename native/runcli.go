package main

// Command line for descriptions: cluster run | check | export | templates |
// logs. A description is a YAML or JSON file; programs it names by a path
// next to it are packed and sent along.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const runUsage = `cluster run FILE.yaml [flags]              start a task or a chain
cluster run template:ID [flags]            start a template
cluster check FILE.yaml|template:ID        check without starting anything
cluster export ID [-json] [-o FILE]        a task or a chain as a description
cluster templates [TEXT]                   templates open to you
cluster logs ID [-part N]                  the log of a task
cluster redo ID [-stage NAME] [PART...]    run parts of a task or of a stage of a
                                           chain again, without names those that failed

  -p NAME=VALUE     a parameter; lists and ranges as JSON; may be repeated
  -params FILE      parameters from a JSON file
  -project FOLDER   folder with the program instead of the one in the file
  -name NAME        name of the task
  -check            check only
  -trial N          run only part N to try, 1 for the first
  -wait             wait for the end and print the result; of a series, every
                    task in order: one failure makes the command fail
  -id-only          print only the ID: of the task, of every task of a series, of
                    the chain, or of the schedule when nothing starts now

"program: {file: PATH}" may name a script, an archive or a folder. A folder is
packed without .git, venv, node_modules, what .gitignore and .orbitaignore
list, and files that look like secrets (.env, keys).

Common flags: -server https://main (or CLUSTER_SERVER).
The key is CLUSTER_ADMIN_TOKEN: the administrator's or a user's key.`

type paramFlags map[string]any

func (p paramFlags) String() string { return "" }
func (p paramFlags) Set(v string) error {
	name, value, ok := strings.Cut(v, "=")
	if !ok || name == "" {
		return errors.New("expected name=value")
	}
	p[name] = value
	if strings.HasPrefix(value, "[") || strings.HasPrefix(value, "{") {
		var x any
		if err := json.Unmarshal([]byte(value), &x); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		p[name] = x
	}
	return nil
}

type runClient struct{ base, key string }

var slowClient = &http.Client{Timeout: 10 * time.Minute, CheckRedirect: client.CheckRedirect}

// work asks Main; mistakes of a description come back line by line.
func (c runClient) work(in workRequest, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", c.base+"/work", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	from := slowClient
	text, whole := out.(io.Writer)
	if whole { // a long text takes as long as it takes
		from = &http.Client{CheckRedirect: client.CheckRedirect}
	}
	resp, err := from.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 {
		return unauthorized
	}
	if resp.StatusCode == 200 && whole {
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") { // an older Main
			var old struct{ Text string }
			if err := json.NewDecoder(resp.Body).Decode(&old); err != nil {
				return err
			}
			_, err = io.WriteString(text, old.Text)
			return err
		}
		_, err = io.Copy(text, resp.Body)
		return err
	}
	if resp.StatusCode == 200 {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	said, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	var bad struct{ Errors specErrors }
	if resp.StatusCode != 422 || json.Unmarshal(said, &bad) != nil || len(bad.Errors) == 0 {
		return errors.New(string(bytes.TrimSpace(said)))
	}
	var lines []string
	for _, e := range bad.Errors {
		where := placeText(e.Line, e.Field)
		lines = append(lines, where+": "+e.Text)
	}
	return errors.New(strings.Join(lines, "\n"))
}

func placeText(line int, field string) string {
	if line == 0 {
		return field
	}
	return strings.TrimSuffix(fmt.Sprintf("строка %d, %s", line, field), ", ")
}

func runCLI(cmd string, args []string) {
	f := flag.NewFlagSet(cmd, flag.ExitOnError)
	f.Usage = func() { fmt.Fprintln(os.Stderr, runUsage) }
	base := f.String("server", env("CLUSTER_SERVER", "http://127.0.0.1:8080"), "Main origin")
	params := paramFlags{}
	f.Var(params, "p", "parameter name=value")
	paramFile := f.String("params", "", "JSON file with parameters")
	project := f.String("project", "", "folder with the program")
	name := f.String("name", "", "name of the task")
	check := f.Bool("check", false, "check only")
	trial := f.Int("trial", 0, "run only this part")
	wait := f.Bool("wait", false, "wait for the result")
	idOnly := f.Bool("id-only", false, "print only the ID")
	asJSON := f.Bool("json", false, "export as JSON")
	output := f.String("o", "", "file for the description")
	part := f.Int("part", 0, "part of the task")
	stage := f.String("stage", "", "stage of a chain")
	pos := parseMixed(f, args)
	u, err := url.Parse(strings.TrimRight(*base, "/"))
	if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) {
		log.Fatal("use https://host, or http:// only for this computer")
	}
	log.SetFlags(0)
	c := runClient{u.String(), token("ADMIN")}
	need := func() string {
		if len(pos) != 1 {
			log.Fatal(runUsage)
		}
		return pos[0]
	}
	switch cmd {
	case "templates":
		err = c.templates(strings.Join(pos, " "))
	case "export":
		var out struct{ Text string }
		format := ""
		if *asJSON {
			format = "json"
		}
		if err = c.work(workRequest{Action: "export", ID: need(), Format: format}, &out); err == nil {
			if *output != "" {
				err = os.WriteFile(*output, []byte(out.Text), 0o644)
			} else {
				fmt.Print(out.Text)
			}
		}
	case "logs":
		a := workRequest{Action: "log-file", ID: need(), Format: "text"}
		a.Part = *part
		err = c.work(a, os.Stdout)
	case "redo":
		if len(pos) == 0 {
			log.Fatal(runUsage)
		}
		a := workRequest{Action: "chain-redo", ID: pos[0], Stage: *stage}
		a.Parts = pos[1:]
		var out any
		if err = c.work(a, &out); err == nil {
			fmt.Println("части поставлены в очередь")
		}
	case "run", "check":
		if *paramFile != "" {
			b, err := os.ReadFile(*paramFile)
			if err != nil {
				log.Fatal(err)
			}
			from := map[string]any{}
			if err := json.Unmarshal(b, &from); err != nil {
				log.Fatalf("%s: %v", *paramFile, err)
			}
			for k, v := range from {
				if _, said := params[k]; !said {
					params[k] = v
				}
			}
		}
		req := workRequest{Action: "launch", Params: params, Name: *name, RequestID: rand.Text(), Check: *check || cmd == "check"}
		if *trial > 0 {
			req.Trial = &trialPick{Index: *trial}
		}
		if err = c.prepare(&req, need(), *project); err == nil {
			err = c.start(req, *wait, *idOnly)
		}
	}
	if err != nil {
		log.Fatal(err)
	}
}

// prepare reads a description and sends the programs it names.
func (c runClient) prepare(req *workRequest, source, project string) error {
	if id, ok := strings.CutPrefix(source, "template:"); ok {
		req.Template = id
		return nil
	}
	var text []byte
	var err error
	dir := "."
	if source == "-" {
		text, err = io.ReadAll(io.LimitReader(os.Stdin, 2<<20))
	} else {
		text, err = os.ReadFile(source)
		dir = filepath.Dir(source)
	}
	if err != nil {
		return err
	}
	var parsed struct{ Doc map[string]any }
	if err := c.work(workRequest{Action: "parse", Text: string(text)}, &parsed); err != nil {
		return err
	}
	req.Text = string(text)
	local := localPrograms(parsed.Doc)
	if len(local) == 0 {
		if project != "" {
			return bad("-project нужен описанию, где program.file называет программу")
		}
		return nil
	}
	// The original text is checked first: errors point at its lines.
	first := *req
	first.Check, first.HasBinary = true, true
	var plan taskPlan
	if err := c.work(first, &plan); err != nil {
		return err
	}
	if plan.State == "invalid" || req.Check {
		req.HasBinary, req.Check = true, true
		return nil
	}
	for _, p := range local {
		name := p["file"].(string)
		at := filepath.Join(dir, filepath.FromSlash(name))
		if project != "" {
			at = project
		}
		info, err := os.Stat(at)
		if err != nil {
			return bad("program.file: " + err.Error())
		}
		file, send := filepath.Base(at), at
		if info.IsDir() {
			tmp, err := os.CreateTemp("", "orbita-project-*.zip")
			if err != nil {
				return err
			}
			defer os.Remove(tmp.Name())
			secrets, err := packProject(at, tmp)
			if e := tmp.Close(); err == nil {
				err = e
			}
			if err != nil {
				return err
			}
			file, send = "project.zip", tmp.Name()
			if len(secrets) > 0 {
				log.Printf("не отправлены файлы, похожие на секреты: %s", strings.Join(secrets, ", "))
			}
		}
		kept, err := c.program(file, send)
		if err != nil {
			return err
		}
		p["file"], p["module"] = kept.File, kept.Module
	}
	req.Text = ""
	req.Spec, err = json.Marshal(parsed.Doc)
	return err
}

// localPrograms finds programs given by a path, in the task and in stages.
func localPrograms(doc map[string]any) (out []map[string]any) {
	take := func(v any) {
		t, _ := v.(map[string]any)
		p, _ := t["program"].(map[string]any)
		name, _ := p["file"].(string)
		if name == "" || strings.Contains(name, "${{") {
			return
		}
		for _, other := range []string{"code", "module", "job", "git"} {
			if p[other] != nil {
				return
			}
		}
		out = append(out, p)
	}
	take(doc["task"])
	stages, _ := doc["stages"].([]any)
	for _, s := range stages {
		m, _ := s.(map[string]any)
		take(m["task"])
	}
	return out
}

func (c runClient) start(req workRequest, wait, idOnly bool) error {
	if req.Check {
		var p taskPlan
		if err := c.work(req, &p); err != nil {
			return err
		}
		return printPlan(p)
	}
	var out struct {
		ID, Chain, State string
		SeriesJobs       []string
		Schedule         *Schedule
	}
	if err := c.work(req, &out); err != nil {
		return err
	}
	// Only a schedule was made: its sample task never runs itself.
	later := out.Schedule != nil && out.Chain == "" && (out.ID == "" || out.State == stateTemplate)
	ids := out.SeriesJobs
	if len(ids) == 0 && out.ID != "" {
		ids = []string{out.ID}
	}
	if idOnly {
		switch {
		case later:
			fmt.Println(out.Schedule.ID)
		case out.Chain != "":
			fmt.Println(out.Chain)
		default:
			fmt.Println(strings.Join(ids, "\n"))
		}
	} else {
		switch {
		case later:
			fmt.Println("Создано расписание:", out.Schedule.ID)
		case out.Chain != "":
			fmt.Println("Цепочка запущена:", out.Chain)
		case len(ids) > 1:
			fmt.Printf("Задач поставлено в очередь: %d\n%s\n", len(ids), strings.Join(ids, "\n"))
		default:
			fmt.Println("Задача поставлена в очередь:", out.ID)
		}
		if out.Schedule != nil {
			fmt.Println("Следующий запуск по расписанию:", time.Unix(out.Schedule.Next, 0).Format("02.01.2006 15:04"))
		}
	}
	switch {
	case !wait:
		return nil
	case later:
		log.Print("ожидание не требуется: запуски начнутся по расписанию")
		return nil
	case out.Chain != "":
		return c.waitChain(out.Chain)
	case len(ids) > 1:
		return c.waitSeries(ids)
	}
	return c.waitTask(out.ID)
}

func printPlan(p taskPlan) error {
	fmt.Println(p.Text)
	for _, e := range p.Errors {
		where := placeText(e.Line, e.Field)
		fmt.Printf("  %s: %s\n", where, e.Text)
	}
	for _, w := range p.Warnings {
		fmt.Println("  внимание:", w)
	}
	if p.State == "invalid" {
		return errors.New("описание содержит ошибки")
	}
	if p.Runs > 0 {
		fmt.Printf("Запусков: %d, одновременно до %d, сейчас начнётся %d\n", p.Runs, p.Parallel, p.Start)
	}
	for _, s := range p.Stages {
		fmt.Printf("  этап %s: %s\n", s.ID, s.Text)
	}
	for _, d := range p.Devices {
		if d.Reason != "" {
			fmt.Printf("  %s: %s\n", d.Name, d.Reason)
		} else {
			fmt.Printf("  %s: подходит\n", d.Name)
		}
	}
	return nil
}

// again repeats a question while Main is away for a short time.
func again(ask func() error) error {
	var err error
	for i := range 30 {
		if err = ask(); err == nil || errors.Is(err, unauthorized) {
			return err
		}
		time.Sleep(time.Duration(min(i+1, 5)) * time.Second)
	}
	return err
}

func (c runClient) waitTask(id string) error {
	last := ""
	for {
		var j struct {
			State, Error, Output string
			Live                 *liveView
			Completed, Running   int
			Plan                 *Plan
		}
		if err := again(func() error {
			return send(context.Background(), slowClient, c.base, "action", c.key, map[string]string{"Action": "detail", "ID": id}, &j)
		}); err != nil {
			return err
		}
		now := j.State
		if j.Plan != nil && j.Plan.Parts > 0 {
			now += fmt.Sprintf(": готово %d из %d, выполняется %d", j.Completed, j.Plan.Parts, j.Running)
		} else if j.Live != nil && j.Live.Progress != nil {
			now += strings.TrimRight(fmt.Sprintf(" %d%% %s", int(100**j.Live.Progress), j.Live.Step), " ")
		}
		if now != last {
			log.Print(now)
			last = now
		}
		switch j.State {
		case "done":
			return send(context.Background(), streamClient, c.base, "download", c.key, request{ID: id}, os.Stdout)
		case "failed", "cancelled":
			if j.Error == "" {
				j.Error = j.State
			}
			return errors.New(id + ": " + j.Error)
		}
		time.Sleep(time.Second)
	}
}

// waitSeries waits for every task of a series and prints their results in the
// order of the values. One failure makes the whole command fail.
func (c runClient) waitSeries(ids []string) error {
	type task struct{ Name, State, Error, Input string }
	list := make([]task, len(ids))
	last := ""
	for {
		left := 0
		for i, id := range ids {
			if s := list[i].State; s == "done" || s == "failed" || s == "cancelled" {
				continue
			}
			var j task
			if err := again(func() error {
				return send(context.Background(), slowClient, c.base, "action", c.key, map[string]string{"Action": "detail", "ID": id}, &j)
			}); err != nil {
				return err
			}
			if list[i] = j; j.State != "done" && j.State != "failed" && j.State != "cancelled" {
				left++
			}
		}
		if now := fmt.Sprintf("готово %d из %d", len(ids)-left, len(ids)); now != last {
			log.Print(now)
			last = now
		}
		if left == 0 {
			break
		}
		time.Sleep(time.Second)
	}
	var broken []string
	for i, id := range ids {
		title := fmt.Sprintf("вариант %d", i+1)
		if in := list[i].Input; in != "" {
			title += " (" + clipName(strings.ReplaceAll(in, "\n", " "), 60) + ")"
		}
		if list[i].State != "done" {
			broken = append(broken, fmt.Sprintf("%s, %s: %s", title, id, max(list[i].Error, map[string]string{"cancelled": "отменён"}[list[i].State])))
			continue
		}
		log.Printf("%s, %s:", title, id)
		var b strings.Builder
		if err := send(context.Background(), streamClient, c.base, "download", c.key, request{ID: id}, &b); err != nil {
			return err
		}
		fmt.Println(strings.TrimRight(b.String(), "\r\n"))
	}
	if len(broken) > 0 {
		return fmt.Errorf("не выполнено вариантов: %d из %d\n%s", len(broken), len(ids), strings.Join(broken, "\n"))
	}
	return nil
}

func (c runClient) waitChain(id string) error {
	last := ""
	for {
		var x struct {
			State, Error string
			Stages       []struct{ ID, Name, State, Error, Output string }
		}
		if err := again(func() error { return c.work(workRequest{Action: "chain", ID: id}, &x) }); err != nil {
			return err
		}
		var parts []string
		for _, s := range x.Stages {
			parts = append(parts, s.ID+" "+s.State)
		}
		if now := strings.Join(parts, ", "); now != last {
			log.Print(now)
			last = now
		}
		if x.State != "running" && x.State != "paused" {
			if x.State != "done" {
				for _, s := range x.Stages {
					if s.Error != "" {
						log.Printf("%s: %s", s.ID, s.Error)
					}
				}
				return errors.New("цепочка: " + x.State)
			}
			return nil
		}
		time.Sleep(time.Second)
	}
}

func (c runClient) templates(q string) error {
	var list []struct {
		ID, Name, Description string
		Builtin               bool
		Params                []struct {
			Name, Type string
			Required   bool
		}
	}
	if err := c.work(workRequest{Action: "templates"}, &list); err != nil {
		return err
	}
	sort.SliceStable(list, func(i, j int) bool { return !list[i].Builtin && list[j].Builtin })
	for _, t := range list {
		if q != "" && !strings.Contains(strings.ToLower(t.ID+" "+t.Name+" "+t.Description), strings.ToLower(q)) {
			continue
		}
		var ps []string
		for _, p := range t.Params {
			s := p.Name
			if p.Required {
				s += "*"
			}
			ps = append(ps, s)
		}
		fmt.Printf("template:%s\n  %s\n  параметры: %s\n", t.ID, t.Name, strings.Join(ps, ", "))
	}
	return nil
}

// program sends a file in parts and gives the module that stands for it.
func (c runClient) program(name, path string) (keptProgram, error) {
	f, err := os.Open(path)
	if err != nil {
		return keptProgram{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return keptProgram{}, err
	}
	return sendProgram(func(query string, body io.Reader, size int64, out any) error {
		req, err := http.NewRequest("POST", c.base+"/work/program?"+query, body)
		if err != nil {
			return err
		}
		req.ContentLength = size
		req.Header.Set("Authorization", "Bearer "+c.key)
		resp, err := slowClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			return json.NewDecoder(resp.Body).Decode(out)
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
		err = errors.New(strings.TrimSpace(string(msg)))
		if resp.StatusCode < 500 {
			err = refusal{err}
		}
		return err
	}, name, f, info.Size())
}
