package main

// Plugins: packages of tools and pages by other people. A plugin adds nothing
// to the way work is done: each of its tools is a template whose ID is
// PLUGIN:TOOL and whose versions are those of the package, so forms, chains,
// schedules, rules, the command line and the API all go through the same
// templateForRun, and switching a plugin off closes all of these at once.
//
// A version never changes: its code is named by the digest of the package,
// and work that has been accepted goes on with the version it began with.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	keptPluginVersions = 5
	maxPluginLog       = 100
	stageKeep          = time.Hour
	keptPreviews       = 5 // of one person
	maxPlugins         = 200
	pluginCheckEvery   = 6 * time.Hour
)

type Plugin struct {
	ID       string
	Source   PluginSource
	Versions []PluginVersion
	// Current is the number of the version new work gets.
	Current  int
	Last     int   // the largest number given so far
	Disabled bool  `json:",omitempty"`
	Removed  int64 `json:",omitempty"` // kept for its work and data only
	// Access gives rights by user, "*" to all: view, run, run:TOOL, configure.
	Access   map[string][]string `json:",omitempty"`
	Settings map[string]any      `json:",omitempty"`

	AutoCheck  bool           `json:",omitempty"`
	AutoUpdate bool           `json:",omitempty"`
	Previews   bool           `json:",omitempty"` // offer pre-releases too
	Available  *PluginRelease `json:",omitempty"`
	Checked    int64          `json:",omitempty"`
	CheckError string         `json:",omitempty"`

	Created, Updated int64
	Log              []pluginEvent `json:",omitempty"`
	// Given are files and folders people have left to the plugin until they
	// take them back, by user.
	Given map[string][]string `json:",omitempty"`
	// Data is what pages keep, by user.
	Data map[string]map[string]json.RawMessage `json:",omitempty"`
}

// PluginSource is where a package comes from.
type PluginSource struct {
	Kind string // github or zip
	File string `json:",omitempty"`
	Repo string `json:",omitempty"`
	// RepoID stays the same when a repository is renamed and differs when
	// another one takes its name.
	RepoID int64  `json:",omitempty"`
	Path   string `json:",omitempty"` // folder of the plugin in the repository
	// RefKind: release, tag, branch or commit.
	RefKind    string `json:",omitempty"`
	Ref        string `json:",omitempty"`
	SHA        string `json:",omitempty"`
	Connection string `json:",omitempty"` // GitConnection with access to it
	Private    bool   `json:",omitempty"`
}

type PluginVersion struct {
	N        int
	Hash     string // of the package, which is also its module
	Source   PluginSource
	Manifest PluginManifest
	Tools    []pluginTool
	Icon     string `json:",omitempty"`
	Size     int64
	Files    int
	// Installed by whom and when: the consent to exactly this content.
	Installed   int64
	InstalledBy string
	Token       string `json:",omitempty"` // of the preview, for a repeated request
	// Dev: installed by "cluster plugin dev"; the next one takes its place.
	Dev bool `json:",omitempty"`
}

// PluginRelease is a newer version found at the source.
type PluginRelease struct {
	RefKind, Ref, SHA, Version string
	Name, Notes, URL           string   `json:",omitempty"`
	At                         int64    `json:",omitempty"`
	Problem                    string   `json:",omitempty"` // why it cannot be installed
	Manual                     string   `json:",omitempty"` // why a person has to decide
	Permissions                []string `json:",omitempty"` // those it asks for in addition
}

type pluginEvent struct {
	At               int64
	What, By, Detail string
	Error            string `json:",omitempty"`
}

// pluginToolID names a tool among templates. IDs of others have no colon.
func pluginToolID(plugin, tool string) string { return plugin + ":" + tool }

func splitToolID(id string) (plugin, tool string, ok bool) { return strings.Cut(id, ":") }

func pluginOf(template string) string {
	p, _, ok := splitToolID(template)
	if !ok {
		return ""
	}
	return p
}

// pluginAuthor stands for the plugin where a template needs an author: it
// owns no secrets and no files.
func pluginAuthor(id string) string { return "plugin:" + id }

func (q *queue) plugin(id string) *Plugin {
	i := slices.IndexFunc(q.Plugins, func(p Plugin) bool { return p.ID == id })
	if i < 0 {
		return nil
	}
	return &q.Plugins[i]
}

func (p *Plugin) version(n int) *PluginVersion {
	if n == 0 {
		n = p.Current
	}
	i := slices.IndexFunc(p.Versions, func(v PluginVersion) bool { return v.N == n })
	if i < 0 {
		return nil
	}
	return &p.Versions[i]
}

func (v *PluginVersion) tool(id string) (PluginTool, pluginTool, bool) {
	i := slices.IndexFunc(v.Manifest.Tools, func(t PluginTool) bool { return t.ID == id })
	k := slices.IndexFunc(v.Tools, func(t pluginTool) bool { return t.ID == id })
	if i < 0 || k < 0 {
		return PluginTool{}, pluginTool{}, false
	}
	return v.Manifest.Tools[i], v.Tools[k], true
}

// updatePlugin changes a plugin and saves it. Called with q locked.
func (q *queue) updatePlugin(id string, f func(*Plugin)) error {
	db := q.database
	db.Plugins = slices.Clone(q.Plugins)
	i := slices.IndexFunc(db.Plugins, func(p Plugin) bool { return p.ID == id })
	if i < 0 {
		return errNoPlugin
	}
	p := db.Plugins[i]
	p.Versions, p.Log = slices.Clone(p.Versions), slices.Clone(p.Log)
	f(&p)
	if n := len(p.Log); n > maxPluginLog {
		p.Log = p.Log[n-maxPluginLog:]
	}
	db.Plugins[i] = p
	return q.save(db)
}

var errNoPlugin = bad("Плагин не найден или недоступен")

/* Rights */

// pluginRight checks view, run, configure or manage; tool narrows run.
// Called with q locked.
func (q *queue) pluginRight(p *Plugin, user, right, tool string) bool {
	if user == "" || right == "run" && user == pluginAuthor(p.ID) {
		return true
	}
	t := q.tenant(user)
	if t == nil || t.Suspended {
		return false
	}
	perms := q.permsOf(t)
	if perms.may(permPluginsManage) {
		return true
	}
	if right == "manage" {
		return false
	}
	have := append(slices.Clone(p.Access[user]), p.Access["*"]...)
	runs := slices.ContainsFunc(have, func(x string) bool { return x == "run" || strings.HasPrefix(x, "run:") })
	switch right {
	case "view":
		return perms.may(permPluginsView) || runs || slices.Contains(have, "view") || slices.Contains(have, "configure")
	case "run":
		return t.can(accessCompute) && (slices.Contains(have, "run") || tool != "" && slices.Contains(have, "run:"+tool) || tool == "" && runs)
	}
	return slices.Contains(have, right)
}

// pluginTemplate is a tool as a template with a version for every version of
// the package that has it, the current one last. Called with q locked.
func (q *queue) pluginTemplate(id string) (Template, bool) {
	name, tool, _ := splitToolID(id)
	p := q.plugin(name)
	if p == nil {
		return Template{}, false
	}
	t := Template{ID: id, Owner: pluginAuthor(p.ID), Plugin: p.ID, Created: p.Created, Updated: p.Updated}
	add := func(v *PluginVersion) {
		m, x, ok := v.tool(tool)
		if !ok {
			return
		}
		t.Name, t.Description = m.Name, m.Description
		mods := []string{v.Hash}
		if x.Module != "" {
			mods = append(mods, x.Module)
		}
		t.Versions = append(t.Versions, TemplateVersion{N: v.N, Text: x.Text, Note: "Версия " + v.Manifest.Version, Author: v.Manifest.Name, Created: v.Installed, Code: x.Code, Modules: mods, Approved: v.Installed, ApprovedBy: v.InstalledBy})
	}
	for i := range p.Versions {
		if p.Versions[i].N != p.Current {
			add(&p.Versions[i])
		}
	}
	if v := p.version(0); v != nil {
		add(v)
	}
	return t, len(t.Versions) > 0
}

