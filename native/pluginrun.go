package main

// Running tools of plugins. A launch becomes an ordinary task marked with the
// plugin and its version; here is what that mark changes: which files of the
// storage the code may name, which devices take it, and how a container is
// closed off. Below are the programs plugins need on devices: how an agent
// looks for them and how it prepares one after the administrator said so.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// PluginRun marks a task made by a tool of a plugin.
type PluginRun struct {
	ID, Version string
	N           int
	Hash        string
	// Network: a container may use it. Outputs: files of the result are kept.
	Network bool `json:",omitempty"`
	Outputs bool `json:",omitempty"`
}

// sandboxLevel is the agent that closes off containers of plugins.
const sandboxLevel = 15

const pluginInBox = "/plugin"

// markPlugin marks a task of a launch with its plugin. Called with q locked.
func (q *queue) markPlugin(l *launch, r *request) error {
	p := q.plugin(pluginOf(l.template))
	if p == nil {
		return nil
	}
	v := p.version(l.version)
	if v == nil {
		return nil
	}
	t := &r.Task
	t.Plugin = &PluginRun{ID: p.ID, Version: v.Manifest.Version, N: v.N, Hash: v.Hash, Network: v.Manifest.allows(allowNetwork), Outputs: v.Manifest.allows(allowOutputs)}
	if t.Kind == "image" {
		r.useModule = v.Hash // seen inside as /plugin
	}
	if t.Kind != "program" && t.Kind != "image" {
		return nil
	}
	set, err := p.settingsOf(v)
	if err != nil {
		return err
	}
	for k, x := range set {
		t.Env = withEnv(t.Env, "PLUGIN_"+strings.ToUpper(k), clip(plainText(x), 8<<10))
	}
	return nil
}

// known leaves out answers to questions another version asked.
func known(params []Param, given map[string]any) map[string]any {
	out := map[string]any{}
	for _, p := range params {
		if v, ok := given[p.Name]; ok {
			if _, err := p.value(v); err == nil {
				out[p.Name] = v
			}
		}
	}
	return out
}

// checkPlugin applies the bounds of the plugin to a task it makes. The code
// may print any path or ID and a chain passes it on, so what counts is not
// how the template is written but which files the task ends up with. Called
// with q locked.
func (q *queue) checkPlugin(r *request) error {
	t := &r.Task
	if t.Plugin == nil {
		return nil
	}
	p := q.plugin(t.Plugin.ID)
	if p == nil || p.version(t.Plugin.N) == nil {
		return bad("Версия плагина больше не хранится")
	}
	m := p.version(t.Plugin.N).Manifest
	if t.Chain == "" || t.Chain == "check" { // a stage was accepted with its chain
		if err := p.open(); err != nil {
			return err
		}
	}
	lacks := func(perm string) error {
		return bad("Плагину «" + m.Name + "» не разрешено: " + perm)
	}
	gpu := t.GPU || slices.ContainsFunc(r.parts, func(x partPlan) bool { return x.Resources != nil && x.Resources.GPU != nil })
	switch {
	case gpu && !m.allows(allowGPU):
		return lacks(allowGPU)
	case t.Kind == "program" && !m.allows(allowNative):
		return lacks(allowNative)
	case t.Notify != "" && !m.allows(allowNetwork):
		return lacks(allowNetwork)
	case len(t.Secrets) > 0 && !m.allows(allowSecrets):
		return lacks(allowSecrets)
	case t.Kind == "image" && r.Mesh && !m.allows(allowNetwork):
		return bad("Обмен данными между частями в контейнере требует разрешения " + allowNetwork)
	}
	reach := q.pluginReach(t)
	refuse := func(name string) error {
		return bad("Плагин «" + m.Name + "» обращается к файлу, который не был выбран: " + clipName(name, 200))
	}
	refs := append(slices.Clone(r.AttachIDs), r.StreamIDs...)
	if t.Dataset != "" {
		refs = append(refs, t.Dataset)
	}
	for _, x := range t.Mounts {
		if !m.allows(allowMounts) {
			return lacks(allowMounts)
		}
		if !reach.folder(x.Folder) {
			return refuse(x.Folder)
		}
	}
	for _, x := range refs {
		if err := q.pluginMay(reach, x, t.Owner); err != nil {
			return refuse(x)
		}
	}
	for _, x := range r.parts {
		for _, a := range x.attach {
			if f := q.storedFile(a.File); f == nil || !reach.file(f) {
				return refuse(a.Name)
			}
		}
	}
	if x := t.InputFrom; x != "" && !reach.jobs[x] {
		return bad("Плагин «" + m.Name + "» читает результат чужой задачи")
	}
	if x := r.manifest; x != "" && !reach.jobs[x] {
		if err := q.pluginMay(reach, q.fileRef(x, t.Owner), t.Owner); err != nil {
			return refuse(x)
		}
	}
	t.Tools = pluginTools(m, t.Tools)
	for i := range r.parts {
		r.parts[i].Tools = pluginTools(m, r.parts[i].Tools)
	}
	for i := range r.variants {
		r.variants = slices.Clone(r.variants)
		r.variants[i].Tools = pluginTools(m, r.variants[i].Tools)
	}
	return nil
}

