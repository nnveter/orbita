package main

import (
	"crypto/rand"
	_ "embed"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

//go:embed kernels/pi.wasm
var piKernel []byte

// rangesAtMost chooses how large ranges of files in a bucket are.
const rangesAtMost = 10000

type Plan struct {
	Mode           string
	Parts, PartMiB int
	// PartCPU is the CPU of one part (1 by default); the group's CPU and
	// memory bound how many parts run at once.
	PartCPU int `json:",omitempty"`
	// NoSpec turns off copies of slow parts, for programs with side effects.
	NoSpec bool `json:",omitempty"`
	// KeepGoing: a failed part does not stop the others; the result is made
	// of those that succeeded.
	KeepGoing bool `json:",omitempty"`
	// Mesh: all parts start together and exchange data through Main.
	Mesh  bool `json:",omitempty"`
	Merge string
	// Columns name the values of the runs, for a table of results.
	Columns []string `json:",omitempty"`
}
type Progress struct {
	Completed, Running int
	Failed             int `json:",omitempty"`
	Workers            []string
	// MeshVia is the device that leads the exchange; MeshGone: it is away.
	MeshVia  string `json:",omitempty"`
	MeshGone bool   `json:",omitempty"`
	// Share of the work that is done, when the parts have weights.
	Share *float64 `json:",omitempty"`
}
type PartView struct {
	Index         int
	State, Worker string
	DurationMS    int64
	Attempts      int                `json:",omitempty"`
	Error         string             `json:",omitempty"`
	Vars          map[string]string  `json:",omitempty"`
	Metrics       map[string]float64 `json:",omitempty"`
	Fail          string             `json:",omitempty"`
	Use           *runUse            `json:",omitempty"`
	Tries         []attempt          `json:",omitempty"`
	Progress      *float64           `json:",omitempty"`
	Step          string             `json:",omitempty"`
	Started       int64              `json:",omitempty"`
	Checkpoint    string             `json:",omitempty"`
	Why           string             `json:",omitempty"`
	// ID, Weight and Input of a part made by a splitter.
	ID     string       `json:",omitempty"`
	Weight float64      `json:",omitempty"`
	Input  string       `json:",omitempty"`
	Files  []OutputFile `json:",omitempty"`
}
type GroupView struct {
	Job
	Progress
	Items []PartView
	// Of a large group instead of all Items (briefView).
	Pieces      []partPiece            `json:",omitempty"`
	ByWorker    map[string]workerParts `json:",omitempty"`
	Again       int                    `json:",omitempty"` // repeated attempts
	OutputCount int                    `json:",omitempty"`
	// ChainMovedMiB went over the network for the whole chain of the task.
	ChainMovedMiB float64 `json:",omitempty"`
	// Inputs of the runs, when small, so the task can be edited and repeated.
	Inputs []string `json:",omitempty"`
}

func (q *queue) canRunWhole(t Task) bool {
	free := map[string]Resources{}
	for id, p := range q.nodes {
		if !q.Paused[p.Name] && (t.Target == "" || p.Name == t.Target) {
			free[id] = p.Resources
		}
	}
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if l, ok := q.leases[j.ID]; ok {
			r := free[l.Owner]
			r.CPU -= j.CPU
			r.MiB -= j.MiB
			free[l.Owner] = r
		}
	}
	for _, r := range free {
		if t.Resources.fits(r) {
			return true
		}
	}
	return false
}

