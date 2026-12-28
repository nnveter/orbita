package main

// Work split by a program. A splitter writes a manifest: any number of parts
// with their own input, files and resources. A task with input.manifest runs
// every part as an ordinary part of a group, so placement, retries, copies of
// slow runs and priorities are those of any other task. A reducer reads the
// results in the order of the manifest and may send single parts back.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	manifestVersion = 1
	manifestFile    = "manifest.json" // looked for among the files of a splitter
	maxManifest     = 16 << 20
	maxPartFiles    = 50
)

var partName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// manifest is what a splitter writes.
type manifest struct {
	Version int            `json:"version"`
	Parts   []manifestPart `json:"parts"`
	// Variants are ways to run the parts, the best first: Main takes the first
	// one that some connected device can run, by the rules of placement. With
	// variants the task fails at once when there is none.
	Variants []manifestVariant `json:"variants,omitempty"`
}

// manifestVariant completes every part; what a part says itself stays.
type manifestVariant struct {
	Name      string                     `json:"name,omitempty"`
	Input     map[string]json.RawMessage `json:"input,omitempty"`
	Tools     []string                   `json:"tools,omitempty"`
	Resources *ResourceSpec              `json:"resources,omitempty"`
}

type manifestPart struct {
	// ID names the part in results, logs and repeats; it never changes.
	ID string `json:"id"`
	// Input is any JSON; a program reads it from stdin, text as it is.
	Input json.RawMessage `json:"input,omitempty"`
	// Format "json" passes text in quotes too, so that a program can tell the
	// text "1" from the number.
	Format string `json:"format,omitempty"`
	// Weight is the share of the work for the progress, 1 without it.
	Weight *float64 `json:"weight,omitempty"`
	// Files are placed next to the run, Streams are read in ranges. Both name
	// files the splitter made or was given, else files of the storage.
	Files   []string `json:"files,omitempty"`
	Streams []string `json:"streams,omitempty"`
	// Bytes is roughly the range of the first stream this part reads: a device
	// that keeps it goes first, and little is read past the end.
	Bytes []int64 `json:"bytes,omitempty"`
	// Tools are requirements on top of those of the task.
	Tools []string `json:"tools,omitempty"`
	// Resources replace those of the task, field by field.
	Resources *ResourceSpec `json:"resources,omitempty"`
}

func parseManifest(b []byte) (*manifest, error) {
	d := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(b, []byte("\ufeff"))))
	d.DisallowUnknownFields()
	var m manifest
	if err := d.Decode(&m); err != nil {
		return nil, bad("Манифест частей не прочитан: " + clipName(err.Error(), 200) + `. Ожидается {"version": 1, "parts": [{"id": "000001", "input": …}]}`)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, bad("После манифеста частей есть лишние данные")
	}
	return &m, m.check()
}

func (m *manifest) check() error {
	if m.Version != manifestVersion {
		return bad(fmt.Sprintf("Версия манифеста частей %d не поддерживается, нужна %d", m.Version, manifestVersion))
	}
	if len(m.Parts) == 0 {
		return bad("Манифест не содержит частей")
	}
	if len(m.Variants) > 20 {
		return bad("В манифесте больше 20 вариантов")
	}
	seen := map[string]bool{}
	for i, p := range m.Parts {
		fail := func(text string) error {
			return bad(fmt.Sprintf("Манифест, часть %d (%s): %s", i+1, clipName(p.ID, 64), text))
		}
		if !partName.MatchString(p.ID) {
			return fail("id — до 64 латинских букв, цифр, точек, дефисов и подчёркиваний")
		}
		// Files of a part lie in a folder of the storage: "A" and "a" are one
		// name on many devices.
		if k := strings.ToLower(p.ID); seen[k] {
			return fail("указанный id уже используется")
		} else {
			seen[k] = true
		}
		if len(p.Input) > inlineInput {
			return fail("вход больше 64 КиБ, передайте данные файлом")
		}
		if w := p.Weight; w != nil && (*w < 0 || math.IsNaN(*w) || math.IsInf(*w, 0)) {
			return fail("weight — неотрицательное число")
		}
		if p.Format != "" && p.Format != "json" && p.Format != "text" {
			return fail("format — json или text")
		}
		if len(p.Files)+len(p.Streams) > maxPartFiles {
			return fail(fmt.Sprintf("файлов — до %d", maxPartFiles))
		}
		if n := len(p.Bytes); n != 0 && (n != 2 || p.Bytes[0] < 0 || p.Bytes[1] < p.Bytes[0] || len(p.Streams) == 0) {
			return fail("bytes — начало и конец диапазона первого файла streams")
		}
		if len(p.Tools) > 20 {
			return fail("требований tools — до 20")
		}
		if r := p.Resources; r != nil && (r.CPU < 0 || r.Memory < 0 || r.Disk < 0 || r.Timeout < 0) {
			return fail("ресурсы не могут быть отрицательными")
		}
	}
	return nil
}