// pluginReach is what a run of a plugin was given: the files and folders the
// person chose, and what the tasks of the same chain have made.
type pluginReach struct {
	files   map[string]bool
	folders []string
	jobs    map[string]bool
}

func (r *pluginReach) folder(p string) bool {
	return slices.ContainsFunc(r.folders, func(f string) bool { return f == "" || p == f || under(p, f) })
}

func (r *pluginReach) file(f *StoredFile) bool { return r.files[f.ID] || r.folder(parentOf(f.Name)) }

// give adds an answer to a question about a file or folder.
func (r *pluginReach) give(q *queue, v any, owner string) {
	s, _ := v.(string)
	if s == "" {
		return
	}
	for _, x := range strings.Split(strings.TrimPrefix(q.fileRef(s, owner), "files:"), ",") {
		if f, ok := strings.CutPrefix(x, "folder:"); ok {
			if f, ok = cleanStorePath(f); ok {
				r.folders = append(r.folders, f)
			}
		} else {
			r.files[x] = true
		}
	}
}

func (q *queue) pluginReach(t *Task) *pluginReach {
	r := &pluginReach{files: map[string]bool{}, jobs: map[string]bool{}}
	answered := func(template string, version int, given map[string]any) {
		tpl, _ := q.pluginTemplate(template)
		for _, v := range tpl.Versions {
			if v.N != version {
				continue
			}
			for _, p := range templateHead(v.Text).params {
				switch p.Type {
				case "file", "folder":
					r.give(q, given[p.Name], t.Owner)
				case "", "string": // a task named by the person, e.g. in a chain
					if s, ok := given[p.Name].(string); ok && s != "" {
						if j, ok := q.find(s); ok && j.Owner == t.Owner {
							r.jobs[s] = true
						}
					}
				}
			}
		}
	}
	c := q.chain(t.Chain)
	if c == nil || pluginOf(c.Template) != t.Plugin.ID {
		// Started by a person or a chain of theirs: they gave the answers.
		answered(t.Template, t.TemplateVersion, t.Params)
		return r
	}
	answered(c.Template, c.Version, c.Params)
	for _, s := range c.Stages {
		for _, id := range s.jobs() {
			r.jobs[id] = true
			if j, ok := q.find(id); ok {
				for _, a := range j.Attach { // checked when that stage began
					r.files[a.File] = true
				}
				for _, o := range j.Outputs {
					r.files[o.File] = true
				}
			}
		}
		for _, f := range s.Files {
			r.files[f.File] = true
		}
	}
	return r
}

var errNotGiven = errors.New("not given")

// pluginMay checks a file, a folder or several files by what they are now.
// Called with q locked.
func (q *queue) pluginMay(r *pluginReach, ref, owner string) error {
	for _, x := range strings.Split(strings.TrimPrefix(ref, "files:"), ",") {
		if f, ok := strings.CutPrefix(x, "folder:"); ok {
			if p, ok := cleanStorePath(f); ok && r.folder(p) {
				continue
			}
			list, err := q.datasetFiles(x, owner)
			if err != nil {
				return err
			}
			for i := range list {
				if !r.file(&list[i]) {
					return errNotGiven
				}
			}
		} else if f := q.storedFile(x); f == nil || !r.file(f) {
			return errNotGiven
		}
	}
	return nil
}