// pluginForRun picks a version of a tool to run. New work needs the plugin
// switched on and the right of the user; work accepted before goes on with
// its own version whatever has happened since. Called with q locked.
func (q *queue) pluginForRun(id string, version int, user string, accepted bool) (Template, TemplateVersion, error) {
	none := TemplateVersion{}
	name, tool, _ := splitToolID(id)
	p := q.plugin(name)
	if p == nil || !accepted && !q.pluginRight(p, user, "run", tool) {
		return Template{}, none, bad("Инструмент плагина не найден или недоступен")
	}
	title := p.title()
	if !accepted {
		if err := p.open(); err != nil {
			return Template{}, none, err
		}
	}
	if version == 0 {
		version = p.Current
	}
	v := p.version(version)
	if v == nil {
		return Template{}, none, bad("Эта версия плагина «" + title + "» больше не хранится")
	}
	if why := v.Manifest.fitsOrbita(); why != "" {
		return Template{}, none, bad("Плагин «" + title + "» несовместим: " + why)
	}
	if !accepted {
		if _, err := p.settingsOf(v); err != nil {
			return Template{}, none, err
		}
	}
	t, _ := q.pluginTemplate(id)
	i := slices.IndexFunc(t.Versions, func(x TemplateVersion) bool { return x.N == version })
	if i < 0 {
		return t, none, bad("В версии " + v.Manifest.Version + " плагина «" + title + "» нет инструмента «" + tool + "»")
	}
	return t, t.Versions[i], nil
}

func (p *Plugin) title() string {
	if v := p.version(0); v != nil {
		return v.Manifest.Name
	}
	return p.ID
}

// settingsOf are the settings of the plugin for one of its versions: values
// of another one that still fit, and defaults. A required one that nobody has
// filled in stops the work instead of being left out.
func (p *Plugin) settingsOf(v *PluginVersion) (map[string]any, error) {
	set, err := answers(v.Manifest.Settings, known(v.Manifest.Settings, p.Settings))
	var list specErrors
	if errors.As(err, &list) {
		var texts []string
		for _, e := range list {
			texts = append(texts, e.Text)
		}
		return nil, bad("Плагин «" + v.Manifest.Name + "» требует настройки: " + strings.Join(texts, "; ") + ". Параметры задаются в карточке плагина")
	}
	return set, err
}

// open says why a plugin takes no new work.
func (p *Plugin) open() error {
	switch {
	case p.Removed > 0:
		return bad("Плагин «" + p.title() + "» удалён")
	case p.Disabled:
		return bad("Плагин «" + p.title() + "» выключен. Новые запуски его инструментов запрещены")
	}
	return nil
}

// pluginRepeat checks a task that is to run once more: a copy of it does not
// pass through its template. Called with q locked.
func (q *queue) pluginRepeat(j Job) error {
	if j.Plugin == nil {
		return nil
	}
	p := q.plugin(j.Plugin.ID)
	if p == nil {
		return bad("Плагин этой задачи удалён, повторный запуск невозможен")
	}
	if err := p.open(); err != nil {
		return err
	}
	// The task of a stage of the plugin's own chain runs a tool the user may
	// have no right to by itself: the chain is what counts.
	_, tool, _ := splitToolID(j.Template)
	if c := q.chain(j.Chain); c != nil && pluginOf(c.Template) == p.ID {
		_, tool, _ = splitToolID(c.Template)
	}
	if !q.pluginRight(p, j.Owner, "run", tool) {
		return bad("Инструмент плагина «" + p.title() + "» недоступен владельцу задачи")
	}
	return nil
}

// pluginChainOpen checks the plugins of a chain whose stages are started
// anew by hand. Called with q locked.
func (q *queue) pluginChainOpen(c *ChainRun, spec Spec) error {
	// The one who asks must still be allowed to start the chain itself, as for
	// a new run. Inside a chain of the plugin its tools need no right of their
	// own; in other chains the rights are those the chain runs with.
	root := pluginOf(c.Template)
	type use struct{ id, user string }
	uses := []use{{c.Template, c.Owner}}
	for _, s := range spec.Stages {
		if p := pluginOf(s.Template); p != "" && p == root {
			uses = append(uses, use{s.Template, pluginAuthor(p)})
		} else {
			uses = append(uses, use{s.Template, c.runsAs()})
		}
	}
	for _, x := range uses {
		if name, tool, ok := splitToolID(x.id); ok {
			p := q.plugin(name)
			if p == nil {
				return bad("Плагин этой цепочки удалён, повторный запуск невозможен")
			}
			if err := p.open(); err != nil {
				return err
			}
			if !q.pluginRight(p, x.user, "run", tool) {
				return bad("Инструмент плагина «" + p.title() + "» недоступен владельцу цепочки")
			}
		}
	}
	return nil
}

/* What is kept */

// pluginModules names the programs of all versions.
func (q *queue) pluginModules(f func(p *Plugin, v *PluginVersion, module string)) {
	for i := range q.Plugins {
		p := &q.Plugins[i]
		for k := range p.Versions {
			v := &p.Versions[k]
			f(p, v, v.Hash)
			for _, t := range v.Tools {
				if t.Module != "" {
					f(p, v, t.Module)
				}
			}
		}
	}
}

// pluginNeeds are the versions something still refers to: chains, tasks that
// have not ended, and launches of rules and schedules that name a version.
// Called with q locked.
func (q *queue) pluginNeeds(id string) (versions map[int]bool, active int) {
	versions = map[int]bool{}
	for _, c := range q.Chains {
		used := false
		if pluginOf(c.Template) == id {
			versions[c.Version], used = true, true
		}
		if len(c.Pins) > 0 || used {
			if _, spec, err := q.chainSpec(&c); err == nil {
				for _, s := range spec.Stages {
					if pluginOf(s.Template) == id {
						versions[max(s.Version, c.Pins[s.ID])], used = true, true
					}
				}
			}
		}
		if used && c.State == "running" {
			active++
		}
	}
	for _, i := range q.index().pending {
		if j := &q.Jobs[i]; j.Plugin != nil && j.Plugin.ID == id {
			versions[j.Plugin.N] = true
			if j.Parent == "" && j.Chain == "" {
				active++
			}
		}
	}
	later := func(x *Launch) {
		if x != nil && x.Version > 0 && pluginOf(x.Template) == id {
			versions[x.Version] = true
		}
	}
	for i := range q.Rules {
		later(&q.Rules[i].Launch)
	}
	for _, s := range q.Schedules {
		later(s.Launch)
	}
	return versions, active
}

// prunePlugin lets go of old versions nothing refers to.
func (q *queue) prunePlugin(p *Plugin) {
	need, _ := q.pluginNeeds(p.ID)
	keep := keptPluginVersions
	var out []PluginVersion
	for i := len(p.Versions) - 1; i >= 0; i-- {
		v := p.Versions[i]
		if v.N == p.Current && p.Removed == 0 || need[v.N] || keep > 0 && p.Removed == 0 && !v.Dev {
			if out = append(out, v); !v.Dev {
				keep--
			}
		}
	}
	slices.Reverse(out)
	p.Versions = out
}

// pluginUse is something that starts tools of a plugin.
type pluginUse struct{ Kind, ID, Name string }

// pluginUses lists rules, schedules and saved chains that name tools of a
// plugin. Called with q locked.
func (q *queue) pluginUses(id string) []pluginUse {
	out := []pluginUse{}
	names := func(text string) bool { return strings.Contains(text, id+":") }
	for _, r := range q.Rules {
		if pluginOf(r.Launch.Template) == id || names(r.Launch.Text) {
			out = append(out, pluginUse{"rule", r.ID, r.Name})
		}
	}
	for _, s := range q.Schedules {
		use := s.Launch != nil && (pluginOf(s.Launch.Template) == id || names(s.Launch.Text))
		name := ""
		if s.Launch != nil {
			name = s.Launch.Name
		}
		for _, x := range s.jobs() {
			if j, ok := q.find(x); ok && j.Plugin != nil && j.Plugin.ID == id {
				use, name = true, j.Name
			}
		}
		if use {
			out = append(out, pluginUse{"schedule", s.ID, name})
		}
	}
	for _, t := range q.Templates {
		if names(t.Versions[len(t.Versions)-1].Text) {
			out = append(out, pluginUse{"template", t.ID, t.Name})
		}
	}
	for _, c := range q.Chains {
		if c.State == "running" && (pluginOf(c.Template) == id || names(c.Text)) {
			out = append(out, pluginUse{"chain", c.ID, c.Name})
		}
	}
	for _, i := range q.index().tops {
		if j := &q.Jobs[i]; j.State == "pending" && j.Chain == "" && j.Plugin != nil && j.Plugin.ID == id {
			out = append(out, pluginUse{"task", j.ID, j.Name})
		}
	}
	return out
}