// fetchedManifest is a manifest with the files its names may refer to.
type fetchedManifest struct {
	*manifest
	files map[string]string
}

// fetchManifest reads the manifest a task names: the result of a splitter or
// a file of the storage. Called without the lock: the file may lie on another
// device.
func (q *queue) fetchManifest(ref, owner string) (*fetchedManifest, error) {
	out := &fetchedManifest{files: map[string]string{}}
	var file StoredFile
	text, found := "", false
	q.Lock()
	if j, ok := q.find(ref); ok && j.Parent == "" && (owner == "" || j.Owner == owner) {
		for _, a := range j.Attach { // the very version the splitter has seen
			out.files[a.Name] = a.File
		}
		for _, o := range j.Outputs {
			out.files[o.Name] = o.File
			if f := q.storedFile(o.File); o.Name == manifestFile && f != nil {
				file, found = *f, true
			}
		}
		if !found {
			t := q.said(j)
			if text, found = t.text, true; t.file != nil {
				file = *t.file
			}
		}
	} else if list, err := q.datasetFiles(q.fileRef(ref, owner), owner); err == nil && len(list) == 1 {
		file, found = list[0], true
	}
	q.Unlock()
	if !found {
		return nil, badAt("input.manifest", "Манифест частей не найден: укажите задачу, которая его создала, или файл хранилища")
	}
	b := []byte(text)
	if file.ID != "" {
		if file.Size > maxManifest {
			return nil, badAt("input.manifest", fmt.Sprintf("Манифест частей больше %d МиБ", maxManifest>>20))
		}
		rd := q.openFile(file)
		defer rd.Close()
		var err error
		if b, err = io.ReadAll(io.LimitReader(rd, maxManifest+1)); err != nil {
			return nil, limitError("Манифест частей пока недоступен: " + err.Error())
		}
	} else if isCut(text) {
		return nil, badAt("input.manifest", "Манифест не поместился в вывод (64 КиБ): запишите его в CLUSTER_OUTPUT/"+manifestFile)
	}
	m, err := parseManifest(b)
	out.manifest = m
	return out, err
}

// partPlan is a part ready to be submitted.
type partPlan struct {
	manifestPart
	input  string
	attach []Attachment
	near   []string
}

// plan resolves the files of the parts. Called with q locked.
func (m *fetchedManifest) plan(q *queue, owner string) ([]partPlan, error) {
	refs := map[string]string{} // a source is the same for many parts
	resolve := func(name string) string {
		if id := m.files[name]; id != "" {
			return id
		}
		if refs[name] == "" {
			refs[name] = q.fileRef(name, owner)
		}
		return refs[name]
	}
	out := make([]partPlan, len(m.Parts))
	for i, p := range m.Parts {
		x := partPlan{manifestPart: p}
		var text string
		if len(p.Input) > 0 && p.Format != "json" && json.Unmarshal(p.Input, &text) == nil && p.Input[0] == '"' {
			x.input = text
		} else if len(p.Input) > 0 {
			var b bytes.Buffer
			json.Compact(&b, p.Input)
			x.input = b.String()
		}
		for k, names := range [][]string{p.Files, p.Streams} {
			ids := []string{}
			for _, n := range names {
				ids = append(ids, resolve(n))
			}
			list, err := q.attachmentsAt(ids, owner, true)
			if err != nil {
				return nil, bad("Манифест, часть " + p.ID + ": " + err.Error())
			}
			for _, a := range list {
				if a.Stream = k == 1; a.Stream && len(p.Bytes) == 2 && len(ids) > 0 && a.File == ids[0] {
					a.Until = p.Bytes[1]
				}
				x.attach = append(x.attach, a)
			}
		}
		x.attach = q.apart(x.attach)
		if len(p.Bytes) == 2 {
			if f := q.storedFile(resolve(p.Streams[0])); f != nil {
				x.near = chunksOf(*f, p.Bytes[0], p.Bytes[1])
			}
		}
		out[i] = x
	}
	return out, nil
}

// chunksOf are the chunks that hold a range of a file, a few at most: they
// only hint at the best device.
func chunksOf(f StoredFile, from, to int64) []string {
	var out []string
	at := int64(0)
	for i, size := range f.Sizes {
		if at < to && at+size > from && len(out) < 4 {
			out = append(out, f.Chunks[i])
		}
		at += size
	}
	return out
}