// checkPluginFiles bounds a stage of a plugin's chain that works with files
// itself. Called with q locked.
func (q *queue) checkPluginFiles(run *ChainRun, list []StoredFile) error {
	name := pluginOf(run.Template)
	if name == "" {
		return nil
	}
	r := q.pluginReach(&Task{Owner: run.Owner, TaskExtra: TaskExtra{Chain: run.ID, Plugin: &PluginRun{ID: name}}})
	for i := range list {
		if !r.file(&list[i]) {
			return errors.New("плагин обращается к файлу, который не был выбран: " + list[i].Name)
		}
	}
	return nil
}

// pluginOutputs tells whether files of a run may be kept.
func pluginOutputs(j Job) error {
	if j.Plugin != nil && !j.Plugin.Outputs {
		return errors.New("Плагину не разрешено сохранять файлы: требуется разрешение " + allowOutputs)
	}
	return nil
}

/* Programs on devices */

// knownTools are found by every agent itself.
var knownTools = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{"cuda": true}
	for _, p := range probes() {
		out[p.name] = true
	}
	return out
})

func knownTool(name string) bool { return knownTools()[name] || strings.HasPrefix(name, "ffmpeg.") }

var toolMark = regexp.MustCompile(`\.p[0-9a-f]{8}\b`)

// plainTool is a requirement as the plugin wrote it.
func plainTool(s string) string { return toolMark.ReplaceAllString(s, "") }

// reported is the name agents report the program by. It carries a digest of
// the check: another plugin with its own idea of the same program, or a
// false one, cannot answer for this one.
func (d PluginDepend) reported() string {
	if d.Check == nil {
		return d.Tool
	}
	b, _ := json.Marshal(struct {
		C *ToolCheck
		I map[string]ToolInstall
	}{d.Check, d.Install})
	return d.Tool + ".p" + digest(b)[:8]
}

// pluginTools puts reported names into requirements.
func pluginTools(m PluginManifest, tools []string) []string {
	out := slices.Clone(tools)
	for i, t := range out {
		some := strings.Split(t, "|")
		for k, one := range some {
			name, op, v, ok := parseTool(one)
			if !ok {
				continue
			}
			for _, d := range m.Dependencies {
				if d.Tool == name && d.Check != nil {
					some[k] = d.reported() + op + v
				}
			}
		}
		out[i] = strings.Join(some, "|")
	}
	return out
}

// ToolOrder is a consent to put one exact file on one device.
type ToolOrder struct {
	Plugin, Tool, Device, SHA256, By string
	At                               int64
}

// toolOrder tells an agent about a program: how to check it and, after a
// consent, where to take it.
type toolOrder struct {
	Name    string
	Check   ToolCheck
	Install *ToolInstall `json:",omitempty"`
}

// installFor is the file for a device, if the plugin has one.
func (d PluginDepend) installFor(n Node) (ToolInstall, bool) {
	x, ok := d.Install[n.platform()]
	return x, ok
}

// liveTools are versions of plugins, besides those new work gets, that
// accepted work still runs on. It is looked up at every poll of an agent and
// the queue may be long, so the answer is kept for a few seconds.
type liveTools struct {
	of   *Plugin // the list it was made of
	at   time.Time
	seen map[string]bool // "ID#N"
}

func versionMark(id string, n int) string { return fmt.Sprintf("%s#%d", id, n) }