func (q *queue) submitGroup(a request, now time.Time) (Job, error) {
	t := a.Task
	p := a.Plan
	p.Columns = a.columns
	if p.PartMiB == 0 {
		p.PartMiB = min(256, t.MiB)
	}
	if p.PartMiB < 128 || p.PartMiB > t.MiB {
		return Job{}, bad("Память на часть должна составлять от 128 МиБ до общего лимита памяти")
	}
	if p.PartCPU == 0 || t.Kind == "pi" || t.Kind == "wasm" {
		p.PartCPU = 1
	}
	if p.PartCPU < 1 || p.PartCPU > t.CPU {
		return Job{}, bad("CPU на часть — от 1 до общего лимита CPU")
	}
	if !t.Resources.valid() || len(t.Name) > 160 || t.Timeout < 1 || t.Timeout > maxTimeout {
		return Job{}, bad("Проверьте параметры задачи")
	}
	if p.Parts < 0 {
		return Job{}, bad("Число частей не может быть отрицательным")
	}
	if err := q.roomFor(p.Parts); err != nil {
		return Job{}, err
	}
	inputs := a.Batch
	for _, x := range a.parts {
		inputs = append(inputs, x.input)
	}
	var chunks []string
	var ranges []*FileSlice // beside chunks: the parts of files in a bucket
	var perFile []Attachment
	if t.PerFile {
		if t.Dataset == "" || t.Kind != "local" && t.Kind != "program" && t.Kind != "image" {
			return Job{}, bad("Файлы целиком обрабатывают программы, контейнеры и программы устройств")
		}
		var err error
		if inputs, perFile, err = q.fileRuns(t.Dataset, t.Owner); err != nil {
			return Job{}, err
		}
		if len(inputs) == 0 {
			return Job{}, bad("В выбранной папке нет файлов")
		}
		if p.Merge == "" {
			p.Merge = "lines"
		}
	} else if t.Dataset != "" {
		// One part per chunk of a stored file; a part reads its chunk.
		files, err := q.datasetFiles(t.Dataset, t.Owner)
		if err != nil {
			return Job{}, err
		}
		if t.Kind != "local" && t.Kind != "wasm" && t.Kind != "program" && t.Kind != "grep" && t.Kind != "image" {
			return Job{}, bad("Файл обрабатывают программы, образы контейнеров, профили, модули WebAssembly и поиск текста")
		}
		var far int64
		room := rangesAtMost
		for _, f := range files {
			if room -= len(f.Chunks); f.Remote != nil {
				far += f.Size
				room-- // the last part of a file is a short one
			}
		}
		piece := max(chunkSize(far, 0), far/int64(max(1, room))+1)
		for _, f := range files {
			for _, c := range f.Chunks {
				chunks, ranges = append(chunks, c), append(ranges, nil)
			}
			if f.Remote != nil {
				for _, r := range slicesOf(f, piece) {
					chunks, ranges = append(chunks, ""), append(ranges, r)
				}
			}
		}
		if len(chunks) == 0 {
			return Job{}, bad("В выбранной папке нет файлов")
		}
		inputs = make([]string, len(chunks))
		if p.Merge == "" && t.Kind == "grep" {
			p.Merge = "sum"
		}
	}
	if t.Kind == "pi" {
		if !t.valid() || t.Steps < 2 || len(inputs) > 0 {
			return Job{}, bad("Укажите хотя бы два шага для расчёта π")
		}
		p.Merge = "pi"
		if p.Parts == 0 {
			// Two parts per processor of the devices that can take them, so
			// every device gets work, not only the first to ask.
			cpus := 0
			probe := Job{Task: Task{Kind: "wasm", Resources: Resources{1, p.PartMiB}, Owner: t.Owner, Shared: t.Shared}}
			for _, n := range q.nodes {
				if q.eligible(probe, n.Node) {
					cpus += n.Resources.CPU
				}
			}
			p.Parts = min(int(t.Steps), max(2, 2*min(t.CPU, t.MiB/p.PartMiB, max(1, cpus))))
		}
		if p.Parts < 2 || int64(p.Parts) > t.Steps {
			return Job{}, bad("Количество частей должно быть от 2 до числа шагов")
		}
		a.Binary = piKernel
		inputs = make([]string, p.Parts)
		for i := range inputs {
			lo, hi := t.Steps*int64(i)/int64(p.Parts), t.Steps*int64(i+1)/int64(p.Parts)
			inputs[i] = fmt.Sprintf("%d %d %d", t.Steps, lo, hi)
		}
	} else {
		if t.Kind != "local" && t.Kind != "wasm" && t.Kind != "program" && t.Kind != "grep" && t.Kind != "image" {
			return Job{}, bad("Тип задачи не поддерживает распределение")
		}
		if p.Merge == "" && t.Kind == "grep" {
			p.Merge = "sum"
		}
		if p.Merge == "" {
			p.Merge = "json"
		}
		if p.Merge != "json" && p.Merge != "lines" && p.Merge != "sum" && p.Merge != "table" && p.Merge != "parts" {
			return Job{}, bad("Неизвестный способ объединения")
		}
		if len(inputs) == 0 && chunks == nil {
			for _, line := range strings.Split(t.Input, "\n") {
				if strings.TrimSpace(line) != "" {
					inputs = append(inputs, strings.TrimSuffix(line, "\r"))
				}
			}
		}
		if a.only > 0 { // a trial of one run
			if a.only > len(inputs) {
				return Job{}, bad(fmt.Sprintf("Запуска %d нет, всего их %d", a.only, len(inputs)))
			}
			i := a.only - 1
			inputs = inputs[i : i+1]
			if chunks != nil {
				chunks, ranges = chunks[i:i+1], ranges[i:i+1]
			}
			if perFile != nil {
				perFile = perFile[i : i+1]
			}
			if a.parts != nil {
				a.parts = a.parts[i : i+1]
			}
			p.Parts = 1
		} else if chunks == nil && (len(inputs) < 2 && !t.PerFile && a.parts == nil) {
			return Job{}, bad(fmt.Sprintf("Для распределения нужно не меньше двух запусков, получилось %d", len(inputs)))
		}
		p.Parts = len(inputs)
	}
	if err := q.roomFor(len(inputs) + 1); err != nil {
		return Job{}, err
	}
	if p.Mesh {
		if min(t.CPU/p.PartCPU, t.MiB/p.PartMiB) < p.Parts {
			return Job{}, bad(fmt.Sprintf("Части, обменивающиеся данными, выполняются одновременно: число одновременных запусков должно быть не меньше числа частей (%d)", p.Parts))
		}
		p.NoSpec = true // a copy would join the exchange twice
		t.MeshToken, t.MeshParts = rand.Text()+rand.Text(), p.Parts
	}
	t.Input = ""
	root := Job{Task: t, ID: rand.Text(), Created: now.Unix(), State: "pending", Plan: &p, Doc: a.doc, Origin: a.origin, Lineage: a.lineage}
	db := q.database
	db.Jobs = append(slices.Clone(db.Jobs), root)
	part := t
	part.Params = nil // the root keeps them
	part.Attach = nil // the agent gets the task's files with each run
	part.Resources = Resources{p.PartCPU, p.PartMiB}
	if t.Kind == "pi" {
		part.Kind = "wasm"
		part.Module = digest(piKernel)
	}
	base := part
	if a.parts != nil {
		base.Resources = Resources{max(1, a.eachPart.CPU), a.eachPart.MiB}
		base.DiskMiB, base.Timeout = a.eachPart.disk, a.eachPart.timeout
	}
	for i, input := range inputs {
		if a.parts != nil {
			part = a.parts[i].task(base)
		}
		a.assignInput(&part, i, input)
		if i < len(a.vars) {
			part.Vars, part.Env = a.vars[i], withVars(t.Env, a.vars[i])
		}
		if chunks != nil {
			part.Input, part.Stream, part.Blob = "", nil, chunks[i]
			if part.Slice = ranges[i]; part.Slice == nil {
				q.partCipher(&part, chunks[i]) // the key of this chunk only
			}
		}
		if perFile != nil {
			part.Attach = perFile[i : i+1 : i+1]
		}
		if part.Stream != nil {
			db.Jobs[len(q.Jobs)].InputBytes += part.Stream.Bytes
		}
		if !part.valid() {
			return Job{}, part.explain()
		}
		db.Jobs = append(db.Jobs, Job{ID: rand.Text(), Parent: root.ID, Index: i + 1, Task: part, State: "pending", Created: root.Created})
	}
	root.MeshSite = q.chooseMesh(root, part)
	db.Jobs[len(q.Jobs)].MeshSite = root.MeshSite
	keep := len(a.Binary) > 0 && (part.Kind == "wasm" || part.Kind == "program")
	return root, q.saveNew(&db, &a, keep)
}