// task is the part as a task: that of the group with its own values.
func (p partPlan) task(t Task) Task {
	t.PartID, t.Weight, t.Near = p.ID, 1, p.near
	if p.Weight != nil {
		t.Weight = *p.Weight
	}
	t.Attach = p.attach
	t.Tools = append(slices.Clone(t.Tools), p.Tools...)
	if len(p.Tools) > 0 && len(t.Variants) > 0 {
		t.Variants = slices.Clone(t.Variants)
		for i := range t.Variants {
			t.Variants[i].Tools = append(slices.Clone(t.Variants[i].Tools), p.Tools...)
		}
	}
	if t.Kind == "program" || t.Kind == "image" {
		t.Env = withEnv(t.Env, "CLUSTER_PART_ID", p.ID)
	}
	r := p.Resources
	if r == nil {
		return t
	}
	set := func(to *int, v int) {
		if v > 0 {
			*to = v
		}
	}
	set(&t.CPU, r.CPU)
	set(&t.MiB, r.Memory)
	set(&t.DiskMiB, r.Disk)
	set(&t.Timeout, r.Timeout)
	if r.Device != "" {
		t.Target = r.Device
	}
	if r.OS != "" {
		t.OS = r.OS
	}
	if len(r.Labels) > 0 {
		t.Labels = r.Labels
	}
	if g := r.GPU; g != nil {
		t.setGPU(g)
	}
	return t
}

func (t *Task) setGPU(g *GPUSpec) {
	t.GPU, t.GPUMiB, t.GPUModel, t.GPUIndex, t.GPUVendors, t.GPUCount = true, g.Memory, g.Model, g.Index, g.Vendors, 0
	if g.Count > 1 {
		t.GPUCount = g.Count
	}
}

// checkParts applies the rights and rules of a task to every part, for a
// manifest is written by a program. Called with q locked.
func (q *queue) checkParts(r *request, who *Tenant) error {
	if err := q.chooseVariant(r, r.variants, who); err != nil {
		return err
	}
	r.countParts()
	names := map[string]bool{}
	for _, a := range append(slices.Clone(r.AttachIDs), r.StreamIDs...) {
		if f := q.storedFile(a); f != nil {
			names[baseName(f.Name)] = true
		}
	}
	for i, p := range r.parts {
		t := p.task(r.partBase())
		fail := func(err error) error { return bad("Манифест, часть " + p.ID + ": " + err.Error()) }
		if who != nil {
			if t.GPU && !who.GPU {
				return bad("Использование видеокарты не разрешено для учётной записи. Доступ предоставляет администратор")
			}
			if t.Target != "" && !q.Shared[t.Target] {
				return fail(bad("устройство " + t.Target + " недоступно для задач пользователей"))
			}
		}
		if !validLabels(t.Labels) {
			return fail(bad("некорректные метки"))
		}
		if err := q.checkExtra(&t, who); err != nil {
			return fail(err)
		}
		if g := p.Resources; g != nil && g.GPU != nil {
			c, gpu := *g, *g.GPU
			gpu.Vendors, c.GPU = t.GPUVendors, &gpu // names in their usual form
			r.parts[i].Resources = &c
		}
		for _, a := range p.attach {
			if names[a.Name] {
				return fail(bad("файл " + a.Name + " уже приложен ко всей задаче"))
			}
		}
	}
	return nil
}

// partBase is the task of a part that names nothing itself: the task of the
// group is counted by its largest part. Called with q locked.
func (r *request) partBase() Task {
	t := r.Task
	t.Resources = Resources{max(1, r.eachPart.CPU), r.eachPart.MiB}
	t.DiskMiB, t.Timeout, t.Params = r.eachPart.disk, r.eachPart.timeout, nil
	return t
}

// countParts takes the largest part for the size of the group.
func (r *request) countParts() {
	each := partEach{Resources{max(1, r.eachPart.CPU), r.eachPart.MiB}, r.eachPart.disk, r.eachPart.timeout}
	for _, p := range r.parts {
		if x := p.Resources; x != nil {
			each.CPU, each.MiB = max(each.CPU, x.CPU), max(each.MiB, x.Memory)
			each.disk, each.timeout = max(each.disk, x.Disk), max(each.timeout, x.Timeout)
		}
	}
	conc := r.partsAtOnce
	if conc == 0 || conc > len(r.parts) {
		conc = len(r.parts)
	}
	r.PartCPU, r.PartMiB, r.DiskMiB, r.Timeout = each.CPU, each.MiB, each.disk, each.timeout
	r.Resources = Resources{min(4096, conc*each.CPU), min(1<<30, conc*each.MiB)}
}

// partEach are the resources the task gives a part.
type partEach struct {
	Resources
	disk, timeout int
}