// toolVersions are the versions whose programs devices look for: the current
// ones, and those of accepted work, whatever has happened to the plugin
// since. Called with q locked.
func (q *queue) toolVersions() []*PluginVersion {
	var out []*PluginVersion
	var old []*PluginVersion
	for i := range q.Plugins {
		p := &q.Plugins[i]
		for k := range p.Versions {
			v := &p.Versions[k]
			if !slices.ContainsFunc(v.Manifest.Dependencies, func(d PluginDepend) bool { return d.Check != nil }) {
				continue
			}
			if v.N == p.Current && p.open() == nil {
				out = append(out, v)
			} else {
				old = append(old, v)
			}
		}
	}
	if len(old) == 0 {
		return out
	}
	if l := &q.toolsLive; l.seen == nil || l.of != &q.Plugins[0] || time.Since(l.at) > 5*time.Second {
		*l = liveTools{&q.Plugins[0], time.Now(), map[string]bool{}}
		for _, i := range q.index().pending {
			if x := q.Jobs[i].Plugin; x != nil {
				l.seen[versionMark(x.ID, x.N)] = true
			}
		}
		for i := range q.Chains {
			c := &q.Chains[i]
			if c.State != "running" {
				continue
			}
			if p := pluginOf(c.Template); p != "" {
				l.seen[versionMark(p, c.Version)] = true
			}
			if _, spec, err := q.chainSpec(c); err == nil {
				for _, s := range spec.Stages {
					if p := pluginOf(s.Template); p != "" {
						l.seen[versionMark(p, max(s.Version, c.Pins[s.ID]))] = true
					}
				}
			}
		}
	}
	for _, v := range old {
		if q.toolsLive.seen[versionMark(v.Manifest.ID, v.N)] {
			out = append(out, v)
		}
	}
	return out
}

// toolOrders are the programs of plugins a device looks for. Called with q
// locked.
func (q *queue) toolOrders(n Node) []toolOrder {
	if n.Level < sandboxLevel {
		return nil
	}
	var out []toolOrder
	for _, v := range q.toolVersions() {
		for _, d := range v.Manifest.Dependencies {
			if d.Check == nil || len(d.Platforms) > 0 && !slices.Contains(d.Platforms, n.OS) && !slices.Contains(d.Platforms, n.platform()) {
				continue
			}
			o := toolOrder{Name: d.reported(), Check: *d.Check}
			if x, ok := d.installFor(n); ok && q.Agents[n.Name].Trusted && q.ordered(v.Manifest.ID, d, n) {
				o.Install = &x
			}
			if k := slices.IndexFunc(out, func(x toolOrder) bool { return x.Name == o.Name }); k < 0 {
				out = append(out, o)
			} else if out[k].Install == nil {
				out[k].Install = o.Install
			}
		}
	}
	return out
}

// ordered: there is a consent to the very file this version offers for the
// device. One to an earlier file does not count. Called with q locked.
func (q *queue) ordered(plugin string, d PluginDepend, n Node) bool {
	x, ok := d.installFor(n)
	return ok && slices.ContainsFunc(q.ToolOrders, func(o ToolOrder) bool {
		return o.Plugin == plugin && o.Tool == d.Tool && o.Device == n.Name && o.SHA256 == x.SHA256
	})
}

// orderTool prepares a program on a device or takes it away again. Called
// with q locked.
func (q *queue) orderTool(action string, p *Plugin, r pluginRequest, by string, now time.Time) (any, error) {
	db := q.database
	// A consent to the file of an earlier version stays for its last tasks.
	db.ToolOrders = slices.DeleteFunc(slices.Clone(q.ToolOrders), func(o ToolOrder) bool {
		return o.Plugin == p.ID && o.Tool == r.Tool && o.Device == r.Device && (action == "plugin-tool-remove" || o.SHA256 == r.Hash)
	})
	if action == "plugin-tool-remove" {
		return true, q.save(db)
	}
	m := p.version(0).Manifest
	i := slices.IndexFunc(m.Dependencies, func(d PluginDepend) bool { return d.Tool == r.Tool })
	if i < 0 {
		return nil, bad("У плагина нет такой зависимости")
	}
	var n Node
	for _, x := range q.nodes {
		if x.Name == r.Device {
			n = x.Node
		}
	}
	if n.Name == "" {
		return nil, bad("Устройство не в сети")
	}
	x, ok := m.Dependencies[i].installFor(n)
	switch {
	case !ok:
		return nil, bad("Для платформы " + n.platform() + " плагин не предлагает установку. Установите программу на устройство самостоятельно")
	case r.Hash != x.SHA256:
		return nil, bad("Подтвердите адрес и контрольную сумму файла")
	case !n.Code:
		return nil, bad("Собственный код запрещён на этом устройстве")
	case !q.Agents[n.Name].Trusted:
		return nil, bad("Отметьте устройство доверенным: программа будет выполняться без изоляции")
	case n.Level < sandboxLevel:
		return nil, bad("Обновите агент на устройстве")
	}
	db.ToolOrders = append(db.ToolOrders, ToolOrder{Plugin: p.ID, Tool: r.Tool, Device: n.Name, SHA256: x.SHA256, By: by, At: now.Unix()})
	return true, q.save(db)
}

