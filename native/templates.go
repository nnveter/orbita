package main

// Templates: a saved description of a task or a chain with its versions.
// A version never changes, so a run can always say what it was made of. The
// rights to see the source, run, edit and publish are separate, and a
// version may be approved for people who may not run code of their own.

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	maxTVersions = 50
	maxTStored   = 16 << 20 // text of all versions together
	builtinID    = "orbita-"
)

type Template struct {
	ID, Name, Owner  string
	Description      string `json:",omitempty"`
	Created, Updated int64
	Versions         []TemplateVersion
	// Access gives rights to users by ID, "*" to all: view, run, edit, publish.
	Access  map[string][]string `json:",omitempty"`
	Builtin bool                `json:"-"`
	Lang    string              `json:"-"` // of a built-in one
	// Plugin the template is a tool of (plugins.go).
	Plugin string `json:"-"`
}

type TemplateVersion struct {
	N       int
	Text    string
	Note    string `json:",omitempty"`
	Author  string `json:",omitempty"`
	Created int64
	// Code is a digest of everything that decides what is executed.
	Code string
	// Modules are uploaded programs of the version.
	Modules []string `json:",omitempty"`
	// Approved for people without the right to run their own code.
	Approved   int64  `json:",omitempty"`
	ApprovedBy string `json:",omitempty"`
}

var templateRights = []string{"view", "run", "edit", "publish"}

// templateRight checks one right. "edit" shows the source as well, since
// nobody edits blindly; "run" shows nothing but the questions.
func (q *queue) templateRight(t Template, user, right string) bool {
	if t.Plugin != "" {
		p := q.plugin(t.Plugin)
		_, tool, _ := splitToolID(t.ID)
		return p != nil && (right == "run" && q.pluginRight(p, user, "run", tool) || right == "view" && q.pluginRight(p, user, "manage", ""))
	}
	if user == "" || !t.Builtin && t.Owner == user {
		return !t.Builtin || right == "view" || right == "run" || user == "" && right == "publish"
	}
	have := append(slices.Clone(t.Access[user]), t.Access["*"]...)
	if t.Builtin {
		have = append(have, "view", "run")
	}
	return slices.Contains(have, right) || right == "view" && slices.Contains(have, "edit") || right == "run" && slices.Contains(have, "edit")
}

func (q *queue) template(id string) (Template, bool) {
	if pluginOf(id) != "" {
		return q.pluginTemplate(id)
	}
	if strings.HasPrefix(id, builtinID) {
		for _, t := range builtinTemplates() {
			if t.ID == id {
				t.Versions = slices.Clone(t.Versions)
				if a, ok := q.BuiltinApproved[id]; ok && a.Code == t.Versions[0].Code {
					t.Versions[0].Approved, t.Versions[0].ApprovedBy = a.Approved, a.ApprovedBy
				}
				return t, true
			}
		}
		return Template{}, false
	}
	i := slices.IndexFunc(q.Templates, func(t Template) bool { return t.ID == id })
	if i < 0 {
		return Template{}, false
	}
	return q.Templates[i], true
}

// templateForRun picks the version a user may run: the one asked for, or the
// newest, or the newest approved one for those who may not run own code.
// Called with q locked.
func (q *queue) templateForRun(id string, version int, user string) (Template, TemplateVersion, error) {
	if pluginOf(id) != "" {
		return q.pluginForRun(id, version, user, false)
	}
	t, ok := q.template(id)
	if !ok || !q.templateRight(t, user, "run") {
		return t, TemplateVersion{}, bad("Шаблон не найден или недоступен")
	}
	ownCode := true
	if user != "" {
		who := q.tenant(user)
		ownCode = who != nil && who.Programs
	}
	for i := len(t.Versions) - 1; i >= 0; i-- {
		v := t.Versions[i]
		if version != 0 && v.N != version {
			continue
		}
		if ownCode || v.Approved > 0 && !templateHead(v.Text).open {
			return t, v, nil
		}
		if version != 0 {
			return t, v, bad("Эта версия шаблона ещё не утверждена для запуска без права на собственный код")
		}
	}
	if version != 0 {
		return t, TemplateVersion{}, bad(fmt.Sprintf("Версии %d у шаблона нет", version))
	}
	return t, TemplateVersion{}, bad("У шаблона нет утверждённой версии")
}