/* Packages on the disk of Main */

func (q *queue) pluginCache(hash string) string { return q.file + ".plugin-" + hash + ".zip" }

// pluginZip opens the package of a version. Main keeps a copy at hand for
// pages; it is made again from the storage and checked when it is gone.
func (q *queue) pluginZip(hash string) (*pluginPackage, error) {
	p := &pluginPackage{file: q.pluginCache(hash), hash: hash}
	if p.open() == nil {
		return p, nil
	}
	defer lockEntry("plugin-zip-" + hash)()
	if p.open() == nil {
		return p, nil
	}
	rd, _, err := q.openModule(hash)
	if err != nil {
		return nil, bad("Пакет плагина недоступен: " + err.Error() + ". Подключите устройство хранения или переустановите плагин")
	}
	defer rd.Close()
	tmp, sum, _, err := saveStream(p.file, rd)
	if err != nil {
		return nil, err
	}
	if sum != hash {
		os.Remove(tmp)
		return nil, bad("Пакет плагина повреждён. Переустановите плагин")
	}
	if err := renameFile(tmp, p.file); err != nil {
		os.Remove(tmp)
		return nil, err
	}
	return p, p.open()
}

// tidyPlugins removes copies and previews nobody needs. Called without the
// lock.
func (q *queue) tidyPlugins(now time.Time) {
	q.staged.Range(func(k, v any) bool {
		if s := v.(*stagedPlugin); now.Sub(s.at) > stageKeep {
			q.unstage(k.(string))
		}
		return true
	})
	used := map[string]bool{}
	q.Lock()
	for i := range q.Plugins {
		if v := q.Plugins[i].version(0); v != nil && q.Plugins[i].Removed == 0 {
			used[q.pluginCache(v.Hash)] = true
		}
	}
	// A plugin that was removed leaves when its last work ends.
	for _, p := range slices.Clone(q.Plugins) {
		if p.Removed == 0 {
			continue
		}
		if need, _ := q.pluginNeeds(p.ID); len(need) < len(p.Versions) {
			q.logErr(q.updatePlugin(p.ID, q.prunePlugin))
		}
	}
	q.tidyToolOrders()
	q.Unlock()
	list, _ := filepath.Glob(q.file + ".plugin-*")
	for _, name := range list {
		if info, err := os.Stat(name); err == nil && !used[name] && now.Sub(info.ModTime()) > 24*time.Hour {
			os.Remove(name)
		}
	}
	q.dropUISessions(now)
}

/* Preview and installation */

// stagedPlugin is a checked package waiting for a consent.
type stagedPlugin struct {
	pkg    *pluginPackage
	source PluginSource
	user   string
	at     time.Time
	mu     sync.Mutex
}

type pluginRequest struct {
	Source *PluginSource `json:",omitempty"`
	Module string        `json:",omitempty"` // an uploaded archive
	Token  string        `json:",omitempty"`
	// Hash and Permissions are what the person has seen and agreed to.
	Hash        string   `json:",omitempty"`
	Permissions []string `json:",omitempty"`
	// OtherSource: the plugin may come from another place than before.
	OtherSource bool `json:",omitempty"`
	Access      map[string][]string
	Settings    map[string]any `json:",omitempty"`
	AutoCheck   *bool          `json:",omitempty"`
	AutoUpdate  *bool          `json:",omitempty"`
	Previews    *bool          `json:",omitempty"`
	Data        bool           `json:",omitempty"` // with what pages have kept
	Tool        string         `json:",omitempty"`
	Device      string         `json:",omitempty"`
	File        string         `json:",omitempty"`
	// Changed are single rights given (true) or taken; the others stay.
	Changed map[string]map[string]bool
	// Dev marks a version its author is still working on.
	Dev bool `json:",omitempty"`
	// Merge keeps settings that are not named.
	Merge bool `json:",omitempty"`
	auto  *autoInstall
	uiRequest
}

// autoInstall is what an automatic update was decided upon.
type autoInstall struct {
	current   int
	source    PluginSource
	available PluginRelease
}

// errOvertaken: a person has decided otherwise while the package was loading.
var errOvertaken = bad("Состояние плагина изменилось во время загрузки")

func (a *autoInstall) still(p *Plugin) bool {
	return p != nil && p.Removed == 0 && !p.Disabled && p.AutoUpdate && p.Current == a.current && p.Source == a.source &&
		p.Available != nil && p.Available.RefKind == a.available.RefKind && p.Available.Ref == a.available.Ref && p.Available.SHA == a.available.SHA
}

type pluginChange struct {
	From        string   `json:",omitempty"`
	Permissions []string `json:",omitempty"` // new ones
	Added       []string `json:",omitempty"`
	Removed     []string `json:",omitempty"`
	Changed     []string `json:",omitempty"`
	Tools       []string `json:",omitempty"` // tools that are gone
	Manifest    []string `json:",omitempty"` // changed lines
}

// pluginPreview is what a person decides about.
type pluginPreview struct {
	Token, Hash string
	Source      PluginSource
	pluginFacts
	Size     int64
	Files    int
	Problem  string   `json:",omitempty"` // it cannot be installed
	Warnings []string `json:",omitempty"`
	// State: new, update, older or same.
	State       string
	OtherSource string        `json:",omitempty"` // where the installed one is from
	Change      *pluginChange `json:",omitempty"`
}

// pluginFacts describe a version to people.
type pluginFacts struct {
	Manifest PluginManifest
	Icon     string             `json:",omitempty"`
	Tools    []pluginToolView   `json:",omitempty"`
	Needs    []pluginDependView `json:",omitempty"`
	Images   []string           `json:",omitempty"`
	Packages []string           `json:",omitempty"`
	Setup    []string           `json:",omitempty"`
	Readme   string             `json:",omitempty"`
}

type pluginToolView struct {
	ID, Tool, Name string
	Description    string      `json:",omitempty"`
	Category       string      `json:",omitempty"`
	Icon           string      `json:",omitempty"`
	Kind           string      // task or chain
	Isolation      string      // wasm, container, native, builtin or profile
	Inputs         string      `json:",omitempty"`
	Outputs        string      `json:",omitempty"`
	Hidden         bool        `json:",omitempty"`
	Params         []Param     `json:",omitempty"`
	Menu           *PluginMenu `json:",omitempty"`
	MenuParam      string      `json:",omitempty"`
	Resources      []string    `json:",omitempty"`
	May            bool
}

type pluginDependView struct {
	Tool, Want string
	Title      string   `json:",omitempty"`
	Homepage   string   `json:",omitempty"`
	License    string   `json:",omitempty"`
	Platforms  []string `json:",omitempty"`
	Known      bool     `json:",omitempty"`
	// Optional: the plugin works without it, except for Purpose. Hint is how
	// to install it by hand, by system.
	Optional bool              `json:",omitempty"`
	Purpose  string            `json:",omitempty"`
	Hint     map[string]string `json:",omitempty"`
	// Install lists platforms it can be prepared for.
	Install map[string]ToolInstall `json:",omitempty"`
	// Have and Lack are devices with and without it.
	Have map[string]string `json:",omitempty"`
	Lack map[string]string `json:",omitempty"`
	// Orders are devices told to prepare it, with their answers.
	Orders map[string]string `json:",omitempty"`
	// Choices are the files for each device, the best one first.
	Choices map[string][]ToolInstall `json:",omitempty"`
}