// tidyToolOrders forgets consents to files no version in use offers: those of
// removed plugins and of versions whose last task has ended. A plugin that is
// only switched off keeps them. Called with q locked.
func (q *queue) tidyToolOrders() {
	if len(q.ToolOrders) == 0 {
		return
	}
	used := map[string]bool{}
	mark := func(v *PluginVersion) {
		for _, d := range v.Manifest.Dependencies {
			for _, x := range d.Install {
				used[v.Manifest.ID+" "+d.Tool+" "+x.SHA256] = true
			}
		}
	}
	for i := range q.Plugins {
		if v := q.Plugins[i].version(0); v != nil && q.Plugins[i].Removed == 0 {
			mark(v)
		}
	}
	for _, v := range q.toolVersions() {
		mark(v)
	}
	db := q.database
	db.ToolOrders = slices.DeleteFunc(slices.Clone(q.ToolOrders), func(o ToolOrder) bool { return !used[o.Plugin+" "+o.Tool+" "+o.SHA256] })
	if len(db.ToolOrders) != len(q.ToolOrders) {
		q.logErr(q.save(db))
	}
}

// fillNeeds tells which devices have the programs. Called with q locked.
func (q *queue) fillNeeds(f *pluginFacts, plugin string) {
	for i := range f.Needs {
		x := &f.Needs[i]
		if plugin == "" && !x.Known {
			continue // devices look for it once the plugin is installed
		}
		want := pluginTools(f.Manifest, strings.Split(x.Want, ", "))
		x.Have, x.Lack, x.Orders = map[string]string{}, map[string]string{}, map[string]string{}
		for _, p := range q.nodes {
			why := lacksTool(Job{Task: Task{TaskExtra: TaskExtra{Tools: want}}}, p.Node)
			name, _, _, _ := parseTool(want[0])
			if why == "" {
				x.Have[p.Name] = strings.Join(p.Tools[name], ", ")
			} else {
				x.Lack[p.Name] = why
			}
			if slices.ContainsFunc(f.Manifest.Dependencies, func(d PluginDepend) bool { return d.Tool == x.Tool && q.ordered(plugin, d, p.Node) }) {
				note := p.ToolNotes[name]
				if note == "" && why != "" {
					note = "ожидает устройство"
				}
				x.Orders[p.Name] = note
			}
		}
	}
}

/* Agent: programs of plugins */

func (o toolOrder) probe() probe {
	c := o.Check
	arg := c.Arg
	if arg == "" {
		arg = versionArgs[0]
	}
	p := probe{name: o.Name}
	if c.Pattern != "" {
		p.pattern, _ = regexp.Compile(c.Pattern)
	}
	if o.Install != nil {
		if exe := toolExe(*o.Install); fileExists(exe) {
			p.commands = append(p.commands, []string{exe, arg})
		}
	}
	// Main has checked this as well; the device does not rely on it.
	if bareProgram.MatchString(c.Command) && slices.Contains(versionArgs, arg) {
		if exe, err := exec.LookPath(c.Command); err == nil {
			if exe, err = filepath.Abs(exe); err == nil {
				p.commands = append(p.commands, []string{exe, arg})
			}
		}
	}
	for _, x := range c.Paths {
		if strings.Contains(x, "..") || !slices.ContainsFunc(programFolders, func(f string) bool { return strings.HasPrefix(x, f) }) || !slices.Contains(versionArgs, arg) {
			continue
		}
		x = strings.NewReplacer("%ProgramFiles%", os.Getenv("ProgramFiles"), "%ProgramFiles(x86)%", os.Getenv("ProgramFiles(x86)")).Replace(x)
		p.commands = append(p.commands, installed(arg, filepath.FromSlash(x))...)
	}
	return p
}