func (q *queue) groupView(root Job, parts []*Job, full bool) GroupView {
	view := GroupView{Job: root}
	view.MeshToken = ""
	if s := root.MeshSite; s != nil && s.Name != "" {
		view.MeshVia, view.MeshGone = s.Name, root.State == "pending" && !q.meshOnline(root)
	}
	view.Share = q.workShare(parts)
	files := map[int][]OutputFile{}
	for _, o := range root.Outputs {
		if full {
			files[o.Part] = append(files[o.Part], o)
		}
	}
	names := map[string]bool{}
	last := ""
	for _, x := range parts {
		worker, state := x.Worker, x.State
		if state == "pending" {
			if l, ok := q.leases[x.ID]; ok {
				worker, state = q.nodes[l.Owner].Name, "running"
				view.Running++
			}
		}
		if state == "done" {
			view.Completed++
		}
		if state == "failed" {
			view.Failed++
		}
		if worker != "" && worker != last {
			names[worker], last = true, worker
		}
		if full {
			p := *x
			p.Worker, p.State = worker, state
			msg := p.Error
			if msg == "" {
				msg = p.LastError
			}
			if len(msg) > 300 {
				msg = strings.ToValidUTF8(msg[:300], "")
			}
			item := PartView{Index: p.Index, State: p.State, Worker: p.Worker, DurationMS: p.DurationMS, Attempts: p.Attempts, Error: msg, Vars: p.Vars, Metrics: p.Metrics, Fail: p.Fail, Use: p.Use, Tries: p.Tries, Step: p.Step}
			if len(item.Tries) > 5 && len(parts) > 100 {
				item.Tries = item.Tries[len(item.Tries)-5:]
			}
			if l, ok := q.leases[p.ID]; ok {
				item.Started, item.Why = l.Started.Unix(), l.Why
				if x, ok := q.live[p.ID]; ok {
					item.Progress, item.Step, item.Metrics = x.Progress, x.Step, x.Metrics
					if use := x.Use; use != (runUse{}) {
						item.Use = &use
					}
				}
			}
			if p.PartID != "" {
				item.ID, item.Weight, item.Files = p.PartID, p.Weight, files[p.Index]
				if item.Input = p.Input; len(item.Input) > 4<<10 {
					item.Input = ""
				}
			}
			if p.Checkpoint != nil {
				item.Checkpoint = p.Checkpoint.Name
			}
			view.Items = append(view.Items, item)
		}
	}
	for n := range names {
		view.Workers = append(view.Workers, n)
	}
	sort.Strings(view.Workers)
	view.Worker = strings.Join(view.Workers, ", ")
	if root.State == "pending" && view.Running > 0 {
		view.State = "running"
	}
	if m := q.merging[root.ID]; m != nil && root.State == "pending" {
		view.Step = "Объединение результатов частей"
	}
	return view
}