// codeDigest covers the parts of a description that decide what runs and
// what it may reach. Titles, hints and resources may change freely.
func codeDigest(tree *yaml.Node) string {
	h := sha256.New()
	var walk func(n *yaml.Node, p string)
	walk = func(n *yaml.Node, p string) {
		if n.Kind == yaml.ScalarNode {
			fmt.Fprintf(h, "%q=%q\n", p, n.Value)
			return
		}
		for i, c := range n.Content {
			if n.Kind == yaml.MappingNode {
				if i%2 == 1 {
					walk(c, p+"."+n.Content[i-1].Value)
				}
			} else {
				walk(c, fmt.Sprintf("%s[%d]", p, i))
			}
		}
	}
	task := func(t *yaml.Node, at string) {
		if t == nil {
			return
		}
		for _, k := range []string{"program", "environment"} {
			if x := child(t, k); x != nil {
				walk(x, at+"."+k)
			}
		}
	}
	task(child(tree, "task"), "task")
	for i, s := range items(child(tree, "stages")) {
		at := fmt.Sprintf("stages[%d]", i)
		task(child(s, "task"), at)
		for _, k := range []string{"type", "template", "version", "files", "merge", "notify", "http", "confirm"} {
			if x := child(s, k); x != nil {
				walk(x, at+"."+k)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// checkTemplate reads a description to be saved: its structure must be right
// with sample answers. Called with q locked.
func (q *queue) checkTemplate(text, owner string) (*yaml.Node, *launch, error) {
	tree, err := parseDoc([]byte(text))
	if err != nil {
		return nil, nil, err
	}
	var params []Param
	var errs specErrors
	if p := child(tree, "params"); p != nil {
		fillInto(p, &params, "params", &errs)
	}
	if len(errs) > 0 {
		return nil, nil, errs
	}
	l := &launch{owner: owner, author: owner, check: true}
	return tree, l, q.expandLaunch(l, tree, samples(params))
}

// modulesOf lists uploaded programs a description names.
func modulesOf(tree *yaml.Node) []string {
	var out []string
	add := func(t *yaml.Node) {
		if m := child(child(t, "program"), "module"); m != nil && m.Value != "" && !slices.Contains(out, m.Value) {
			out = append(out, m.Value)
		}
	}
	add(child(tree, "task"))
	for _, s := range items(child(tree, "stages")) {
		add(child(s, "task"))
	}
	return out
}

type templateRequest struct {
	Text, Note string
	Name       string
	// Version is what the edit began from; another one saved meanwhile is a
	// conflict unless Force.
	Version int
	Force   bool
	Access  map[string][]string
}

// templateAction changes templates. Called with q locked.
func (q *queue) templateAction(action, id string, r templateRequest, t *Tenant, now time.Time) (any, error) {
	user, author := "", "Администратор"
	if t != nil {
		user, author = t.ID, t.Name
	}
	db := q.database
	db.Templates = slices.Clone(q.Templates)
	at := slices.IndexFunc(db.Templates, func(x Template) bool { return x.ID == id })
	need := func(right string) error {
		if at < 0 || !q.templateRight(db.Templates[at], user, right) {
			return bad("Шаблон не найден или для этого действия нет прав")
		}
		return nil
	}
	switch action {
	case "template-save":
		tree, l, err := q.checkTemplate(r.Text, user)
		if err != nil {
			return nil, err
		}
		name := l.spec.Name
		if name == "" {
			return nil, specErrors{{Line: 1, Field: "name", Text: "укажите название шаблона"}}
		}
		v := TemplateVersion{N: 1, Text: r.Text, Note: clipName(strings.TrimSpace(r.Note), 300), Author: author, Created: now.Unix(), Code: codeDigest(tree), Modules: modulesOf(tree)}
		stored := len(r.Text)
		for _, x := range db.Templates {
			for _, y := range x.Versions {
				stored += len(y.Text)
			}
		}
		if stored > maxTStored {
			return nil, bad("Шаблоны занимают слишком много места. Удалите ненужные версии")
		}
		if id != "" {
			if err := need("edit"); err != nil {
				return nil, err
			}
			cur := db.Templates[at]
			last := cur.Versions[len(cur.Versions)-1]
			if r.Version != 0 && r.Version != last.N && !r.Force {
				return nil, bad(fmt.Sprintf("За время редактирования появилась версия %d. Сравните изменения или сохраните поверх", last.N))
			}
			for _, m := range v.Modules {
				if user != "" && !q.knowsModule(m, user) && !slices.Contains(last.Modules, m) {
					return nil, bad("Программа шаблона не найдена: загрузите файл заново")
				}
			}
			// The same code keeps its approval; changed code needs a new one.
			for _, old := range cur.Versions {
				if old.Approved > 0 && old.Code == v.Code {
					v.Approved, v.ApprovedBy = old.Approved, old.ApprovedBy
				}
			}
			v.N = last.N + 1
			cur.Versions = append(slices.Clone(cur.Versions), v)
			if n := len(cur.Versions); n > maxTVersions {
				cur.Versions = cur.Versions[n-maxTVersions:]
			}
			cur.Name, cur.Description, cur.Updated = name, l.spec.Description, now.Unix()
			db.Templates[at] = cur
			return map[string]any{"ID": id, "Version": v.N, "Approved": v.Approved > 0}, q.save(db)
		}
		if t != nil && !t.Programs {
			return nil, bad("Создание шаблонов требует права на собственный код")
		}
		for _, m := range v.Modules {
			if user != "" && !q.knowsModule(m, user) {
				return nil, bad("Программа шаблона не найдена: загрузите файл заново")
			}
		}
		x := Template{ID: rand.Text(), Name: name, Owner: user, Description: l.spec.Description, Created: now.Unix(), Updated: now.Unix(), Versions: []TemplateVersion{v}}
		db.Templates = append(db.Templates, x)
		return map[string]any{"ID": x.ID, "Version": 1}, q.save(db)
	case "template-copy":
		src, ok := q.template(id)
		if !ok || !q.templateRight(src, user, "view") {
			return nil, bad("Шаблон не найден или его исходник недоступен")
		}
		if src.Plugin != "" {
			return nil, bad("Инструмент плагина не копируется в шаблоны: копия осталась бы без обновлений и проверок плагина. Соберите цепочку с этим инструментом")
		}
		if t != nil && !t.Programs {
			return nil, bad("Создание шаблонов требует права на собственный код")
		}
		v := src.Versions[len(src.Versions)-1]
		v.N, v.Author, v.Created, v.Approved, v.ApprovedBy, v.Note = 1, author, now.Unix(), 0, "", own("Копия «"+src.Name+"»")
		x := Template{ID: rand.Text(), Name: clipName(src.Name, 110) + own(" (копия)"), Description: src.Description, Owner: user, Created: now.Unix(), Updated: now.Unix(), Versions: []TemplateVersion{v}}
		tree, err := parseDoc([]byte(v.Text))
		if err != nil {
			return nil, err
		}
		if n := child(tree, "name"); n != nil {
			n.Value = x.Name
			if text, err := formatDoc(tree); err == nil {
				x.Versions[0].Text = text
			}
		}
		db.Templates = append(db.Templates, x)
		return map[string]any{"ID": x.ID, "Version": 1}, q.save(db)
	case "template-restore":
		if err := need("edit"); err != nil {
			return nil, err
		}
		for _, v := range db.Templates[at].Versions {
			if v.N == r.Version {
				return q.templateAction("template-save", id, templateRequest{Text: v.Text, Note: own(fmt.Sprintf("Восстановлена версия %d", v.N))}, t, now)
			}
		}
		return nil, bad("Такой версии нет")
	case "template-access":
		if err := need("publish"); err != nil {
			return nil, err
		}
		access := map[string][]string{}
		for who, rights := range r.Access {
			if who != "*" && q.tenant(who) == nil {
				return nil, bad("Пользователь не найден")
			}
			for _, x := range rights {
				if !slices.Contains(templateRights, x) {
					return nil, bad("Права: view, run, edit, publish")
				}
			}
			if len(rights) > 0 {
				access[who] = rights
			}
		}
		x := db.Templates[at]
		x.Access = access
		db.Templates[at] = x
		return true, q.save(db)
	case "template-approve", "template-unapprove":
		// Approval lets others run this code on the devices: it needs the
		// administrator or the permission for it.
		if t != nil && !q.permsOf(t).may(permTemplates) {
			return nil, errNoPerm
		}
		if pluginOf(id) != "" {
			return nil, bad("Инструменты плагина утверждаются при установке его версии, а доступ к ним задаётся в карточке плагина")
		}
		if x, ok := q.template(id); ok && action == "template-approve" {
			for _, v := range x.Versions {
				if (x.Builtin || v.N == r.Version) && templateHead(v.Text).open {
					return nil, bad("В этом шаблоне программа выбирается при запуске, поэтому утверждение невозможно")
				}
			}
		}
		if b, ok := q.template(id); ok && b.Builtin {
			db.BuiltinApproved = map[string]TemplateVersion{}
			for k, v := range q.BuiltinApproved {
				db.BuiltinApproved[k] = v
			}
			delete(db.BuiltinApproved, id)
			if action == "template-approve" {
				db.BuiltinApproved[id] = TemplateVersion{Code: b.Versions[0].Code, Approved: now.Unix(), ApprovedBy: author}
			}
			return true, q.save(db)
		}
		if at < 0 {
			return nil, bad("Шаблон не найден")
		}
		x := db.Templates[at]
		x.Versions = slices.Clone(x.Versions)
		for i := range x.Versions {
			if x.Versions[i].N == r.Version {
				x.Versions[i].Approved, x.Versions[i].ApprovedBy = 0, ""
				if action == "template-approve" {
					x.Versions[i].Approved, x.Versions[i].ApprovedBy = now.Unix(), author
				}
				db.Templates[at] = x
				return true, q.save(db)
			}
		}
		return nil, bad("Такой версии нет")
	case "template-delete":
		if at < 0 || user != "" && db.Templates[at].Owner != user {
			return nil, bad("Удалить шаблон может его владелец или администратор")
		}
		for _, x := range q.Rules {
			if x.Launch.Template == id {
				return nil, bad("Шаблон использует правило «" + x.Name + "». Сначала удалите правило")
			}
		}
		for _, s := range q.Schedules {
			if s.Launch != nil && s.Launch.Template == id {
				return nil, bad("Шаблон запускается по расписанию. Сначала удалите расписание")
			}
		}
		gone := db.Templates[at]
		db.Templates = slices.Delete(db.Templates, at, at+1)
		if err := q.save(db); err != nil {
			return nil, err
		}
		for _, v := range gone.Versions {
			for _, m := range v.Modules {
				q.removeUnusedModule(m)
			}
		}
		return true, nil
	}
	return nil, bad("Неизвестное действие")
}

// moduleInUse reports whether templates, chains or a form being filled in
// refer to a program. Called with q locked.
func (q *queue) moduleInUse(module string) bool {
	found := false
	q.eachModule(func(m, _ string) { found = found || m == module })
	return found
}

func (q *queue) eachModule(f func(module, owner string)) {
	for _, h := range q.Held {
		f(h.Module, h.Owner)
	}
	for _, t := range q.Templates {
		for _, v := range t.Versions {
			for _, m := range v.Modules {
				f(m, t.Owner)
			}
		}
	}
	q.pluginModules(func(_ *Plugin, _ *PluginVersion, m string) { f(m, "") })
	for _, c := range q.Chains {
		for _, m := range c.Modules {
			f(m, c.Owner)
		}
	}
	for _, r := range q.Rules {
		for _, m := range r.Launch.Modules {
			f(m, r.Owner)
		}
	}
	for _, s := range q.Schedules {
		if s.Launch != nil {
			for _, m := range s.Launch.Modules {
				f(m, s.Owner)
			}
		}
	}
}

/* Views */

type templateView struct {
	ID, Name, Description string
	Owner, OwnerName      string `json:",omitempty"`
	Builtin, Mine         bool   `json:",omitempty"`
	Shared                bool   `json:",omitempty"`
	Rights                []string
	Version, Versions     int
	// Approved is the newest approved version, 0 without one.
	Approved         int   `json:",omitempty"`
	Created, Updated int64 `json:",omitempty"`
	Kind             string
	// Plugin the template belongs to, with its name and version.
	Plugin        string     `json:",omitempty"`
	PluginName    string     `json:",omitempty"`
	PluginVersion string     `json:",omitempty"`
	Params        []Param    `json:",omitempty"`
	About         *AboutSpec `json:",omitempty"`
}

func (q *queue) viewTemplate(t Template, user string) templateView {
	last := t.Versions[len(t.Versions)-1]
	v := templateView{ID: t.ID, Name: t.Name, Description: t.Description, Owner: t.Owner, OwnerName: q.tenantName0(t.Owner), Builtin: t.Builtin, Mine: t.Owner == user && !t.Builtin,
		Shared: len(t.Access) > 0, Version: last.N, Versions: len(t.Versions), Created: t.Created, Updated: t.Updated, Kind: "task"}
	for _, x := range templateRights {
		if q.templateRight(t, user, x) {
			v.Rights = append(v.Rights, x)
		}
	}
	for _, x := range t.Versions {
		if x.Approved > 0 {
			v.Approved = x.N
		}
	}
	if p := q.plugin(t.Plugin); t.Plugin != "" && p != nil {
		v.Plugin, v.PluginName, v.OwnerName = p.ID, p.title(), p.title()
		if x := p.version(0); x != nil {
			v.PluginVersion = x.Manifest.Version
		}
	}
	// What is asked before a run is shown for the version that would run.
	if _, x, err := q.templateForRun(t.ID, 0, user); err == nil {
		last = x
		v.Version = x.N
	}
	head := templateHead(last.Text)
	v.Params, v.About, v.Kind = head.params, head.about, head.kind
	return v
}

type headInfo struct {
	params []Param
	about  *AboutSpec
	kind   string
	open   bool
}

var heads sync.Map // digest of a text -> headInfo

func templateHead(text string) headInfo {
	key := sha256.Sum256([]byte(text))
	if h, ok := heads.Load(key); ok {
		return h.(headInfo)
	}
	h := headInfo{kind: "task"}
	if tree, err := parseDoc([]byte(text)); err == nil {
		var errs specErrors
		if p := child(tree, "params"); p != nil {
			fillInto(p, &h.params, "params", &errs)
		}
		if a := child(tree, "about"); a != nil {
			fillInto(a, &h.about, "about", &errs)
		}
		if child(tree, "stages") != nil {
			h.kind = "chain"
		}
		h.open = isOpen(tree)
	}
	heads.Store(key, h)
	return h
}

// templateList is every template a user may see. Called with q locked.
func (q *queue) templateList(user, lang string) []templateView {
	out := []templateView{}
	for _, t := range q.Templates {
		v := q.viewTemplate(t, user)
		if len(v.Rights) > 0 {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated > out[j].Updated })
	for i := range q.Plugins {
		p := &q.Plugins[i]
		cur := p.version(0)
		if cur == nil || p.open() != nil || cur.Manifest.fitsOrbita() != "" {
			continue
		}
		for _, x := range cur.Manifest.Tools {
			if t, ok := q.template(pluginToolID(p.ID, x.ID)); ok && !x.Hidden && q.templateRight(t, user, "run") {
				out = append(out, q.viewTemplate(t, user))
			}
		}
	}
	for _, b := range builtinTemplates() {
		if b.Lang != lang {
			continue
		}
		t, _ := q.template(b.ID)
		out = append(out, q.viewTemplate(t, user))
	}
	return out
}

// templateDetail shows versions; the text only with the right to see it.
// Called with q locked.
func (q *queue) templateDetail(id string, version int, user string) (any, error) {
	t, ok := q.template(id)
	if !ok || len(q.viewTemplate(t, user).Rights) == 0 {
		return nil, bad("Шаблон не найден")
	}
	source := q.templateRight(t, user, "view")
	type item struct {
		N          int
		Note       string `json:",omitempty"`
		Author     string `json:",omitempty"`
		Created    int64
		Approved   int64  `json:",omitempty"`
		ApprovedBy string `json:",omitempty"`
		Code       string `json:",omitempty"`
	}
	out := struct {
		templateView
		Items  []item
		Text   string              `json:",omitempty"`
		At     int                 `json:",omitempty"`
		Access map[string][]string `json:",omitempty"`
	}{templateView: q.viewTemplate(t, user)}
	for i := len(t.Versions) - 1; i >= 0; i-- {
		v := t.Versions[i]
		out.Items = append(out.Items, item{v.N, v.Note, v.Author, v.Created, v.Approved, v.ApprovedBy, clipName(v.Code, 12)})
		if source && (version == v.N || version == 0 && i == len(t.Versions)-1) {
			out.Text, out.At = v.Text, v.N
		}
	}
	if q.templateRight(t, user, "publish") {
		out.Access = t.Access
	}
	return out, nil
}

/* Templates that come with Orbita: one set in every language, since people
   read their code as well. orbita-images-en is orbita-images in English. */

//go:embed templates/*.yaml
var builtinFiles embed.FS

var builtinTemplates = sync.OnceValue(func() []Template {
	var out []Template
	files, _ := fs.Glob(builtinFiles, "templates/*.yaml")
	add := func(f, lang string, b []byte) {
		tree, err := parseDoc(b)
		if err != nil {
			log.Printf("template %s, %s: %v", f, lang, err)
			return
		}
		var name, about string
		if n := child(tree, "name"); n != nil {
			name = n.Value
		}
		if n := child(tree, "description"); n != nil {
			about = n.Value
		}
		id := builtinID + strings.TrimSuffix(path.Base(f), ".yaml")
		author := "Орбита "
		if lang != sourceLang {
			id += "-" + lang
			author = "Orbita "
		}
		out = append(out, Template{ID: id, Lang: lang, Name: name, Description: about, Builtin: true,
			Versions: []TemplateVersion{{N: 1, Text: string(b), Author: author + version, Code: codeDigest(tree)}}})
	}
	for _, lang := range languages() {
		c := catalogs()[lang]
		for _, f := range files {
			b, err := builtinFiles.ReadFile(f)
			if err != nil {
				continue
			}
			if c != nil {
				b = translateTemplate(b, func(s string) string { return c.Templates[s] })
			}
			add(f, lang, b)
		}
	}
	return out
})

// textDiff lists changed lines of two versions: "-" old, "+" new, " " both.
func textDiff(a, b string) []string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	if len(x)*len(y) > 4_000_000 {
		return []string{" Изменений слишком много для сравнения"}
	}
	lcs := make([][]int32, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int32, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			out = append(out, " "+x[i])
			i++
			j++
		case j >= len(y) || i < len(x) && lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, "-"+x[i])
			i++
		default:
			out = append(out, "+"+y[j])
			j++
		}
	}
	return out
}