// follow takes the programs Main asks about. A change starts a new look; an
// ordered one is prepared first.
func (c *toolChest) follow(orders []toolOrder, code bool) {
	b, _ := json.Marshal(orders)
	c.Lock()
	defer c.Unlock()
	if string(b) == c.ordersOf {
		return
	}
	c.orders, c.ordersOf, c.at = orders, string(b), time.Time{}
	if c.busy { // the look under way does not know them
		c.again = true
	}
	keep := map[string]bool{}
	c.notes = map[string]string{}
	for _, o := range orders {
		if o.Install == nil {
			continue
		}
		keep[filepath.Base(toolDir(*o.Install))] = true
		if fileExists(toolExe(*o.Install)) {
			continue
		}
		if !code {
			c.notes[o.Name] = "собственный код запрещён"
			continue
		}
		c.notes[o.Name] = "загружается"
		go func() {
			err := prepareTool(context.Background(), *o.Install)
			c.Lock()
			defer c.Unlock()
			if c.ordersOf != string(b) {
				return
			}
			if delete(c.notes, o.Name); err != nil {
				log.Printf("tool %s: %v", plainTool(o.Name), err)
				c.notes[o.Name] = "ошибка: " + clipName(err.Error(), 300)
			}
			c.at, c.again = time.Time{}, c.busy
		}()
	}
	if list, err := os.ReadDir(workDir("tools")); err == nil {
		for _, e := range list {
			if !keep[e.Name()] {
				os.RemoveAll(filepath.Join(workDir("tools"), e.Name()))
			}
		}
	}
}

func toolDir(x ToolInstall) string { return filepath.Join(workDir("tools"), x.SHA256[:32]) }

func toolExe(x ToolInstall) string {
	if !sha256Text.MatchString(x.SHA256) {
		return ""
	}
	name := x.Exe
	if name == "" {
		name = path.Base(strings.SplitN(x.URL, "?", 2)[0])
	}
	if badPackagePath(name) != "" {
		return ""
	}
	return filepath.Join(toolDir(x), filepath.FromSlash(name))
}

const maxToolSize = 2 << 30

// toolClient fetches programs: only over TLS, wherever it is sent.
var toolClient = &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
	if r.URL.Scheme != "https" || len(via) > 5 {
		return errors.New("недопустимое перенаправление")
	}
	return nil
}}

// prepareTool downloads a program whose exact content was agreed to.
func prepareTool(ctx context.Context, x ToolInstall) error {
	exe := toolExe(x)
	if exe == "" || !webLink(x.URL) {
		return errors.New("некорректное описание файла")
	}
	if privileged() {
		return errors.New("агент работает с правами администратора: чужие программы под ними не устанавливаются. Запустите агент от обычного пользователя или установите программу самостоятельно")
	}
	defer lockEntry("tool-" + x.SHA256)()
	if fileExists(exe) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", x.URL, nil)
	if err != nil {
		return err
	}
	resp, err := toolClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("файл недоступен: " + resp.Status)
	}
	f, err := os.CreateTemp(workDir("tmp"), "tool-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxToolSize+1))
	if e := f.Close(); err == nil {
		err = e
	}
	switch {
	case err != nil:
		return err
	case n > maxToolSize:
		return errors.New("файл больше 2 ГиБ")
	case hex.EncodeToString(h.Sum(nil)) != x.SHA256:
		return errors.New("контрольная сумма файла не совпадает с подтверждённой")
	}
	dir := toolDir(x)
	tmp := dir + ".new"
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	rel, _ := filepath.Rel(dir, exe)
	link := strings.ToLower(strings.SplitN(x.URL, "?", 2)[0])
	switch {
	case x.Exe != "" && strings.HasSuffix(link, ".zip"):
		err = extract(f.Name(), tmp, maxToolSize>>20*2)
	case x.Exe != "" && (strings.HasSuffix(link, ".tar.gz") || strings.HasSuffix(link, ".tgz")):
		err = untar(f.Name(), tmp, maxToolSize*2)
	default:
		if err = os.MkdirAll(filepath.Dir(filepath.Join(tmp, rel)), 0o755); err == nil {
			err = copyTo(f.Name(), filepath.Join(tmp, rel), 0o755)
		}
	}
	if err != nil {
		return err
	}
	if !fileExists(filepath.Join(tmp, rel)) {
		return errors.New("в архиве нет файла " + x.Exe)
	}
	os.RemoveAll(dir)
	return os.Rename(tmp, dir)
}