func byGroup(jobs []Job) map[string][]Job { return partsFor(jobs, nil) }

// partsFor collects the parts of some groups, of all with nil.
func partsFor(jobs []Job, want map[string]bool) map[string][]Job {
	out := map[string][]Job{}
	for i := range jobs {
		j := &jobs[i]
		if j.Parent != "" && j.Spec == "" && (want == nil || want[j.Parent]) { // copies of slow parts are not parts
			out[j.Parent] = append(out[j.Parent], *j)
		}
	}
	return out
}

// Commit the parent in the very same snapshot as the last accepted part.
// The input order in the queue is immutable even when devices finish out of order.
func (q *queue) finishGroups(db *database, now time.Time) {
	// Most results finish no group: counting tells which ones to look at.
	settled, due := map[string]int{}, map[string]bool{}
	if db.edit != nil {
		q.finishTouched(db, now)
		return
	}
	for i := range db.Jobs {
		if j := &db.Jobs[i]; j.Parent != "" && j.Spec == "" && (j.State == "done" || j.State == "failed") {
			settled[j.Parent]++
			due[j.Parent] = due[j.Parent] || j.State == "failed"
		}
	}
	for i := range db.Jobs {
		if j := &db.Jobs[i]; j.Plan != nil {
			due[j.ID] = j.State == "pending" && (settled[j.ID] >= j.Plan.Parts || due[j.ID] && !j.Plan.KeepGoing)
		}
	}
	groups := partsFor(db.Jobs, due)
	for i := range db.Jobs {
		if db.Jobs[i].Plan == nil || !due[db.Jobs[i].ID] {
			continue
		}
		q.finishGroup(db, i, groups[db.Jobs[i].ID], now)
	}
}