func factsOf(m PluginManifest, tools []pluginTool, icon string) pluginFacts {
	f := pluginFacts{Manifest: m, Icon: icon}
	want := map[string][]string{}
	for _, t := range m.Tools {
		i := slices.IndexFunc(tools, func(x pluginTool) bool { return x.ID == t.ID })
		if i < 0 {
			continue
		}
		head := templateHead(tools[i].Text)
		v := pluginToolView{ID: pluginToolID(m.ID, t.ID), Tool: t.ID, Name: t.Name, Description: t.Description, Category: t.Category, Icon: t.Icon, Hidden: t.Hidden, Kind: head.kind, Params: head.params, Menu: t.Menu, May: true}
		if head.about != nil {
			v.Inputs, v.Outputs = head.about.Inputs, head.about.Outputs
			v.Category, v.Icon = head.about.Category, head.about.Icon
		}
		if t.Menu != nil {
			v.MenuParam = menuParam(t.Menu, head.params)
		}
		eachTask(tools[i].Text, func(s TaskSpec) {
			p := s.Program
			kind := "builtin"
			switch {
			case p.Image != "":
				kind = "container"
				f.Images = addOnce(f.Images, p.Image)
			case p.Profile != "":
				kind = "profile"
			case p.File == "main.wasm":
				kind = "wasm"
			case p.File != "" || p.Code != "":
				kind = "native"
			}
			if order := []string{"", "builtin", "wasm", "container", "profile", "native"}; slices.Index(order, kind) > slices.Index(order, v.Isolation) {
				v.Isolation = kind
			}
			for _, x := range s.Environment.Packages {
				f.Packages = addOnce(f.Packages, x)
			}
			if x := s.Environment.Setup; x != "" {
				f.Setup = addOnce(f.Setup, x)
			}
			for _, x := range s.Environment.Tools {
				x, _ = toolCondition(x)
				for _, one := range strings.Split(x, "|") {
					if n, _, _, ok := parseTool(one); ok {
						want[n] = addOnce(want[n], strings.TrimSpace(one))
					}
				}
			}
			r := s.Resources
			if r.CPU > 0 {
				v.Resources = addOnce(v.Resources, fmt.Sprintf("%d CPU", r.CPU))
			}
			if r.Memory > 0 {
				v.Resources = addOnce(v.Resources, gibText(r.Memory)+" памяти")
			}
			if r.Disk > 0 {
				v.Resources = addOnce(v.Resources, gibText(r.Disk)+" диска")
			}
			if r.OS != "" {
				v.Resources = addOnce(v.Resources, "ОС "+r.OS)
			}
			if g := r.GPU; g != nil {
				text := "видеокарта"
				if g.Memory > 0 {
					text += " от " + gibText(g.Memory)
				}
				v.Resources = addOnce(v.Resources, text)
			}
		})
		if v.Isolation == "" {
			v.Isolation = "builtin"
		}
		f.Tools = append(f.Tools, v)
	}
	for _, d := range m.Dependencies {
		if want[d.Tool] == nil {
			want[d.Tool] = []string{d.Tool}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		v := pluginDependView{Tool: name, Want: strings.Join(want[name], ", "), Known: knownTool(name)}
		for _, d := range m.Dependencies {
			if d.Tool == name {
				v.Title, v.Homepage, v.License, v.Platforms, v.Install = d.Title, d.Homepage, d.License, d.Platforms, d.Install
				v.Optional, v.Purpose, v.Hint = d.Optional, d.Purpose, d.Hint
			}
		}
		f.Needs = append(f.Needs, v)
	}
	return f
}

func addOnce(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// eachTask visits the tasks of a template as far as they can be read before
// its questions are answered.
func eachTask(text string, f func(TaskSpec)) {
	tree, err := parseDoc([]byte(text))
	if err != nil {
		return
	}
	var s struct {
		one TaskSpec
		err specErrors
	}
	if n := child(tree, "task"); n != nil {
		fillInto(n, &s.one, "task", &s.err)
		f(s.one)
	}
	for _, x := range items(child(tree, "stages")) {
		if n := child(x, "task"); n != nil {
			var t TaskSpec
			fillInto(n, &t, "task", &s.err)
			f(t)
		}
	}
}

// stagePlugin checks an archive on the disk and keeps it for a consent.
func (q *queue) stagePlugin(archive string, src PluginSource, user string) (*stagedPlugin, string, error) {
	n, mine := 0, []string{}
	age := map[string]time.Time{}
	q.staged.Range(func(k, v any) bool {
		if n++; v.(*stagedPlugin).user == user {
			mine, age[k.(string)] = append(mine, k.(string)), v.(*stagedPlugin).at
		}
		return true
	})
	// One person looks at a few at a time: what was left behind makes room.
	slices.SortFunc(mine, func(a, b string) int { return age[a].Compare(age[b]) })
	for i := 0; i < len(mine)-(keptPreviews-1); i++ {
		if q.unstage(mine[i]) {
			n--
		}
	}
	if n >= 50 {
		return nil, "", bad("Слишком много незавершённых установок. Повторите позже")
	}
	token := rand.Text()
	pkg, err := readPlugin(archive, src.Path, src.Kind == "github", q.file+".plugin-stage-"+token)
	if err != nil {
		return nil, "", err
	}
	s := &stagedPlugin{pkg: pkg, source: src, user: user, at: time.Now()}
	q.staged.Store(token, s)
	return s, token, nil
}

// unstage forgets a preview unless it is being installed right now.
func (q *queue) unstage(token string) bool {
	v, ok := q.staged.Load(token)
	if !ok {
		return false
	}
	s := v.(*stagedPlugin)
	if !s.mu.TryLock() {
		return false
	}
	defer s.mu.Unlock()
	if _, ok := q.staged.LoadAndDelete(token); ok {
		s.pkg.drop()
	}
	return true
}

// previewPlugin fetches a package and says what installing it would mean.
// Called without the lock.
func (q *queue) previewPlugin(r pluginRequest, user string) (any, error) {
	s, token, err := q.fetchPlugin(r, user)
	if err != nil {
		return nil, err
	}
	m := s.pkg.m
	out := pluginPreview{Token: token, Hash: s.pkg.hash, Source: s.source, pluginFacts: factsOf(m, s.pkg.tools, s.pkg.icon), Size: s.pkg.size, Files: s.pkg.files, Problem: m.fitsOrbita(), Warnings: s.pkg.warn, State: "new"}
	out.Readme = s.pkg.readme
	for _, w := range pluginRisks(out.pluginFacts) {
		out.Warnings = append(out.Warnings, w)
	}
	q.Lock()
	q.fillNeeds(&out.pluginFacts, "")
	old := q.plugin(m.ID)
	var cur *PluginVersion
	from := PluginSource{}
	if old != nil && old.Removed == 0 {
		if v := old.version(0); v != nil {
			c := *v
			cur, from = &c, old.Source
		}
	}
	q.Unlock()
	if cur == nil {
		return out, nil
	}
	a, _ := parseSemver(m.Version)
	b, _ := parseSemver(cur.Manifest.Version)
	switch c := a.compare(b); {
	case cur.Hash == s.pkg.hash:
		out.State = "same"
	case c < 0:
		out.State = "older"
	default:
		out.State = "update"
		if c == 0 {
			out.Warnings = append(out.Warnings, "Содержимое пакета изменено без изменения номера версии.")
		}
	}
	if !from.same(s.source) {
		out.OtherSource = from.title()
	}
	ch := &pluginChange{From: cur.Manifest.Version}
	for _, p := range m.Permissions {
		if !cur.Manifest.allows(p) {
			ch.Permissions = append(ch.Permissions, p)
		}
	}
	for _, t := range cur.Manifest.Tools {
		if !slices.ContainsFunc(m.Tools, func(x PluginTool) bool { return x.ID == t.ID }) {
			ch.Tools = append(ch.Tools, t.Name)
		}
	}
	if was, err := q.pluginZip(cur.Hash); err == nil {
		defer was.close()
		ch.compare(was, s.pkg)
	}
	out.Change = ch
	return out, nil
}

func (c *pluginChange) compare(was, now *pluginPackage) {
	for name, f := range now.byName {
		if o := was.byName[name]; o == nil {
			c.Added = append(c.Added, name)
		} else if o.CRC32 != f.CRC32 || o.UncompressedSize64 != f.UncompressedSize64 {
			c.Changed = append(c.Changed, name)
		}
	}
	for name := range was.byName {
		if now.byName[name] == nil {
			c.Removed = append(c.Removed, name)
		}
	}
	for _, l := range []*[]string{&c.Added, &c.Changed, &c.Removed} {
		slices.Sort(*l)
		if len(*l) > 200 {
			*l = append((*l)[:200], "…")
		}
	}
	a, e1 := was.read(pluginFile, maxSpec)
	b, e2 := now.read(pluginFile, maxSpec)
	if e1 == nil && e2 == nil {
		for _, line := range textDiff(string(a), string(b)) {
			if line[0] != ' ' && len(c.Manifest) < 200 {
				c.Manifest = append(c.Manifest, line)
			}
		}
	}
}

// pluginRisks tells what no permission can bound.
func pluginRisks(f pluginFacts) (out []string) {
	if slices.ContainsFunc(f.Tools, func(t pluginToolView) bool { return t.Isolation == "native" }) {
		out = append(out, "Программы плагина выполняются без изоляции, с правами агента и только на доверенных устройствах. Установка допустима при доверии к разработчику.")
	}
	if len(f.Packages) > 0 {
		out = append(out, "Пакеты Python загружаются из PyPI; версии их зависимостей не закреплены.")
	}
	return out
}

func (s PluginSource) same(o PluginSource) bool {
	if s.Kind != o.Kind {
		return false
	}
	return s.Kind == "zip" || s.RepoID == o.RepoID && s.Path == o.Path
}

func (s PluginSource) title() string {
	if s.Kind == "github" {
		return strings.TrimSuffix("github.com/"+s.Repo+"/"+s.Path, "/")
	}
	return "архив " + s.File
}

// installPlugin installs or updates to exactly what was shown. The package
// goes to the storage first; the plugin appears, or changes its version, in
// one save. A failure leaves everything as it was. Called without the lock.
func (q *queue) installPlugin(r pluginRequest, user, author string) (any, error) {
	v, ok := q.staged.Load(r.Token)
	if !ok {
		// The answer to an earlier try may have been lost.
		q.Lock()
		defer q.Unlock()
		for _, p := range q.Plugins {
			for _, x := range p.Versions {
				if r.Token != "" && x.Token == r.Token && p.Removed == 0 {
					return map[string]any{"ID": p.ID, "Version": x.Manifest.Version, "N": x.N, "Repeated": true}, nil
				}
			}
		}
		return nil, bad("Срок предварительной проверки истёк. Требуется повторная проверка пакета")
	}
	s := v.(*stagedPlugin)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, still := q.staged.Load(r.Token); !still { // the same click twice
		s.mu.Unlock()
		defer s.mu.Lock()
		return q.installPlugin(r, user, author)
	}
	if s.user != user {
		return nil, bad("Предварительный просмотр открыт другим пользователем")
	}
	m := s.pkg.m
	if r.Hash != s.pkg.hash {
		return nil, bad("Подтверждено другое содержимое пакета. Требуется повторная проверка")
	}
	if why := m.fitsOrbita(); why != "" {
		return nil, bad("Плагин несовместим: " + why)
	}
	var lacking []string
	for _, p := range m.Permissions {
		if !slices.Contains(r.Permissions, p) {
			lacking = append(lacking, p)
		}
	}
	if len(lacking) > 0 {
		return nil, badAt("Permissions", "Подтвердите разрешения плагина: "+strings.Join(lacking, ", "))
	}
	defer lockEntry("plugin-op-" + m.ID)()
	check := func() error {
		old := q.plugin(m.ID)
		if r.auto != nil && !r.auto.still(old) {
			return errOvertaken
		}
		if old == nil {
			if len(q.Plugins) >= maxPlugins {
				return bad(fmt.Sprintf("Установлено наибольшее число плагинов: %d", maxPlugins))
			}
			return nil
		}
		if old.Removed == 0 && !old.Source.same(s.source) && !r.OtherSource {
			return badAt("OtherSource", "Плагин "+m.ID+" установлен из другого источника: "+old.Source.title()+". Требуется подтверждение смены источника")
		}
		return nil
	}
	q.Lock()
	err := check()
	q.Unlock()
	if err != nil {
		return nil, err
	}
	if err := q.keepPlugin(s.pkg); err != nil {
		return nil, err
	}
	now := time.Now()
	q.Lock()
	defer q.Unlock()
	if err := check(); err != nil {
		return nil, err
	}
	db := q.database
	db.Plugins = slices.Clone(q.Plugins)
	i := slices.IndexFunc(db.Plugins, func(p Plugin) bool { return p.ID == m.ID })
	what := "update"
	if i < 0 {
		what = "install"
		db.Plugins = append(db.Plugins, Plugin{ID: m.ID, Created: now.Unix(), Last: q.PluginNumbers[m.ID], AutoCheck: s.source.Kind == "github"})
		i = len(db.Plugins) - 1
	}
	p := db.Plugins[i]
	p.Versions, p.Log = slices.Clone(p.Versions), slices.Clone(p.Log)
	if p.Removed > 0 {
		// Rights are given anew: whoever removed the plugin took them away.
		what, p.Removed, p.Disabled, p.Access, p.AutoUpdate = "install", 0, false, nil, false
	}
	if !p.Source.same(s.source) {
		p.Given = nil // they trusted another author
	}
	from := ""
	if cur := p.version(0); cur != nil {
		from = cur.Manifest.Version
	}
	next := PluginVersion{Hash: s.pkg.hash, Source: s.source, Manifest: m, Tools: s.pkg.tools, Icon: s.pkg.icon, Size: s.pkg.size, Files: s.pkg.files, Installed: now.Unix(), InstalledBy: author, Token: r.Token, Dev: r.Dev}
	if k := slices.IndexFunc(p.Versions, func(v PluginVersion) bool { return v.Hash == next.Hash }); k >= 0 {
		next.N, p.Versions[k] = p.Versions[k].N, next // the very same content: its tasks stay with it
		p.Versions[k].N = next.N
		if next.N == p.Current && what == "update" {
			what = "reinstall"
		}
	} else {
		p.Last++
		next.N = p.Last
		p.Versions = append(p.Versions, next)
	}
	p.Current, p.Source, p.Updated, p.Available, p.CheckError = next.N, s.source, now.Unix(), nil, ""
	detail := m.Version
	if from != "" && from != m.Version {
		detail = from + " → " + m.Version
	}
	p.Log = append(p.Log, pluginEvent{At: now.Unix(), What: what, By: author, Detail: detail + ", " + s.source.title() + ", SHA-256 " + next.Hash[:12]})
	if n := len(p.Log); n > maxPluginLog {
		p.Log = p.Log[n-maxPluginLog:]
	}
	q.prunePlugin(&p)
	db.Plugins[i] = p
	if err := q.save(db); err != nil {
		return nil, err
	}
	q.closeUISessions(m.ID)
	// The checked copy becomes the one pages are served from.
	s.pkg.close()
	os.Rename(s.pkg.file, q.pluginCache(next.Hash))
	q.staged.Delete(r.Token)
	removeFile(s.pkg.file)
	return map[string]any{"ID": m.ID, "Version": m.Version, "N": next.N, "Updated": what != "install"}, nil
}

// keepPlugin puts the programs of a package into the storage.
func (q *queue) keepPlugin(p *pluginPackage) error {
	hold := func(d, want, file string) error {
		if d != want {
			return bad("Контрольная сумма пакета не совпадает")
		}
		q.Lock()
		defer q.Unlock()
		return q.holdModule(d, "", file, time.Now()) // until the plugin names it
	}
	d, _, err := q.keepFile(p.file, "", maxPluginSize>>20*2)
	if err != nil {
		return err
	}
	if err := hold(d, p.hash, "plugin.zip"); err != nil {
		return err
	}
	for _, t := range p.tools {
		if t.wasm == "" {
			continue
		}
		r, err := p.byName[t.wasm].Open()
		if err != nil {
			return err
		}
		d, _, err := q.putBlob(r, "", maxPluginSize)
		r.Close()
		if err != nil {
			return err
		}
		if err := hold(d, t.Module, "main.wasm"); err != nil {
			return err
		}
	}
	return nil
}

// checkPluginSum reads the package from the storage and compares its digest.
func (q *queue) checkPluginSum(hash string) error {
	rd, _, err := q.openModule(hash)
	if err != nil {
		return err
	}
	defer rd.Close()
	d, err := digestStream(rd)
	if err == nil && d != hash {
		err = bad("контрольная сумма не совпадает")
	}
	return err
}

/* Actions */

// pluginAction serves the plugin-* actions of POST /work. t is nil for the
// administrator. Called without the lock.
func (q *queue) pluginAction(a workRequest, t *Tenant) (any, error) {
	user, author := "", "Администратор"
	if t != nil {
		user, author = t.ID, t.Name
	}
	r := pluginRequest{}
	if a.Plugin != nil {
		r = *a.Plugin
	}
	now := time.Now()
	if strings.HasPrefix(a.Action, "plugin-ui-") {
		return q.uiAction(a.Action, a.ID, r, user, now)
	}
	if a.Action == "plugins" {
		q.Lock()
		defer q.Unlock()
		return q.pluginViews(user), nil
	}
	// Everything but looking and settings needs the right to manage.
	right := map[string]string{"plugin": "view", "plugin-file": "view", "plugin-settings": "configure", "plugin-given": "view", "plugin-forget": "view"}[a.Action]
	if right == "" {
		right = "manage"
	}
	if a.Action == "plugin-settings" && (r.AutoCheck != nil || r.AutoUpdate != nil || r.Previews != nil) {
		right = "manage"
	}
	q.Lock()
	var p Plugin
	found := q.plugin(a.ID)
	allowed := user == "" || q.permsOf(t).may(permPluginsManage)
	if found != nil {
		p = *found
		allowed = q.pluginRight(found, user, right, "")
	}
	q.Unlock()
	if !allowed {
		if found == nil {
			return nil, errNoPlugin
		}
		return nil, errNoPerm
	}
	switch a.Action {
	case "plugin-preview":
		return q.previewPlugin(r, user)
	case "plugin-install":
		return q.installPlugin(r, user, author)
	case "plugin-cancel":
		if v, ok := q.staged.Load(r.Token); ok && v.(*stagedPlugin).user == user {
			q.unstage(r.Token)
		}
		return true, nil
	case "plugin-refs":
		return q.pluginRefs(r, user)
	}
	if found == nil || p.Removed > 0 && a.Action != "plugin" && a.Action != "plugin-purge" {
		return nil, errNoPlugin
	}
	switch a.Action {
	case "plugin":
		q.Lock()
		defer q.Unlock()
		return q.pluginDetail(a.ID, user)
	case "plugin-given": // everybody sees and takes back their own
		q.Lock()
		defer q.Unlock()
		return q.givenFiles(q.plugin(a.ID), user), nil
	case "plugin-forget":
		q.Lock()
		defer q.Unlock()
		if err := q.forgetGiven(a.ID, user, r.Files); err != nil {
			return nil, err
		}
		q.pages.Lock()
		defer q.pages.Unlock()
		q.pages.list = slices.DeleteFunc(q.pages.list, func(s *uiSession) bool { return s.plugin == a.ID && s.user == user })
		return true, nil
	case "plugin-file":
		v := p.version(a.Version)
		if v == nil {
			return nil, bad("Такой версии нет")
		}
		z, err := q.pluginZip(v.Hash)
		if err != nil {
			return nil, err
		}
		defer z.close()
		if !strings.HasPrefix(strings.ToLower(r.File), "readme") && !strings.HasPrefix(strings.ToLower(r.File), "license") {
			q.Lock()
			may := q.pluginRight(&p, user, "manage", "")
			q.Unlock()
			if !may {
				return nil, errNoPerm // the source is for those who answer for it
			}
		}
		b, err := z.read(r.File, 1<<20)
		if err != nil {
			return nil, err
		}
		if looksBinary(b) {
			return nil, bad("Файл не является текстом")
		}
		return map[string]string{"Text": strings.ToValidUTF8(string(b), "?")}, nil
	case "plugin-check":
		return q.checkPluginSource(p.ID)
	case "plugin-verify":
		v := p.version(a.Version)
		if v == nil {
			return nil, bad("Такой версии нет")
		}
		err := q.checkPluginSum(v.Hash)
		for _, t := range v.Tools {
			if err == nil && t.Module != "" {
				err = q.checkPluginSum(t.Module)
			}
		}
		out := map[string]any{"OK": err == nil, "Hash": v.Hash}
		if err != nil {
			out["Error"] = err.Error()
		}
		return out, nil
	case "plugin-reinstall":
		return q.reinstallPlugin(p, user, author)
	}
	defer lockEntry("plugin-op-" + p.ID)()
	q.Lock()
	defer q.Unlock()
	if found = q.plugin(a.ID); found == nil {
		return nil, errNoPlugin
	}
	p = *found
	note := func(p *Plugin, what, detail string) {
		p.Log = append(p.Log, pluginEvent{At: now.Unix(), What: what, By: author, Detail: detail})
	}
	switch a.Action {
	case "plugin-uses":
		_, active := q.pluginNeeds(p.ID)
		return map[string]any{"Uses": q.pluginUses(p.ID), "Active": active}, nil
	case "plugin-enable", "plugin-disable":
		off := a.Action == "plugin-disable"
		if p.Disabled == off {
			return true, nil
		}
		if err := q.updatePlugin(p.ID, func(p *Plugin) {
			p.Disabled, p.Updated = off, now.Unix()
			note(p, map[bool]string{true: "disable", false: "enable"}[off], "")
		}); err != nil {
			return nil, err
		}
		if off {
			q.closeUISessions(p.ID)
		}
		return true, nil
	case "plugin-rollback":
		v := p.version(a.Version)
		if v == nil || a.Version == 0 {
			return nil, bad("Такой версии нет")
		}
		if v.N == p.Current {
			return true, nil
		}
		if why := v.Manifest.fitsOrbita(); why != "" {
			return nil, bad("Версия несовместима: " + why)
		}
		if !q.hasModule(v.Hash) {
			return nil, bad("Пакет этой версии больше не хранится")
		}
		from := p.version(0)
		if err := q.updatePlugin(p.ID, func(p *Plugin) {
			// The next check offers the newer version again; it is not
			// installed by itself, or the return would last a few hours.
			p.Current, p.Source, p.Updated, p.AutoUpdate, p.Available = v.N, v.Source, now.Unix(), false, nil
			note(p, "rollback", from.Manifest.Version+" → "+v.Manifest.Version)
		}); err != nil {
			return nil, err
		}
		q.closeUISessions(p.ID)
		return map[string]any{"ID": p.ID, "Version": v.Manifest.Version, "N": v.N}, nil
	case "plugin-access":
		if r.Access == nil && r.Changed == nil { // not the same as nobody
			return nil, badAt("Access", "Укажите права: Access — весь список, Changed — изменения")
		}
		access := map[string][]string{}
		if r.Changed != nil {
			// Whoever changes a few boxes knows nothing of the rest, and another
			// may be changing it: only the named rights move.
			r.Access = map[string][]string{}
			for who, have := range p.Access {
				r.Access[who] = slices.Clone(have)
			}
			for who, rights := range r.Changed {
				for x, on := range rights {
					r.Access[who] = slices.DeleteFunc(r.Access[who], func(y string) bool { return y == x })
					if on {
						r.Access[who] = append(r.Access[who], x)
					}
				}
			}
			for who := range r.Access { // people who are gone
				if who != "*" && q.tenant(who) == nil && r.Changed[who] == nil {
					delete(r.Access, who)
				}
			}
		}
		for who, rights := range r.Access {
			if who != "*" && q.tenant(who) == nil {
				return nil, bad("Пользователь не найден")
			}
			for _, x := range rights {
				tool, one := strings.CutPrefix(x, "run:")
				if !one && !slices.Contains([]string{"view", "run", "configure"}, x) || one && !pluginPart.MatchString(tool) {
					return nil, bad("Права: view, run, run:ИНСТРУМЕНТ, configure")
				}
			}
			if len(rights) > 0 && len(rights) <= 110 {
				access[who] = slices.Compact(slices.Sorted(slices.Values(rights)))
			}
		}
		if maps.EqualFunc(access, p.Access, slices.Equal[[]string]) {
			return true, nil
		}
		if err := q.updatePlugin(p.ID, func(p *Plugin) { p.Access = access; note(p, "access", "") }); err != nil {
			return nil, err
		}
		q.closeUISessions(p.ID)
		return true, nil
	case "plugin-settings":
		v := p.version(0)
		set := maps.Clone(p.Settings)
		if r.Settings != nil {
			if r.Merge {
				old := known(v.Manifest.Settings, p.Settings)
				maps.Copy(old, r.Settings)
				r.Settings = old
			}
			var err error
			if set, err = answers(v.Manifest.Settings, r.Settings); err != nil {
				return nil, err
			}
		}
		return true, q.updatePlugin(p.ID, func(p *Plugin) {
			p.Settings = set
			for _, x := range []struct {
				to  *bool
				set *bool
			}{{&p.AutoCheck, r.AutoCheck}, {&p.AutoUpdate, r.AutoUpdate}, {&p.Previews, r.Previews}} {
				if x.set != nil {
					*x.to = *x.set
				}
			}
			if p.AutoUpdate {
				p.AutoCheck = true
			}
			if r.Previews != nil {
				p.Available = nil
			}
			note(p, "settings", "")
		})
	case "plugin-remove":
		// Work goes on, results and files stay. The record stays too while
		// something needs it, or until its data is cleared.
		if err := q.updatePlugin(p.ID, func(p *Plugin) {
			p.Removed, p.Updated, p.Access, p.AutoUpdate, p.AutoCheck, p.Available = now.Unix(), now.Unix(), nil, false, false, nil
			if r.Data {
				p.Data, p.Settings = nil, nil
			}
			p.Given = nil // whoever installs it again asks anew
			note(p, "remove", p.version(0).Manifest.Version)
			q.prunePlugin(p)
		}); err != nil {
			return nil, err
		}
		q.closeUISessions(p.ID)
		q.tidyToolOrders() // those of accepted work stay until it ends
		if r.Data {
			q.forgetPlugin(p.ID)
		}
		return true, nil
	case "plugin-purge":
		if p.Removed == 0 {
			// Only the data: the plugin goes on.
			return true, q.updatePlugin(p.ID, func(p *Plugin) { p.Data, p.Given = nil, nil; note(p, "purge", "") })
		}
		if err := q.updatePlugin(p.ID, func(p *Plugin) { p.Data, p.Settings = nil, nil }); err != nil {
			return nil, err
		}
		if !q.forgetPlugin(p.ID) {
			return map[string]bool{"Waits": true}, nil
		}
		return true, nil
	case "plugin-tool-install", "plugin-tool-remove":
		return q.orderTool(a.Action, &p, r, author, now)
	}
	return nil, bad("Неизвестное действие")
}

// forgetPlugin deletes the record of a removed plugin unless active work
// needs it. Called with q locked.
func (q *queue) forgetPlugin(id string) bool {
	if _, active := q.pluginNeeds(id); active > 0 {
		return false
	}
	db := q.database
	// Numbers are not given twice: a chain or a schedule that names one of a
	// package that is gone must not get another package.
	if p := q.plugin(id); p != nil {
		db.PluginNumbers = maps.Clone(q.PluginNumbers)
		if db.PluginNumbers == nil {
			db.PluginNumbers = map[string]int{}
		}
		db.PluginNumbers[id] = p.Last
	}
	db.Plugins = slices.DeleteFunc(slices.Clone(q.Plugins), func(p Plugin) bool { return p.ID == id && p.Removed > 0 })
	db.ToolOrders = slices.DeleteFunc(slices.Clone(q.ToolOrders), func(o ToolOrder) bool { return o.Plugin == id })
	q.logErr(q.save(db))
	return true
}

// reinstallPlugin fetches the package of the current version again. The new
// copy must be the very same.
func (q *queue) reinstallPlugin(p Plugin, user, author string) (any, error) {
	v := p.version(0)
	if v.Source.Kind != "github" {
		// The copy of Main will do when only the storage has lost it.
		if z, err := q.pluginZip(v.Hash); err == nil {
			defer z.close()
			if f, err := os.Open(z.file); err == nil {
				d, _ := digestStream(f)
				f.Close()
				if d == v.Hash {
					for _, t := range z.wasmOf(v) {
						z.tools = append(z.tools, t)
					}
					if err := q.keepPlugin(z); err != nil {
						return nil, err
					}
					return map[string]any{"ID": p.ID, "Version": v.Manifest.Version, "N": v.N}, nil
				}
			}
			os.Remove(z.file)
		}
		return nil, bad("Пакет установлен из архива. Для восстановления требуется повторная загрузка того же архива; версия и её задачи сохраняются")
	}
	src := v.Source
	src.RefKind, src.Ref = "commit", v.Source.SHA
	s, token, err := q.fetchPlugin(pluginRequest{Source: &src}, user)
	if err != nil {
		return nil, err
	}
	if s.pkg.hash != v.Hash {
		q.staged.Delete(token)
		s.pkg.drop()
		return nil, bad("Содержимое источника отличается от установленной версии. Требуется обновление с проверкой изменений")
	}
	s.source = v.Source
	return q.installPlugin(pluginRequest{Token: token, Hash: v.Hash, Permissions: v.Manifest.Permissions, OtherSource: true}, user, author)
}

// wasmOf finds the modules of a version in its package.
func (p *pluginPackage) wasmOf(v *PluginVersion) (out []pluginTool) {
	for _, t := range v.Tools {
		if t.Module == "" {
			continue
		}
		for name := range p.byName {
			if strings.HasSuffix(strings.ToLower(name), ".wasm") {
				if d, err := p.digestOf(name); err == nil && d == t.Module {
					t.wasm = name
					out = append(out, t)
					break
				}
			}
		}
	}
	return out
}

/* Views */

type pluginView struct {
	ID, Name, Version string
	Description       string `json:",omitempty"`
	Author, License   string `json:",omitempty"`
	Icon              string `json:",omitempty"`
	Homepage, Docs    string `json:",omitempty"`
	Source            PluginSource
	Disabled          bool           `json:",omitempty"`
	Removed           int64          `json:",omitempty"`
	Problem           string         `json:",omitempty"`
	Setup             string         `json:",omitempty"` // what must be filled in first
	Available         *PluginRelease `json:",omitempty"`
	Tools             []pluginToolView
	Pages             []PluginPage `json:",omitempty"`
	Permissions       []string     `json:",omitempty"`
	Rights            []string
	Updated           int64
}

func (q *queue) viewPlugin(p *Plugin, user string) pluginView {
	out := pluginView{ID: p.ID, Name: p.ID, Disabled: p.Disabled, Removed: p.Removed, Updated: p.Updated, Tools: []pluginToolView{}}
	for _, x := range []string{"view", "run", "configure", "manage"} {
		if q.pluginRight(p, user, x, "") {
			out.Rights = append(out.Rights, x)
		}
	}
	v := p.version(0)
	if v == nil {
		return out
	}
	m := v.Manifest
	out.Name, out.Version, out.Description, out.Author, out.License, out.Icon, out.Homepage, out.Docs = m.Name, m.Version, m.Description, m.Author, m.License, v.Icon, m.Homepage, m.Docs
	out.Problem, out.Pages, out.Permissions = m.fitsOrbita(), m.UI, m.Permissions
	if _, err := p.settingsOf(v); err != nil {
		out.Setup = err.Error()
	}
	if slices.Contains(out.Rights, "manage") {
		out.Source, out.Available = p.Source, p.Available
	} else {
		out.Source.Kind = p.Source.Kind
		if !p.Source.Private {
			out.Source = p.Source
			out.Source.Connection = ""
		}
	}
	for _, t := range factsOf(m, v.Tools, "").Tools {
		if t.May = q.pluginRight(p, user, "run", t.Tool); t.May || q.pluginRight(p, user, "configure", "") {
			out.Tools = append(out.Tools, t)
		}
	}
	return out
}

func (q *queue) pluginViews(user string) []pluginView {
	out := []pluginView{}
	for i := range q.Plugins {
		p := &q.Plugins[i]
		if !q.pluginRight(p, user, "view", "") || p.Removed > 0 && !q.pluginRight(p, user, "manage", "") {
			continue
		}
		v := q.viewPlugin(p, user)
		for i := range v.Tools {
			v.Tools[i].Params = nil // the card asks for them
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// pluginDetail is the card of a plugin. Called with q locked.
func (q *queue) pluginDetail(id, user string) (any, error) {
	p := q.plugin(id)
	if p == nil {
		return nil, errNoPlugin
	}
	type version struct {
		N, Files    int
		Version     string
		Hash        string
		Source      PluginSource
		Installed   int64
		InstalledBy string
		Size        int64
		Current     bool
		Dev         bool `json:",omitempty"`
		Permissions []string
	}
	out := struct {
		pluginView
		Hash     string `json:",omitempty"`
		Size     int64  `json:",omitempty"`
		Files    int    `json:",omitempty"`
		Needs    []pluginDependView
		Images   []string `json:",omitempty"`
		Packages []string `json:",omitempty"`
		Setup    []string `json:",omitempty"`
		Warnings []string `json:",omitempty"`
		Versions []version
		Settings []Param        `json:",omitempty"`
		Values   map[string]any `json:",omitempty"`

		AutoCheck, AutoUpdate, Previews bool
		Checked                         int64  `json:",omitempty"`
		CheckError                      string `json:",omitempty"`

		Access  map[string][]string `json:",omitempty"`
		Log     []pluginEvent       `json:",omitempty"`
		Uses    []pluginUse         `json:",omitempty"`
		HasData bool                `json:",omitempty"`
	}{pluginView: q.viewPlugin(p, user), AutoCheck: p.AutoCheck, AutoUpdate: p.AutoUpdate, Previews: p.Previews}
	manage := q.pluginRight(p, user, "manage", "")
	if v := p.version(0); v != nil {
		f := factsOf(v.Manifest, v.Tools, "")
		q.fillNeeds(&f, p.ID)
		out.Hash, out.Size, out.Files, out.Needs, out.Images, out.Packages, out.Setup, out.Warnings = v.Hash, v.Size, v.Files, f.Needs, f.Images, f.Packages, f.Setup, pluginRisks(f)
		if q.pluginRight(p, user, "configure", "") {
			out.Settings, out.Values = v.Manifest.Settings, p.Settings
		}
	}
	if !manage {
		for i := range out.Needs { // names of devices are not everybody's business
			out.Needs[i].Have, out.Needs[i].Lack, out.Needs[i].Orders, out.Needs[i].Install, out.Needs[i].Choices = nil, nil, nil, nil, nil
		}
		return out, nil
	}
	for i := len(p.Versions) - 1; i >= 0; i-- {
		v := p.Versions[i]
		out.Versions = append(out.Versions, version{N: v.N, Files: v.Files, Version: v.Manifest.Version, Hash: v.Hash, Source: v.Source, Installed: v.Installed, InstalledBy: v.InstalledBy, Size: v.Size, Current: v.N == p.Current, Dev: v.Dev, Permissions: v.Manifest.Permissions})
	}
	out.Checked, out.CheckError, out.Access, out.HasData = p.Checked, p.CheckError, p.Access, len(p.Data) > 0 || len(p.Settings) > 0
	out.Log = slices.Clone(p.Log)
	slices.Reverse(out.Log)
	out.Uses = q.pluginUses(p.ID)
	return out, nil
}

// pluginLink is what the panel needs at hand for its menus.
type pluginLink struct {
	ID, Name string
	Rev      int64
	Tools    []pluginAct `json:",omitempty"`
	Pages    []pluginAct `json:",omitempty"`
}

type pluginAct struct {
	ID, Name  string
	Icon      string      `json:",omitempty"`
	Placement string      `json:",omitempty"`
	Menu      *PluginMenu `json:",omitempty"`
	Param     string      `json:",omitempty"`
}

// pluginLinks are the plugins a user may see. Tools and pages come only with
// the right to run them; without it there is the card. Called with q locked.
func (q *queue) pluginLinks(user string) []pluginLink {
	out := []pluginLink{}
	for i := range q.Plugins {
		p := &q.Plugins[i]
		v := p.version(0)
		if v == nil || p.Removed > 0 || !q.pluginRight(p, user, "view", "") {
			continue
		}
		l := pluginLink{ID: p.ID, Name: v.Manifest.Name, Rev: int64(p.Current)<<32 + p.Updated&0xffffffff}
		if p.open() != nil || v.Manifest.fitsOrbita() != "" || !q.pluginRight(p, user, "run", "") {
			out = append(out, l)
			continue
		}
		for _, t := range v.Manifest.Tools {
			if t.Menu != nil && q.pluginRight(p, user, "run", t.ID) {
				_, x, _ := v.tool(t.ID)
				l.Tools = append(l.Tools, pluginAct{ID: t.ID, Name: t.Name, Icon: t.Icon, Menu: t.Menu, Param: menuParam(t.Menu, templateHead(x.Text).params)})
			}
		}
		for _, u := range v.Manifest.UI {
			l.Pages = append(l.Pages, pluginAct{ID: u.ID, Name: u.Name, Icon: u.Icon, Placement: u.Placement, Menu: u.Menu})
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

/* Updates */

// checkPlugins looks for new versions now and then. Called without the lock.
func (q *queue) checkPlugins(now time.Time) {
	q.Lock()
	var due []string
	for _, p := range q.Plugins {
		if p.AutoCheck && p.Removed == 0 && p.Source.Kind == "github" && now.Unix()-p.Checked > int64(pluginCheckEvery.Seconds()) {
			due = append(due, p.ID)
		}
	}
	q.Unlock()
	if len(due) == 0 || !q.checkingPlugins.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer q.checkingPlugins.Store(false)
		for _, id := range due {
			if _, err := q.checkPluginSource(id); err != nil {
				log.Printf("plugin %s: %v", id, err)
				continue
			}
			q.autoUpdatePlugin(id)
		}
	}()
}

// autoUpdatePlugin installs a found version when the administrator has asked
// for that beforehand. One that wants more than the last consent waits.
func (q *queue) autoUpdatePlugin(id string) {
	q.Lock()
	p := q.plugin(id)
	if p == nil || !p.AutoUpdate || p.Disabled || p.Available == nil || p.Available.Problem != "" || p.Available.Manual != "" || len(p.Available.Permissions) > 0 {
		q.Unlock()
		return
	}
	src, have, previews := p.Source, p.version(0).Manifest, p.Previews
	auto := &autoInstall{p.Current, p.Source, *p.Available}
	src.RefKind, src.Ref, src.SHA = p.Available.RefKind, p.Available.Ref, ""
	q.Unlock()
	fail := func(err error) {
		q.Lock()
		defer q.Unlock()
		if !auto.still(q.plugin(id)) {
			return // nobody waits for this version any more
		}
		q.logErr(q.updatePlugin(id, func(p *Plugin) {
			p.Log = append(p.Log, pluginEvent{At: time.Now().Unix(), What: "update", By: "Автообновление", Error: clipName(err.Error(), 500)})
		}))
	}
	s, token, err := q.fetchPlugin(pluginRequest{Source: &src}, "")
	if err != nil {
		fail(err)
		return
	}
	drop := func(why string) {
		q.staged.Delete(token)
		s.pkg.drop()
		fail(bad(why))
	}
	for _, x := range s.pkg.m.Permissions {
		if !have.allows(x) {
			drop("Новая версия требует дополнительных разрешений: подтвердите обновление")
			return
		}
	}
	if s.pkg.m.ID != id {
		drop("В источнике размещён другой плагин: " + s.pkg.m.ID)
		return
	}
	// What the package itself says counts, not the name of the tag.
	if why := versionDoubt(auto.available, s.pkg.m.Version, have.Version, previews); why != "" {
		drop("Требуется подтверждение: " + why)
		return
	}
	if _, err := q.installPlugin(pluginRequest{Token: token, Hash: s.pkg.hash, Permissions: s.pkg.m.Permissions, auto: auto}, "", "Автообновление"); err != nil {
		drop(err.Error())
		return
	}
	q.writeAudit(auditEntry{Time: time.Now().Unix(), Action: "work-plugin-install", Target: id, Name: s.pkg.m.Version, Detail: "автообновление"})
}

func digestStream(r io.Reader) (string, error) {
	h := sha256.New()
	_, err := io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), err
}

// seesPlugins: a user without computing may still have a card to look after.
func (q *queue) seesPlugins(user string) bool {
	q.Lock()
	defer q.Unlock()
	return slices.ContainsFunc(q.Plugins, func(p Plugin) bool { return p.Removed == 0 && q.pluginRight(&p, user, "view", "") })
}