// untar unpacks plain files and folders and leaves links out.
func untar(file, dir string, most int64) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	r := tar.NewReader(z)
	var total int64
	for {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.Trim(strings.TrimPrefix(h.Name, "./"), "/")
		if h.Typeflag != tar.TypeReg || name == "" {
			continue
		}
		if why := badPackagePath(name); why != "" {
			return errors.New("недопустимый путь в архиве: " + clipName(name, 100))
		}
		if total += h.Size; total > most {
			return errors.New("распакованный архив слишком велик")
		}
		to := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, r)
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			return err
		}
	}
}

// toolsAtHand finds the programs a run requires that lie outside PATH: the
// path by the name they are started with.
func (c *toolChest) toolsAtHand(j Job) map[string]string {
	out := map[string]string{}
	for _, t := range j.Tools {
		for _, one := range strings.Split(t, "|") {
			name, _, _, ok := parseTool(one)
			if !ok || !toolMark.MatchString(name) {
				continue
			}
			if f, ok := c.choose(j, name); ok && len(f.command) > 0 && filepath.IsAbs(f.command[0]) {
				out[strings.TrimSuffix(filepath.Base(f.command[0]), ".exe")] = f.command[0]
			}
		}
	}
	return out
}

// toolEnv puts them on PATH and names each in TOOL_NAME.
func toolEnv(env []string, tools map[string]string) []string {
	var dirs []string
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		dirs = addOnce(dirs, filepath.Dir(tools[name]))
		env = append(env, "TOOL_"+strings.ToUpper(regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(name, "_"))+"="+tools[name])
	}
	if len(dirs) == 0 {
		return env
	}
	for i := len(env) - 1; i >= 0; i-- { // the last one counts
		if strings.HasPrefix(env[i], "PATH=") {
			env[i] += string(os.PathListSeparator) + strings.Join(dirs, string(os.PathListSeparator))
			break
		}
	}
	return env
}

/* Agent: containers of plugins */

// sandboxArgs close off the container of a plugin: no network unless it was
// agreed to, no rights over the system, nothing to write to but the result
// and /tmp.
func sandboxArgs(j Job) []string {
	args := []string{"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--tmpfs", fmt.Sprintf("/tmp:rw,exec,nosuid,nodev,size=%dm", j.MiB), "-e", "HOME=/tmp"}
	if !j.Plugin.Network {
		args = append(args, "--network", "none")
	}
	if uid := os.Getuid(); runtime.GOOS == "linux" && uid > 0 {
		// Without rights over the system root inside could not write to the
		// folder of the result, which belongs to the agent.
		args = append(args, "--user", fmt.Sprintf("%d:%d", uid, os.Getgid()))
	}
	return args
}

// boxPlugin mounts the package into its container.
func boxPlugin(ctx context.Context, run *runner, j Job, node Node) ([]string, func(), error) {
	m, err := acquireModule(ctx, run.base, run.key, node, j)
	if err != nil {
		return nil, nil, networkError{err}
	}
	dir, err := unpack(m, "plugin.zip", j.caps().UnpackMiB)
	if err != nil {
		releaseModule(m)
		return nil, nil, err
	}
	args := append(sandboxArgs(j), "-v", dir+":"+pluginInBox+":ro", "-e", "CLUSTER_PLUGIN="+pluginInBox)
	if j.Workdir == "" {
		args = append(args, "-w", pluginInBox)
	}
	return args, func() { releaseModule(m) }, nil
}