// finishTouched looks only at the groups whose parts have just changed.
func (q *queue) finishTouched(db *database, now time.Time) {
	x := q.index()
	type tally struct{ done, failed int }
	roots := map[string]*tally{}
	for i, was := range db.edit.was {
		j := &db.Jobs[i]
		if j.Parent == "" || j.Spec != "" || was.State == j.State {
			continue
		}
		t := roots[j.Parent]
		if t == nil {
			t = &tally{}
			if g := x.parts[j.Parent]; g != nil {
				t.done, t.failed = g.done, g.failed
			}
			roots[j.Parent] = t
		}
		for state, n := range map[string]int{was.State: -1, j.State: 1} {
			switch state {
			case "done":
				t.done += n
			case "failed":
				t.failed += n
			}
		}
	}
	for id, t := range roots {
		i := q.position(id)
		if i < 0 || db.Jobs[i].Plan == nil || db.Jobs[i].State != "pending" ||
			t.done+t.failed < db.Jobs[i].Plan.Parts && (t.failed == 0 || db.Jobs[i].Plan.KeepGoing) {
			continue
		}
		parts := make([]Job, 0, len(x.parts[id].at))
		for _, k := range x.parts[id].at {
			parts = append(parts, db.Jobs[k])
		}
		db.touch(i)
		q.finishGroup(db, i, parts, now)
	}
}

// finishGroup ends a group whose parts are all done, or one of which failed.
func (q *queue) finishGroup(db *database, i int, parts []Job, now time.Time) {
	root := db.Jobs[i]
	{
		count, failed := 0, 0
		first := ""
		for _, p := range parts {
			if p.State == "failed" && root.Plan.KeepGoing {
				if failed++; first == "" {
					first = fmt.Sprintf("часть %d (%s): %s", p.Index, p.Worker, p.Error)
				}
				continue
			}
			if p.State == "failed" {
				root.Error = fmt.Sprintf("Часть %d (%s): %s", p.Index, p.Worker, p.Error)
				break
			}
			if p.State == "done" {
				count++
			}
		}
		if root.Error == "" {
			if count+failed != root.Plan.Parts {
				return
			}
			if failed > 0 {
				root.FailedParts = failed
				root.LastError = clip(first, 1000)
			}
			if count == 0 {
				root.Error = "Все запуски завершились с ошибкой; " + first
			}
		}
		if root.Error == "" {
			result, ready, e := q.mergeGroup(root, parts)
			if !ready {
				return // finishMerge comes back here
			}
			root.Result = result
			if e != nil {
				root.Error = e.Error()
			}
		}
		root.Finished = now.Unix()
		root.DurationMS = max(0, now.UnixMilli()-root.Created*1000)
		root.State = "done"
		if root.Error != "" {
			root.State = "failed"
			q.cancelParts(db, root.ID, now)
		}
		q.tellFailed(root)
		q.storeOutput(&root)
		db.Jobs[i] = root
	}
}

func (q *queue) cancelParts(db *database, id string, now time.Time) {
	for i := range db.Jobs {
		if p := &db.Jobs[i]; p.Parent == id && p.State == "pending" {
			p = db.touch(i)
			p.State, p.Finished = "cancelled", now.Unix()
		}
	}
}