// chooseVariant completes the parts by the first variant a device can run.
// Called with q locked.
func (q *queue) chooseVariant(r *request, list []manifestVariant, who *Tenant) error {
	if len(list) == 0 {
		return nil
	}
	plain, why := r.parts, []string{}
	base := r.partBase()
	if who != nil {
		base.Owner, base.Shared = who.ID, true
	}
	for _, v := range list {
		parts := make([]partPlan, len(plain))
		reason, seen := "", map[string]bool{}
		for i, p := range plain {
			x, err := v.complete(p)
			if err != nil {
				return err
			}
			parts[i] = x
			t := x.task(base)
			if key := needsKey(t); reason == "" && !seen[key] {
				seen[key] = true
				if err := q.checkExtra(&t, who); err != nil {
					return bad("Манифест, часть " + p.ID + ": " + err.Error())
				}
				reason = q.nobodyRuns(Job{Task: t})
			}
		}
		if reason == "" {
			r.parts = parts
			return nil
		}
		name := v.Name
		if name == "" {
			name = strings.Join(v.Tools, ", ")
		}
		why = append(why, name+": "+reason)
	}
	for _, p := range q.nodes {
		if (p.Tools == nil || p.Tools[mediaPending] != nil) && (who == nil || q.Shared[p.Name]) && !q.Paused[p.Name] {
			// It was connected a moment ago: the stage waits for its answer.
			return limitError("Устройство " + p.Name + " выполняет проверку программ и энкодеров")
		}
	}
	return bad("Ни одно подключённое устройство не может выполнить части. " + strings.Join(why, "; ") + ". Подключите подходящее устройство или измените параметры и повторите этап")
}

func (v manifestVariant) complete(p partPlan) (partPlan, error) {
	p.Tools = append(slices.Clone(p.Tools), v.Tools...)
	if v.Resources != nil {
		own := ResourceSpec{}
		if p.Resources != nil {
			own = *p.Resources
		}
		own = own.over(*v.Resources)
		p.Resources = &own
	}
	if len(v.Input) > 0 {
		in := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(p.input), &in); err != nil || in == nil {
			return p, bad("Манифест, часть " + p.ID + ": input варианта дополняет только объект JSON")
		}
		for k, x := range v.Input {
			if _, own := in[k]; !own {
				in[k] = x
			}
		}
		b, err := json.Marshal(in)
		if err != nil {
			return p, err
		}
		p.input = string(b)
	}
	return p, nil
}

// over fills what r leaves out from another set.
func (r ResourceSpec) over(d ResourceSpec) ResourceSpec {
	for _, x := range [][2]*int{{&r.CPU, &d.CPU}, {&r.Memory, &d.Memory}, {&r.Disk, &d.Disk}, {&r.Timeout, &d.Timeout}} {
		if *x[0] == 0 {
			*x[0] = *x[1]
		}
	}
	if r.GPU == nil {
		r.GPU = d.GPU
	}
	if r.Device == "" {
		r.Device = d.Device
	}
	if r.OS == "" {
		r.OS = d.OS
	}
	if len(r.Labels) == 0 {
		r.Labels = d.Labels
	}
	return r
}

// needsKey is the same for tasks any device treats alike.
func needsKey(t Task) string {
	b, _ := json.Marshal([]any{t.Kind, t.Resources, t.DiskMiB, t.Target, t.OS, t.Labels, t.Tools, t.GPU, t.GPUMiB, t.GPUCount, t.GPUModel, t.GPUIndex, t.GPUVendors, t.Profile, t.Shared, len(t.Secrets) > 0, len(t.Mounts)})
	return string(b)
}