// cloneGroup appends a fresh copy of a group with all its parts. Called with
// q locked.
func (q *queue) cloneGroup(db *database, root Job, parts []Job, now time.Time, lostMesh bool) Job {
	c := Job{Task: root.Task, InputBytes: root.InputBytes, Plan: root.Plan, State: "pending", Created: now.Unix(), ID: rand.Text(), Doc: root.Doc}
	if c.Plan.Mesh && len(parts) > 0 {
		c.MeshToken = rand.Text() + rand.Text()
		c.MeshSite = q.chooseMesh(c, parts[0].Task)
	}
	if lostMesh {
		c.Retries--
	}
	db.Jobs = append(db.Jobs, c)
	for _, p := range parts {
		p.MeshToken, p.Retries = c.MeshToken, c.Retries
		db.Jobs = append(db.Jobs, Job{Task: p.Task, Parent: c.ID, Index: p.Index, State: "pending", Created: now.Unix(), ID: rand.Text()})
	}
	return c
}

// groupDetail describes a group and its parts. Called with q locked.
func (q *queue) groupDetail(root Job, a request) GroupView {
	parts := q.partsOf(root.ID)
	root.Output = q.output(root)
	root.Doc = ""
	var view GroupView
	if a.Brief && len(parts) > manyParts {
		view = q.briefView(root, parts, a.From, a.To)
	} else {
		view = q.groupView(root, parts, true)
	}
	if root.Chain != "" {
		for i := range q.Jobs {
			if j := &q.Jobs[i]; j.Chain == root.Chain && j.Parent == "" {
				view.ChainMovedMiB += j.MovedMiB
			}
		}
	}
	if root.Dataset == "" && root.Kind != "pi" {
		size := 0
		for _, p := range parts {
			if size += len(p.Input); p.Stream != nil || size > 256<<10 {
				return view
			}
		}
		for _, p := range parts {
			view.Inputs = append(view.Inputs, p.Input)
		}
	}
	return view
}

func (q *queue) changeGroup(root Job, a request, now time.Time) (any, error) {
	if a.Action == "detail" {
		return q.groupDetail(root, a), nil
	}
	parts := byGroup(q.Jobs)[root.ID]
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	switch a.Action {
	case "hold", "release":
		if root.State != "pending" {
			return nil, bad("Задача уже завершена")
		}
		if root.Plan.Mesh {
			return nil, bad("Запуски этой задачи работают одновременно и обмениваются данными: приостановить выдачу нельзя")
		}
		for i := range db.Jobs {
			if db.Jobs[i].ID == root.ID {
				db.Jobs[i].Held = a.Action == "hold"
			}
		}
		return true, q.save(db)
	case "priority":
		if root.State != "pending" {
			return nil, bad("Приоритет меняется только у задач в очереди")
		}
		if a.Priority < -maxPriority || a.Priority > maxPriority {
			return nil, bad("Приоритет от -10 до 10")
		}
		for i, j := range db.Jobs {
			if j.ID == root.ID || j.Parent == root.ID {
				db.Jobs[i].Priority = a.Priority
			}
		}
	case "redo":
		// In their places, unlike repeat-failed; a stage of a chain goes on
		// through chain-redo.
		if root.Chain != "" && q.chain(root.Chain) != nil {
			return nil, bad("Задача является этапом цепочки: повторите его части на странице запуска цепочки")
		}
		n, after, err := q.redoParts(&db, root.ID, a.Redo, "Повтор по запросу", now)
		if err != nil {
			return nil, err
		}
		if err := q.save(db); err != nil {
			return nil, err
		}
		after()
		return map[string]int{"Parts": n}, nil
	case "repeat":
		if err := q.roomFor(len(parts) + 1); err != nil {
			return nil, err
		}
		copyRoot := q.cloneGroup(&db, root, parts, now, a.lostMesh)
		return copyRoot, q.save(db)
	case "repeat-failed":
		// Only the runs that did not succeed, as a new task.
		var again []Job
		for _, p := range parts {
			if p.State == "failed" || p.State == "cancelled" {
				again = append(again, p)
			}
		}
		if root.State == "pending" || len(again) == 0 {
			return nil, bad("Неудачных запусков нет")
		}
		if err := q.roomFor(len(again) + 1); err != nil {
			return nil, err
		}
		plan := *root.Plan
		plan.Parts = len(again)
		if plan.Mesh || plan.Merge == "pi" {
			return nil, bad("Запуски этой задачи зависят друг от друга: повторите её целиком")
		}
		next := Job{Task: root.Task, Plan: &plan, State: "pending", Created: now.Unix(), ID: rand.Text()}
		next.Name = clip(root.Name, 120) + " (повтор неудачных)"
		db.Jobs = append(db.Jobs, next)
		for i, p := range again {
			db.Jobs = append(db.Jobs, Job{Task: p.Task, Parent: next.ID, Index: i + 1, State: "pending", Created: now.Unix(), ID: rand.Text()})
		}
		return next, q.save(db)
	case "cancel":
		if root.State != "pending" {
			return nil, bad("Задача уже завершена")
		}
		for i, j := range db.Jobs {
			if j.ID == root.ID {
				db.Jobs[i].State = "cancelled"
				db.Jobs[i].Finished = now.Unix()
			}
		}
		q.cancelParts(&db, root.ID, now)
	case "delete":
		if err := q.removable(root.ID); err != nil {
			return nil, err
		}
		if root.State == "pending" {
			return nil, bad("Сначала отмените задачу")
		}
		db.Jobs = slices.DeleteFunc(db.Jobs, func(j Job) bool { return j.Parent == root.ID || j.ID == root.ID })
	default:
		return nil, bad("Неизвестное действие")
	}
	if e := q.save(db); e != nil {
		return nil, e
	}
	for _, p := range parts {
		delete(q.leases, p.ID)
	}
	if a.Action == "delete" {
		q.removeOutput(root)
		for _, p := range parts {
			q.removeOutput(p)
			q.removeRunLogs(p.ID)
			q.removeInput(p.Stream)
		}
		q.dropCheckpoints(parts)
		if len(parts) > 0 {
			q.removeUnusedModule(parts[0].Module)
		}
	}
	return true, nil
}

// folderFiles lists a folder of one owner. Several people may have a folder
// of the same name, and what the administrator sees of all of them must not
// become one input: a connected bucket comes first, then the viewer's own
// folder, then the only one that somebody else has. Called with q locked.
func (q *queue) folderFiles(p string, viewer *string) ([]StoredFile, error) {
	me := ""
	if viewer != nil {
		me = *viewer
	}
	by := map[string][]StoredFile{}
	for i := range q.Files {
		if f := &q.Files[i]; f.live() && under(f.Name, p) && q.visible(*f, viewer) {
			by[f.Owner] = append(by[f.Owner], *f)
		}
	}
	if _, ok := q.bucketAt("", p); ok && (viewer == nil || q.granted("", p, me, false)) {
		return by[""], nil
	}
	if len(by[me]) > 0 || slices.ContainsFunc(q.Folders, func(f Folder) bool { return f.Owner == me && f.Path == p }) {
		return by[me], nil
	}
	if len(by) > 1 {
		return nil, bad("Папка «" + p + "» есть у нескольких владельцев. Выберите нужные файлы по отдельности")
	}
	for _, list := range by {
		return list, nil
	}
	return nil, nil
}

// datasetFiles resolves the input of a task over storage: a file, or a
// folder written as "folder:PATH" with every file under it in path order.
// Called with q locked.
func (q *queue) datasetFiles(id, owner string) ([]StoredFile, error) {
	if list, ok := strings.CutPrefix(id, "files:"); ok {
		var out []StoredFile
		for _, one := range strings.Split(list, ",") {
			files, err := q.datasetFiles(strings.TrimPrefix(one, "files:"), owner)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if !slices.ContainsFunc(out, func(x StoredFile) bool { return x.ID == f.ID }) {
					out = append(out, f)
				}
			}
		}
		return out, nil
	}
	viewer := &owner
	if owner == "" {
		viewer = nil
	}
	if p, ok := strings.CutPrefix(id, "folder:"); ok {
		p, ok = cleanStorePath(p)
		if !ok {
			return nil, bad("Некорректная папка")
		}
		out, err := q.folderFiles(p, viewer)
		if err != nil {
			return nil, err
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, nil
	}
	f := q.storedFile(id)
	if f == nil || !f.live() || !q.visible(*f, viewer) {
		return nil, bad("Файл хранилища не найден")
	}
	return []StoredFile{*f}, nil
}