// nobodyRuns says why no connected device can run a task, "" when one can,
// if only later. Called with q locked.
func (q *queue) nobodyRuns(j Job) string {
	if len(q.nodes) == 0 {
		return "устройства не подключены"
	}
	var out []string
	for _, p := range q.nodes {
		no := q.refusal(j, p.Node)
		if room := q.emptyRoom(p.Node); no.Code == "" {
			if no = room.occupied(j); no.Code == "" {
				return ""
			}
		}
		if text := p.Name + " — " + no.Text; !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	slices.Sort(out)
	if len(out) > 5 {
		out = append(out[:5], fmt.Sprintf("и ещё устройств: %d", len(q.nodes)-5))
	}
	return strings.Join(out, ", ")
}

func baseName(p string) string { return p[strings.LastIndex(p, "/")+1:] }

/* Results */

// partResult is a line of the results a reducer reads (distribute.merge:
// parts), in the order of the manifest.
type partResult struct {
	ID         string           `json:"id"`
	Index      int              `json:"index"`
	State      string           `json:"state"`
	Output     any              `json:"output,omitempty"` // JSON as it is, else text
	Error      string           `json:"error,omitempty"`
	Files      []partResultFile `json:"files,omitempty"`
	Worker     string           `json:"worker,omitempty"`
	Attempts   int              `json:"attempts"`
	DurationMS int64            `json:"duration_ms"`
}

type partResultFile struct {
	Name string `json:"name"`
	File string `json:"file"` // ID in the storage
	Size int64  `json:"size"`
}

func (j Job) partID() string {
	if j.PartID != "" {
		return j.PartID
	}
	return strconv.Itoa(j.Index)
}

// workShare is the part of the work that is done, by the weights of the
// parts; nil when the parts have none.
func (q *queue) workShare(parts []*Job) *float64 {
	total, done := 0.0, 0.0
	for i := range parts {
		p := parts[i]
		total += p.Weight
		if p.State == "done" {
			done += p.Weight
		} else if x, ok := q.live[p.ID]; ok && p.State == "pending" && x.Progress != nil {
			done += p.Weight * *x.Progress
		}
	}
	if total <= 0 {
		return nil
	}
	share := min(1, done/total)
	return &share
}

/* Files of attempts */

// runMark tells the attempts at a part apart: files of an attempt that did
// not count must not get into the result.
func runMark(j Job) string { return j.ID + "#" + strconv.Itoa(len(j.Tries)) }

// keepOutputs leaves only the files of the attempt that counted. Called with
// q locked.
func (q *queue) keepOutputs(db *database, part Job, mark string) {
	r := part.root()
	i := q.at(db, r)
	if i < 0 || len(db.Jobs[i].Outputs) == 0 {
		return
	}
	gone, copied := map[string]bool{}, false
	var keep []OutputFile
	for _, o := range db.Jobs[i].Outputs {
		if o.Part == part.Index && o.Run != "" && o.Run != mark {
			gone[o.File] = true
			continue
		}
		copied = copied || o.Part == part.Index && o.Run == mark && !strings.HasPrefix(mark, part.ID+"#")
		keep = append(keep, o)
	}
	if len(gone) > 0 {
		db.touch(i).Outputs = keep
		q.dropResults(db, gone)
	}
	if !copied {
		return
	}
	// The copy of a slow part won: its files take the usual names.
	if len(gone) == 0 {
		db.Files = slices.Clone(db.Files)
	}
	for _, o := range keep {
		if o.Part != part.Index || o.Run != mark {
			continue
		}
		name := outputPath(db.Jobs[i], part, o.Name)
		if k := slices.IndexFunc(db.Files, func(f StoredFile) bool { return f.ID == o.File }); k >= 0 && db.Files[k].Remote == nil && db.Files[k].Name != name &&
			!slices.ContainsFunc(db.Files, func(f StoredFile) bool { return f.live() && f.Owner == part.Owner && f.Name == name }) {
			moveFile(db.Files, k, name)
		}
	}
}

// outputPath is where a file of a run lies in the storage.
func outputPath(root, j Job, name string) string {
	folder := root.Name
	if folder == "" {
		folder = root.ID
	}
	if root.OutputDir != "" {
		folder = root.OutputDir
	}
	stored := folder + "/" + name
	if j.Parent != "" && !j.PerFile {
		stored = fmt.Sprintf("%s/part-%04d/%s", folder, j.Index, name)
	}
	return fixStorePath(stored) // a task may be named "a//b"
}

/* Repeating single parts */

// redoParts puts parts of a group back into the queue in their places; the
// others keep their results. want holds IDs or numbers of parts, none means
// all that did not succeed. Parts whose files are gone run again as well,
// for the result needs them. Called with q locked; the caller saves db and
// then calls the returned function.
func (q *queue) redoParts(db *database, id string, want []string, reason string, now time.Time) (int, func(), error) {
	db.Jobs = slices.Clone(db.Jobs)
	at := slices.IndexFunc(db.Jobs, func(j Job) bool { return j.ID == id })
	if at < 0 || db.Jobs[at].Plan == nil {
		return 0, nil, bad("Повторить отдельные части можно только у задачи из частей")
	}
	root := db.Jobs[at]
	if root.Plan.Mesh || root.Plan.Merge == "pi" {
		return 0, nil, bad("Запуски этой задачи зависят друг от друга: повторите её целиком")
	}
	// An ID goes before a number: a part may be called "1" and stand second.
	ids := map[string]bool{}
	for i := range db.Jobs {
		if p := &db.Jobs[i]; p.Parent == id && p.Spec == "" && p.PartID != "" {
			ids[p.PartID] = true
		}
	}
	isNamed := func(p Job) bool {
		n := strconv.Itoa(p.Index)
		return slices.Contains(want, p.partID()) || !ids[n] && slices.Contains(want, n)
	}
	// Files that were tidied away come back from the trash; only what is gone
	// for good has to be made again.
	lost, trashed := map[int]bool{}, map[string]bool{}
	for _, o := range root.Outputs {
		if f := q.storedFile(o.File); f == nil || f.Superseded > 0 {
			lost[o.Part] = true
		} else if f.Deleted > 0 {
			trashed[o.File] = true
		}
	}
	chosen, known := map[int]bool{}, map[string]bool{}
	var old []Job
	for i, p := range db.Jobs {
		if p.Parent != id || p.Spec != "" {
			continue
		}
		named := isNamed(p)
		known[p.partID()], known[strconv.Itoa(p.Index)] = true, true
		if p.State == "pending" || !named && !lost[p.Index] && p.State == "done" {
			continue
		}
		// While the group still runs only the named parts go again; when it is
		// over, everything it lacks does.
		if !named && root.State == "pending" && len(want) > 0 {
			continue
		}
		if why := q.notRepeatable(p); why != "" {
			return 0, nil, bad("Часть " + p.partID() + " повторить нельзя: " + why)
		}
		chosen[p.Index] = true
		old = append(old, p)
		if p.Worker != "" && !slices.Contains(p.Avoid, p.Worker) && len(p.Avoid) < 16 {
			p.Avoid = append(slices.Clone(p.Avoid), p.Worker)
		}
		p.State, p.Worker, p.Finished, p.Result, p.Stored, p.Attempts, p.NotBefore, p.Checkpoint = "pending", "", 0, Result{}, false, 0, 0, nil
		p.LastError = clip(reason, 1000)
		db.Jobs[i] = p
	}
	for _, w := range want {
		if !known[w] {
			return 0, nil, bad("Части " + clipName(w, 64) + " нет")
		}
	}
	if len(chosen) == 0 {
		return 0, nil, bad("Части, требующие повтора, отсутствуют")
	}
	if err := q.roomFor(len(chosen) + 1); err != nil {
		return 0, nil, err
	}
	gone := map[string]bool{}
	var keep []OutputFile
	for _, o := range root.Outputs {
		if chosen[o.Part] {
			gone[o.File] = true
		} else {
			keep = append(keep, o)
		}
	}
	oldRoot := root
	root.Outputs, root.State, root.Finished, root.Result, root.Stored, root.FailedParts, root.LastError, root.Notified = keep, "pending", 0, Result{}, false, 0, "", false
	db.Jobs[at] = root
	if len(gone)+len(trashed) > 0 {
		db.Files = slices.Clone(db.Files)
		names := newNames(db.Files)
		for i := range db.Files {
			if f := &db.Files[i]; gone[f.ID] && f.live() {
				f.Deleted = now.Unix()
			} else if trashed[f.ID] && !gone[f.ID] {
				f.Name, f.Deleted = names.take(f.Owner, f.Name), 0
			}
		}
	}
	return len(chosen), func() {
		q.removeOutput(oldRoot)
		for _, p := range old {
			q.removeOutput(p)
		}
		q.dropCheckpoints(old)
	}, nil
}

// redoStage repeats parts of a stage and everything after it; with auto it
// is the reducer that asks. Called with q locked.
func (q *queue) redoStage(c *ChainRun, spec Spec, stage string, want []string, reason, auto string, now time.Time) error {
	s := c.stage(stage)
	if s == nil || s.Job == "" || len(s.Jobs) > 0 {
		return bad("Повторить отдельные части можно у этапа из частей")
	}
	db := q.database
	_, after, err := q.redoParts(&db, s.Job, want, reason, now)
	if err != nil {
		return err
	}
	var stop []string
	next := *c
	next.Stages = slices.Clone(c.Stages)
	next.State, next.Finished, next.Error = "running", 0, ""
	for i, x := range next.Stages {
		switch {
		case x.ID == stage && x.over():
			x.State, x.Finished, x.Error, x.Output, x.Cut, x.Full, x.Files, x.Continued = "running", 0, "", "", false, "", nil, false
			next.Stages[i] = x
		case ancestors(spec.Stages, x.ID)[stage]:
			if x.State == "running" {
				stop = append(stop, x.jobs()...)
			}
			redone := 0
			if auto != "" {
				if redone = x.Redone; x.ID == auto {
					redone++
				}
			}
			next.Stages[i] = StageRun{ID: x.ID, Name: x.Name, Kind: x.Kind, State: "waiting", Attempt: x.Attempt, Redone: redone}
		}
	}
	db.Chains = slices.Clone(q.Chains)
	for i := range db.Chains {
		if db.Chains[i].ID == c.ID {
			db.Chains[i] = next
		}
	}
	if err := q.save(db); err != nil {
		return err
	}
	after()
	for _, id := range stop {
		if j, ok := q.find(id); ok && j.State == "pending" {
			if _, err := q.action(request{Action: "cancel", ID: id}, now); err != nil {
				q.logErr(err)
			}
		}
	}
	q.notify()
	q.kickChains()
	return nil
}

// sendBack looks for a reducer that failed and named the parts to blame. It
// reports whether the chain was changed, or why the parts cannot be told.
// Called with q locked.
func (q *queue) sendBack(c *ChainRun, spec Spec, now time.Time) (bool, map[string]string) {
	why := map[string]string{}
	for _, s := range c.Stages {
		if s.State != "running" || s.Job == "" || len(s.Jobs) > 0 {
			continue
		}
		j, ok := q.find(s.Job)
		if !ok || j.State != "failed" || len(j.Redo) == 0 {
			continue
		}
		i := slices.IndexFunc(spec.Stages, func(x Stage) bool { return x.ID == s.ID })
		if i < 0 || s.Redone >= spec.Stages[i].Redo {
			continue
		}
		// The stage whose results the reducer reads; only without one any stage
		// before it that has such parts, if there is just one.
		before := ancestors(spec.Stages, s.ID)
		var from []string
		for _, p := range c.Stages {
			if !before[p.ID] || p.Job == "" || len(p.Jobs) > 0 || !q.hasParts(p.Job, j.Redo) {
				continue
			}
			if p.Job == j.InputFrom {
				from = []string{p.ID}
				break
			}
			from = append(from, p.ID)
		}
		if len(from) != 1 {
			why[s.ID] = "части не возвращены на повтор: " + map[bool]string{true: "ни один предыдущий этап не содержит их все", false: "части с такими id есть у этапов " + strings.Join(from, ", ") + ", укажите нужный в input.from"}[len(from) == 0]
			continue
		}
		err := q.redoStage(c, spec, from[0], j.Redo, "Возвращена этапом «"+spec.Stages[i].title()+"»: "+j.Error, s.ID, now)
		if err == nil {
			return true, nil
		}
		why[s.ID] = "части не возвращены на повтор: " + err.Error()
	}
	return false, why
}

func (q *queue) hasParts(job string, ids []string) bool {
	left := map[string]bool{}
	for _, id := range ids {
		left[id] = true
	}
	for i := range q.Jobs {
		if p := &q.Jobs[i]; p.Parent == job && p.Spec == "" {
			delete(left, p.PartID)
		}
	}
	return len(left) == 0
}

// validRedo bounds what an agent may ask for.
func validRedo(ids []string) bool {
	return !slices.ContainsFunc(ids, func(id string) bool { return !partName.MatchString(id) })
}

// clusterFacts is what a stage may ask about the devices open to its owner:
// ${{ cluster.devices }}, ${{ cluster.tools }} as JSON with the number of
// devices by program, and ${{ cluster.room }}: how much these devices could run
// at once. Called with q locked.
func (q *queue) clusterFacts(owner string) map[string]any {
	tools := map[string]int{}
	n := 0
	var open []Node
	for _, p := range q.nodes {
		if !p.Code || q.Paused[p.Name] || owner != "" && !q.Shared[p.Name] {
			continue
		}
		n++
		open = append(open, p.Node)
		for name, versions := range p.Tools {
			// What needs a card counts only where one is offered to tasks.
			if len(versions) > 0 && (p.GPU != "" || !hardwareTool(name)) {
				tools[name]++
			}
		}
	}
	b, _ := json.Marshal(tools)
	return map[string]any{"devices": n, "tools": string(b), "room": q.clusterRoom(open, owner)}
}

// roomDevice is a kind of device: those that differ in nothing here are counted.
type roomDevice struct {
	Count  int      `json:"count"`
	CPU    int      `json:"cpu"`
	MiB    int      `json:"memory_mib"`
	Slots  int      `json:"tasks,omitempty"` // at once, when it is limited
	Cards  []string `json:"cards,omitempty"` // maker:MiB
	Labels []string `json:"labels,omitempty"`
	Tools  []int    `json:"tools,omitempty"` // places in the list of names
}

// maxRoom keeps the text short enough for a variable of Windows.
const maxRoom = 24 << 10

// clusterRoom describes devices without their names, the largest first; what
// is over maxRoom is left out. Called with q locked.
func (q *queue) clusterRoom(open []Node, owner string) string {
	var out struct {
		CPU     int          `json:"cpu,omitempty"` // all the owner may take
		Tools   []string     `json:"tools"`
		Devices []roomDevice `json:"devices"`
	}
	out.Devices = []roomDevice{} // never null: a program walks over it
	if t := q.tenant(owner); t != nil && t.CPU != Unlimited {
		out.CPU = max(1, t.CPU)
	}
	names := map[string]int{} // devices with the program
	for _, n := range open {
		for name, versions := range n.Tools {
			if len(versions) > 0 && (n.GPU != "" || !hardwareTool(name)) {
				names[name]++
			}
		}
	}
	// Programs that few devices have give way when there are too many.
	common, size := slices.Sorted(maps.Keys(names)), 0
	slices.SortStableFunc(common, func(a, b string) int { return cmp.Compare(names[b], names[a]) })
	for i, name := range common {
		if size += len(name) + 3; size > maxRoom/2 {
			common = common[:i]
			break
		}
	}
	out.Tools = append([]string{}, common...)
	slices.Sort(out.Tools)
	kinds := map[string]*roomDevice{}
	for _, n := range open {
		d := roomDevice{CPU: n.CPU, MiB: n.MiB, Slots: q.Agents[n.Name].MaxTasks, Labels: q.labelsOf(n)}
		slices.Sort(d.Labels)
		for _, c := range newGPURoom(n, q.Agents[n.Name].GPUMiB).cards {
			d.Cards = append(d.Cards, fmt.Sprintf("%s:%d", c.vendor(), c.total))
		}
		for i, name := range out.Tools {
			if len(n.Tools[name]) > 0 && (n.GPU != "" || !hardwareTool(name)) {
				d.Tools = append(d.Tools, i)
			}
		}
		k := fmt.Sprintf("%+v", d)
		if kinds[k] == nil {
			kinds[k] = &d
		}
		kinds[k].Count++
	}
	for _, k := range slices.Sorted(maps.Keys(kinds)) {
		out.Devices = append(out.Devices, *kinds[k])
	}
	slices.SortStableFunc(out.Devices, func(a, b roomDevice) int { return cmp.Compare(b.CPU*b.Count, a.CPU*a.Count) })
	for {
		b, _ := json.Marshal(out)
		if len(b) <= maxRoom || len(out.Devices) == 0 {
			return string(b)
		}
		out.Devices = out.Devices[:len(out.Devices)*3/4]
	}
}

var errNoManifest = errors.New("the manifest was not fetched")

/* Large groups in the panel */

const (
	manyParts  = 600 // more are shown in pieces
	partPieces = 300
	partRows   = 300 // failed and repeated parts listed one by one
)

// partPiece is a run of neighbouring parts.
type partPiece struct {
	Index, From, To, Count int
	Done, Failed, Running  int     `json:",omitempty"`
	Progress               float64 // share that is done
	State                  string  // the one that needs attention most
}

type workerParts struct{ Done, Running int }

// briefView describes a group without listing every part: pieces, and whole
// only the parts that run, failed or repeat, and those asked for. Called with
// q locked.
func (q *queue) briefView(root Job, parts []*Job, from, to int) GroupView {
	view := q.groupSummary(root, q.busyParts()[root.ID])
	size := (len(parts) + partPieces - 1) / partPieces
	view.ByWorker = map[string]workerParts{}
	var chosen []*Job
	rows := 0
	for at := 0; at < len(parts); at += size {
		list := parts[at:min(at+size, len(parts))]
		b := partPiece{Index: len(view.Pieces) + 1, From: list[0].Index, To: list[len(list)-1].Index, Count: len(list), State: "pending"}
		cancelled := 0
		for _, p := range list {
			l, running := q.leases[p.ID]
			running = running && p.State == "pending"
			worker := p.Worker
			switch {
			case running:
				b.Running++
				worker = q.nodes[l.Owner].Name
			case p.State == "done":
				b.Done++
			case p.State == "failed":
				b.Failed++
			case p.State == "cancelled":
				cancelled++
			}
			tries := len(p.Tries)
			if p.State == "done" || p.State == "failed" {
				tries--
			}
			view.Again += max(0, tries)
			if worker != "" && (running || p.State == "done") {
				w := view.ByWorker[worker]
				if running {
					w.Running++
				} else {
					w.Done++
				}
				view.ByWorker[worker] = w
			}
			asked := p.Index >= from && p.Index <= to
			if !asked && !running && (p.State == "failed" || tries > 0) {
				if rows++; rows <= partRows {
					asked = true
				}
			}
			if asked || running {
				chosen = append(chosen, p)
			}
		}
		b.Progress = float64(b.Done) / float64(b.Count)
		switch {
		case b.Failed > 0:
			b.State = "failed"
		case b.Done == b.Count:
			b.State = "done"
		case b.Running > 0 || b.Done > 0:
			b.State = "running"
		case cancelled == b.Count:
			b.State = "cancelled"
		}
		view.Pieces = append(view.Pieces, b)
	}
	view.Items = q.groupView(root, chosen, true).Items
	view.OutputCount = len(root.Outputs)
	view.Outputs = root.Outputs[:min(partRows, len(root.Outputs))]
	return view
}
