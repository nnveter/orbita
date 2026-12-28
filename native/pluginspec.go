package main

// The format of a plugin: a folder or an archive with plugin.yaml, templates
// of tasks in the usual format, scripts and pages. This file reads a package
// from somebody else's archive: nothing of it is run, nothing leaves its
// folder, and everything wrong is named before the plugin is registered.
//
// What is kept is not the archive itself but a copy made here: the same files
// in order, stored without compression. So one digest stands for the code,
// the pages, the dependencies and the permissions, whoever packed them.

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	pluginAPI  = 1
	pluginFile = "plugin.yaml"

	maxPluginZip   = 64 << 20
	maxPluginSize  = 256 << 20
	maxPluginFiles = 5000
	maxPluginDepth = 16
	maxPluginText  = 2 << 20 // all templates of a version
	maxPluginIcon  = 64 << 10
	// A repository may hold more than the plugin in one of its folders.
	maxArchiveFiles = 50_000
)

// PluginManifest is plugin.yaml.
type PluginManifest struct {
	API          int            `json:"plugin_api"`
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Version      string         `json:"version"`
	Description  string         `json:"description,omitempty"`
	Author       string         `json:"author,omitempty"`
	License      string         `json:"license,omitempty"`
	Icon         string         `json:"icon,omitempty"`
	Homepage     string         `json:"homepage,omitempty"`
	Docs         string         `json:"docs,omitempty"`
	Requires     PluginRequires `json:"requires,omitzero"`
	Tools        []PluginTool   `json:"tools,omitempty"`
	UI           []PluginPage   `json:"ui,omitempty"`
	Permissions  []string       `json:"permissions,omitempty"`
	Dependencies []PluginDepend `json:"dependencies,omitempty"`
	Settings     []Param        `json:"settings,omitempty"`
}

type PluginRequires struct {
	Orbita string `json:"orbita,omitempty"`
}

// PluginTool is a template of the package that people run.
type PluginTool struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	Category    string      `json:"category,omitempty"`
	Icon        string      `json:"icon,omitempty"`
	Template    string      `json:"template"`
	Menu        *PluginMenu `json:"menu,omitempty"`
	// Hidden tools are run by pages and chains of the plugin only.
	Hidden bool `json:"hidden,omitempty"`
}

// PluginMenu puts an action into the menu of files and folders.
type PluginMenu struct {
	Title   string   `json:"title,omitempty"`
	Files   []string `json:"files,omitempty"` // extensions, "*" for any
	Folders bool     `json:"folders,omitempty"`
	// Param of the tool that takes the chosen file.
	Param string `json:"param,omitempty"`
}

// PluginPage is a page of the plugin, shown in a frame of its own.
type PluginPage struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Entry     string      `json:"entry"`
	Placement string      `json:"placement,omitempty"` // plugin-page, nav or dialog
	Icon      string      `json:"icon,omitempty"`
	Menu      *PluginMenu `json:"menu,omitempty"`
}

// PluginDepend is a program the tools need on a device.
type PluginDepend struct {
	Tool     string `json:"tool"`
	Title    string `json:"title,omitempty"`
	Homepage string `json:"homepage,omitempty"`
	License  string `json:"license,omitempty"`
	// Platforms: windows, linux, darwin, or with a processor: linux-arm64.
	Platforms []string `json:"platforms,omitempty"`
	// Optional: only what Purpose names needs it.
	Optional bool   `json:"optional,omitempty"`
	Purpose  string `json:"purpose,omitempty"`
	// Hint is a command or a sentence on installing it by hand, by system.
	Hint map[string]string `json:"hint,omitempty"`
	// Check tells how to find the program; one Orbita knows needs none.
	Check *ToolCheck `json:"check,omitempty"`
	// Packages of the managers of systems, e.g. apt: mkvtoolnix.
	Packages map[string]string `json:"packages,omitempty"`
	// Install by platform, e.g. windows-amd64.
	Install map[string]ToolInstall `json:"install,omitempty"`
}

// ToolCheck asks a program that is already installed for its version. It is a
// bare name with one harmless argument: a plugin cannot run code this way.
type ToolCheck struct {
	Command string `json:"command"`
	// Arg is --version unless given. An empty one starts the program bare, so
	// it is only for the file of Install.
	Arg     *string `json:"arg,omitempty"`
	Pattern string  `json:"pattern,omitempty"`
	// Paths are other places to look, inside folders for programs.
	Paths []string `json:"paths,omitempty"`
	// Codes are the exit codes of an answer, 0 unless given.
	Codes []int `json:"codes,omitempty"`
}

// ToolInstall is a file of one exact content.
type ToolInstall struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	// Exe is the program inside the archive; without it the file itself.
	Exe string `json:"exe,omitempty"`
	// Variants are other builds for the same platform, for devices with cards
	// of a maker or with programs such as cuda>=12.
	Variants []ToolInstall `json:"variants,omitempty"`
	Title    string        `json:"title,omitempty"`
	GPU      string        `json:"gpu,omitempty"`
	Tools    []string      `json:"tools,omitempty"`
	// Manager and Package stand for a package instead of a file.
	Manager string `json:"manager,omitempty"`
	Package string `json:"package,omitempty"`
}

// Permissions of plugins. Those of pages are checked at every call, those of
// tools when the package is read and again at every launch.
const (
	allowSubmit  = "tasks.submit"
	allowRead    = "tasks.read"
	allowCancel  = "tasks.cancel"
	allowFiles   = "files.read.selected"
	allowOutputs = "files.write.outputs"
	allowManage  = "files.manage"
	allowMounts  = "files.mount"
	allowData    = "settings.store"
	allowNative  = "code.native"
	allowInstall = "environment.install"
	allowGPU     = "gpu"
	allowNetwork = "network"
	allowSecrets = "secrets.selected"
)

var pluginPermissions = []string{allowSubmit, allowRead, allowCancel, allowFiles, allowOutputs, allowManage, allowMounts, allowData, allowNative, allowInstall, allowGPU, allowNetwork, allowSecrets}

var (
	pluginID     = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9][a-z0-9-]*){1,7}$`)
	pluginPart   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	pluginExt    = regexp.MustCompile(`^(\*|[a-z0-9]{1,12})$`)
	platformName = regexp.MustCompile(`^(windows|linux|darwin|android)(-(amd64|arm64))?$`)
	bareProgram  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	sha256Text   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionArgs  = []string{"--version", "-version", "-v", "-V", "version", "--help", "-h"}
	// programFolders are where a check may look besides PATH.
	programFolders = []string{"%ProgramFiles%/", "%ProgramFiles(x86)%/", "/opt/", "/usr/", "/Applications/"}
)

// menuParam is the question a file from the menu answers.
func menuParam(m *PluginMenu, params []Param) string {
	if m.Param != "" {
		return m.Param
	}
	for _, p := range params {
		if p.Type == "file" && len(m.Files) > 0 || p.Type == "folder" && m.Folders {
			return p.Name
		}
	}
	return ""
}

// readManifest checks everything that plugin.yaml says by itself.
func readPluginManifest(text []byte) (PluginManifest, error) {
	var m PluginManifest
	tree, err := parseDoc(text)
	if err != nil {
		return m, inFile(pluginFile, err)
	}
	var errs specErrors
	add := func(field, why string) { errs = append(errs, specError{lineOf(tree, field), field, why}) }
	// A newer manifest may have fields this Main does not know: say so first.
	if n := child(tree, "plugin_api"); n == nil {
		add("plugin_api", "укажите версию Plugin API: plugin_api: 1")
		return m, inFile(pluginFile, errs)
	} else if n.Value != "1" {
		add("plugin_api", "эта Орбита поддерживает Plugin API 1, плагину требуется "+clipName(n.Value, 20))
		return m, inFile(pluginFile, errs)
	}
	fillInto(tree, &m, "", &errs)
	if len(errs) > 0 {
		return m, inFile(pluginFile, errs)
	}
	text1 := func(field, v string, most int, need bool) {
		if n := utf8.RuneCountInString(v); need && strings.TrimSpace(v) == "" {
			add(field, "обязательное поле")
		} else if n > most || strings.ContainsAny(v, "\x00") {
			add(field, fmt.Sprintf("не больше %d символов", most))
		}
	}
	file := func(field, v string, need bool) {
		if v == "" && !need {
			return
		}
		if why := badPackagePath(v); why != "" {
			add(field, why)
		}
	}
	if len(m.ID) > 100 || !pluginID.MatchString(m.ID) {
		add("id", "идентификатор вида com.example.media-tools: строчные латинские буквы, цифры, дефисы и точки, до 100 символов")
	}
	if strings.HasPrefix(m.ID, "orbita.") {
		add("id", "идентификаторы orbita.* зарезервированы")
	}
	text1("name", m.Name, 80, true)
	text1("description", m.Description, 500, false)
	text1("author", m.Author, 120, true)
	text1("license", m.License, 60, true)
	if _, ok := parseSemver(m.Version); !ok {
		add("version", "версия по SemVer, например 1.0.0")
	}
	if _, err := semverFits(semver{}, m.Requires.Orbita); err != nil {
		add("requires.orbita", err.Error())
	}
	for field, link := range map[string]string{"homepage": m.Homepage, "docs": m.Docs} {
		if link != "" && !webLink(link) {
			add(field, "ссылка начинается с https://")
		}
	}
	file("icon", m.Icon, false)
	if len(m.Tools) == 0 && len(m.UI) == 0 {
		add("tools", "опишите хотя бы один инструмент или страницу")
	}
	if len(m.Tools) > 100 || len(m.UI) > 30 || len(m.Dependencies) > 30 || len(m.Settings) > 50 {
		add("tools", "не больше 100 инструментов, 30 страниц, 30 зависимостей и 50 настроек")
	}
	menu := func(at string, x *PluginMenu) {
		if x == nil {
			return
		}
		text1(at+".title", x.Title, 60, false)
		if len(x.Files) == 0 && !x.Folders {
			add(at, "укажите расширения files или folders: true")
		}
		if len(x.Files) > 60 || slices.ContainsFunc(x.Files, func(e string) bool { return !pluginExt.MatchString(e) }) {
			add(at+".files", "расширения без точки строчными буквами, например [mp4, mkv]")
		}
	}
	seen := map[string]bool{}
	for i, t := range m.Tools {
		at := fmt.Sprintf("tools[%d]", i)
		if !pluginPart.MatchString(t.ID) {
			add(at+".id", "строчные латинские буквы, цифры и дефисы, до 40 символов")
		} else if seen[t.ID] {
			add(at+".id", "инструмент «"+t.ID+"» уже есть")
		}
		seen[t.ID] = true
		text1(at+".name", t.Name, 100, true)
		text1(at+".description", t.Description, 500, false)
		text1(at+".category", t.Category, 60, false)
		text1(at+".icon", t.Icon, 40, false)
		file(at+".template", t.Template, true)
		menu(at+".menu", t.Menu)
	}
	pages := map[string]bool{}
	for i, p := range m.UI {
		at := fmt.Sprintf("ui[%d]", i)
		if !pluginPart.MatchString(p.ID) {
			add(at+".id", "строчные латинские буквы, цифры и дефисы, до 40 символов")
		} else if pages[p.ID] {
			add(at+".id", "страница «"+p.ID+"» уже есть")
		}
		pages[p.ID] = true
		text1(at+".name", p.Name, 60, true)
		text1(at+".icon", p.Icon, 40, false)
		file(at+".entry", p.Entry, true)
		if p.Entry != "" && path.Ext(p.Entry) != ".html" {
			add(at+".entry", "страница — файл .html")
		}
		if !slices.Contains([]string{"", "plugin-page", "nav", "dialog"}, p.Placement) {
			add(at+".placement", "место — plugin-page, nav или dialog")
		}
		if menu(at+".menu", p.Menu); p.Menu != nil && p.Menu.Param != "" {
			add(at+".menu.param", "param есть только у инструментов")
		}
	}
	have := map[string]bool{}
	for i, p := range m.Permissions {
		at := fmt.Sprintf("permissions[%d]", i)
		if !slices.Contains(pluginPermissions, p) {
			add(at, "неизвестное разрешение; есть "+strings.Join(pluginPermissions, ", "))
		} else if have[p] {
			add(at, "разрешение указано дважды")
		}
		have[p] = true
	}
	deps := map[string]bool{}
	for i, d := range m.Dependencies {
		at := fmt.Sprintf("dependencies[%d]", i)
		if n, op, _, ok := parseTool(d.Tool); !ok || op != "" || n != d.Tool || len(n) > 34 {
			add(at+".tool", "имя программы строчными буквами, до 34 символов; версия указывается в environment.tools")
		} else if deps[n] {
			add(at+".tool", "зависимость «"+n+"» уже есть")
		}
		deps[d.Tool] = true
		text1(at+".title", d.Title, 80, false)
		text1(at+".license", d.License, 60, len(d.Install) > 0)
		text1(at+".purpose", d.Purpose, 200, d.Optional)
		for _, k := range slices.Sorted(maps.Keys(d.Hint)) {
			if !platformName.MatchString(k) {
				add(at+".hint."+k, "система — windows, linux, darwin или android")
			}
			text1(at+".hint."+k, d.Hint[k], 200, true)
		}
		if d.Homepage != "" && !webLink(d.Homepage) {
			add(at+".homepage", "ссылка начинается с https://")
		}
		for k, p := range d.Platforms {
			if !platformName.MatchString(p) {
				add(fmt.Sprintf("%s.platforms[%d]", at, k), "платформа — windows, linux, darwin или android, можно с процессором: linux-arm64")
			}
		}
		for _, k := range slices.Sorted(maps.Keys(d.Packages)) {
			if packageManagers[k] == nil {
				add(at+".packages."+k, "менеджер пакетов — "+strings.Join(managerNames, ", "))
			} else if !systemPackage.MatchString(d.Packages[k]) {
				add(at+".packages."+k, "имя одного пакета без пути, версии и ключей")
			}
		}
		if known := knownTool(d.Tool); known && (d.Check != nil || len(d.Install) > 0) {
			add(at+".check", "эту программу Орбита находит сама: оставьте только tool")
		} else if !known && d.Check == nil {
			add(at+".check", "укажите, как проверить программу: check: {command: "+d.Tool+", arg: --version}")
		}
		if c := d.Check; c != nil {
			if !bareProgram.MatchString(c.Command) || interpreter.MatchString(strings.TrimSuffix(strings.ToLower(c.Command), ".exe")) {
				add(at+".check.command", "имя программы без пути; интерпретаторы не допускаются")
			}
			if c.Arg != nil && *c.Arg == "" {
				if len(d.Install) == 0 {
					add(at+".check.arg", "без аргумента проверяется только программа из install; для остальных укажите аргумент и коды ответа codes")
				}
			} else if c.Arg != nil && !slices.Contains(versionArgs, *c.Arg) {
				add(at+".check.arg", "аргумент — "+strings.Join(versionArgs, ", "))
			}
			if len(c.Codes) > 8 || slices.ContainsFunc(c.Codes, func(x int) bool { return x < 0 || x > 255 }) {
				add(at+".check.codes", "коды ответа — до 8 чисел от 0 до 255")
			} else if c.Pattern == "" && slices.ContainsFunc(c.Codes, func(x int) bool { return x != 0 }) {
				add(at+".check.pattern", "с кодами ответа, кроме 0, укажите pattern: иначе версией станет число из текста ошибки")
			}
			if c.Pattern != "" {
				if re, err := regexp.Compile(c.Pattern); err != nil || len(c.Pattern) > 200 || re.NumSubexp() < 1 {
					add(at+".check.pattern", `регулярное выражение с группой для версии, например 'version (\d+\.\d+)'`)
				}
			}
			for k, p := range c.Paths {
				if len(c.Paths) > 10 || len(p) > 200 || strings.Contains(p, "..") || strings.Contains(p, `\`) || strings.HasPrefix(p, "/usr/bin/env") ||
					!slices.ContainsFunc(programFolders, func(f string) bool { return strings.HasPrefix(p, f) }) || !strings.EqualFold(strings.TrimSuffix(path.Base(p), ".exe"), strings.TrimSuffix(c.Command, ".exe")) {
					add(fmt.Sprintf("%s.check.paths[%d]", at, k), "путь к той же программе внутри "+strings.Join(programFolders, ", "))
				}
			}
		}
		for _, platform := range slices.Sorted(maps.Keys(d.Install)) {
			x, where := d.Install[platform], at+".install."+platform
			if !platformName.MatchString(platform) || !strings.Contains(platform, "-") {
				add(where, "платформа с процессором: windows-amd64")
			}
			sums := map[string]bool{}
			source := func(where string, x ToolInstall) {
				if !webLink(x.URL) {
					add(where+".url", "ссылка начинается с https://")
				}
				if !sha256Text.MatchString(x.SHA256) {
					add(where+".sha256", "SHA-256 файла: 64 строчные шестнадцатеричные цифры")
				} else if sums[x.SHA256] {
					add(where+".sha256", "этот файл уже указан")
				}
				sums[x.SHA256] = true
				if x.Exe != "" {
					file(where+".exe", x.Exe, true)
				}
				text1(where+".title", x.Title, 60, false)
				if x.Manager != "" || x.Package != "" {
					add(where, "пакеты систем указываются в поле packages зависимости")
				}
			}
			source(where, x)
			if x.GPU != "" || len(x.Tools) > 0 {
				add(where, "условия gpu и tools указываются у вариантов variants, а основной файл подходит всем")
			}
			if len(x.Variants) > 5 {
				add(where+".variants", "не больше 5 вариантов")
			}
			for k, v := range x.Variants {
				at := fmt.Sprintf("%s.variants[%d]", where, k)
				source(at, v)
				text1(at+".title", v.Title, 60, true)
				if len(v.Variants) > 0 {
					add(at+".variants", "у варианта не может быть своих вариантов")
				}
				if v.GPU == "" && len(v.Tools) == 0 {
					add(at, "укажите, каким устройствам подходит вариант: gpu или tools")
				}
				if v.GPU != "" && !slices.Contains(gpuVendors, v.GPU) {
					add(at+".gpu", "производитель видеокарты — "+strings.Join(gpuVendors, ", "))
				}
				for _, t := range v.Tools {
					if name, _, _, ok := parseTool(t); !ok || !knownTool(name) {
						add(at+".tools", "требование к программе, которую Орбита находит сама, например cuda>=12")
					}
				}
			}
		}
	}
	names := map[string]bool{}
	for i, p := range m.Settings {
		at := fmt.Sprintf("settings[%d]", i)
		if !paramName.MatchString(p.Name) || names[strings.ToUpper(p.Name)] {
			add(at+".name", "имя — латинские буквы, цифры и _, без повторов")
		}
		names[strings.ToUpper(p.Name)] = true
		if !slices.Contains([]string{"", "string", "number", "list", "switch"}, p.Type) {
			add(at+".type", "тип настройки — string, number, list или switch")
		} else if p.Default != nil {
			if _, err := p.value(p.Default); err != nil {
				add(at+".default", err.Error())
			}
		}
		if n := len(p.Labels); n > 0 && n != len(p.Options) {
			add(at+".labels", "подписей должно быть столько же, сколько значений options")
		}
	}
	if len(errs) > 0 {
		return m, inFile(pluginFile, errs)
	}
	return m, nil
}

func webLink(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && len(s) <= 1000 && !strings.ContainsAny(s, " \n\r\t\"'<>\\")
}

// inFile says which file of the package a mistake is in.
func inFile(name string, err error) error {
	var list specErrors
	if !errors.As(err, &list) {
		return bad(name + ": " + err.Error())
	}
	out := make(specErrors, len(list))
	for i, e := range list {
		e.Field = strings.TrimSuffix(name+": "+e.Field, ": ")
		out[i] = e
	}
	return out
}

func (m PluginManifest) allows(p string) bool { return slices.Contains(m.Permissions, p) }

// fitsOrbita says why this Main cannot run the plugin.
func (m PluginManifest) fitsOrbita() string {
	v, _ := parseSemver(version)
	if ok, err := semverFits(v, m.Requires.Orbita); err != nil || !ok {
		return "требуется Орбита " + m.Requires.Orbita + ", установлена " + version
	}
	return ""
}

/* The archive */

// badPackagePath says why a name is not one of a file inside a package. The
// same rules hold on every system, so a package works the same everywhere.
func badPackagePath(p string) string {
	switch {
	case p == "" || len(p) > 240 || !utf8.ValidString(p):
		return "путь файла пакета — до 240 символов"
	case strings.HasPrefix(p, "/") || strings.Contains(p, `\`) || strings.Contains(p, ":"):
		return "путь указывается относительно пакета, через /"
	}
	parts := strings.Split(p, "/")
	if len(parts) > maxPluginDepth {
		return fmt.Sprintf("вложенность больше %d папок", maxPluginDepth)
	}
	for _, x := range parts {
		if x == "" || x == "." || x == ".." {
			return "путь не может выходить за пределы пакета"
		}
		if strings.ContainsFunc(x, func(r rune) bool { return r < 32 || r == 127 || strings.ContainsRune(`<>"|?*`, r) }) || strings.HasSuffix(x, ".") || strings.HasSuffix(x, " ") {
			return "недопустимое имя «" + clipName(x, 60) + "»"
		}
		base, _, _ := strings.Cut(strings.ToLower(x), ".")
		if reservedName.MatchString(base) {
			return "имя «" + clipName(x, 60) + "» зарезервировано в Windows"
		}
	}
	return ""
}

var reservedName = regexp.MustCompile(`^(con|prn|aux|nul|com[0-9]|lpt[0-9])$`)

// pluginPackage is a checked package on the disk of Main.
type pluginPackage struct {
	file   string // the copy made here
	dir    string // a folder of its own, on the command line
	hash   string
	size   int64
	files  int
	m      PluginManifest
	tools  []pluginTool
	icon   string // data URI
	readme string
	warn   []string
	z      *zip.ReadCloser
	byName map[string]*zip.File
}

// pluginTool is a tool ready to run: its template with the program named by
// the digest of the package.
type pluginTool struct {
	ID string
	// Text is the template, Code the digest of what it executes, Native that
	// it runs a program outside a container, Module a WASM file it runs.
	Text, Code string
	Native     bool   `json:",omitempty"`
	Module     string `json:",omitempty"`
	wasm       string // its path in the package
}

func (p *pluginPackage) close() {
	if p.z != nil {
		p.z.Close()
		p.z = nil
	}
}

func (p *pluginPackage) drop() {
	p.close()
	removeFile(p.file)
	if p.dir != "" {
		os.RemoveAll(p.dir)
	}
}

func (p *pluginPackage) read(name string, most int64) ([]byte, error) {
	f := p.byName[name]
	if f == nil {
		return nil, bad("в пакете нет файла " + clipName(name, 200))
	}
	if int64(f.UncompressedSize64) > most {
		return nil, bad(fmt.Sprintf("файл %s больше %d КиБ", name, most>>10))
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, most+1))
}

// readPlugin checks somebody's archive and makes the copy to keep. folder is
// where the plugin lies inside a repository; strip takes away the folder
// GitHub wraps its archives in. The copy gets the name to.
func readPlugin(archive, folder string, strip bool, to string) (*pluginPackage, error) {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return nil, bad("Файл не является ZIP-архивом или повреждён")
	}
	defer r.Close()
	if len(r.File) > maxArchiveFiles {
		return nil, bad(fmt.Sprintf("В архиве больше %d файлов", maxArchiveFiles))
	}
	prefix := ""
	if strip {
		prefix = commonTop(r.File)
	}
	if folder = strings.Trim(folder, "/"); folder != "" {
		if why := badPackagePath(folder); why != "" {
			return nil, bad("Папка плагина: " + why)
		}
		prefix += folder + "/"
	}
	// A plain archive may also hold the plugin inside one folder.
	has := func(name string) bool {
		return slices.ContainsFunc(r.File, func(f *zip.File) bool { return f.Name == name })
	}
	if !strip && folder == "" && !has(pluginFile) {
		if top := commonTop(r.File); top != "" && has(top+pluginFile) {
			prefix = top
		}
	}
	list, seen := map[string]*zip.File{}, map[string]string{}
	var total uint64
	for _, f := range r.File {
		// The rules hold for the whole archive, also outside the folder.
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" {
			continue
		}
		inside := strings.HasPrefix(f.Name, prefix)
		rel := strings.TrimSuffix(strings.TrimPrefix(f.Name, prefix), "/")
		if strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || slices.Contains(strings.Split(name, "/"), "..") {
			return nil, bad("Недопустимый путь в архиве: " + clipName(f.Name, 120))
		}
		if !inside || rel == "" {
			continue
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return nil, bad("Пакет содержит символическую ссылку " + clipName(rel, 120) + ": ссылки не допускаются")
		}
		if why := badPackagePath(rel); why != "" {
			return nil, bad("Недопустимый путь в архиве: " + clipName(rel, 120) + ": " + why)
		}
		if mode.IsDir() {
			continue
		}
		if !mode.IsRegular() || f.Flags&1 != 0 {
			return nil, bad("Файл " + clipName(rel, 120) + " зашифрован или не является обычным файлом")
		}
		// Windows and macOS would write one over the other.
		if old := seen[strings.ToLower(rel)]; old != "" {
			return nil, bad("Имена файлов совпадают: " + clipName(old, 100) + " и " + clipName(rel, 100))
		}
		seen[strings.ToLower(rel)] = rel
		list[rel] = f
		if total += f.UncompressedSize64; total > maxPluginSize || f.UncompressedSize64 > maxPluginSize {
			return nil, bad(fmt.Sprintf("Распакованный пакет больше %d МиБ", maxPluginSize>>20))
		}
		if f.UncompressedSize64 > 1<<20 && f.UncompressedSize64/200 > f.CompressedSize64 {
			return nil, bad("Файл " + clipName(rel, 120) + " сжат чрезмерно: возможен архив-бомба")
		}
		if len(list) > maxPluginFiles {
			return nil, bad(fmt.Sprintf("В пакете больше %d файлов", maxPluginFiles))
		}
	}
	for name := range list { // "a" cannot be a file and a folder
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if other := seen[strings.ToLower(dir)]; other != "" {
				return nil, bad("Имена файлов совпадают: " + clipName(other, 100) + " и " + clipName(name, 100))
			}
		}
	}
	if list[pluginFile] == nil {
		where := ""
		if folder != "" {
			where = " в папке " + folder
		}
		return nil, bad("В архиве нет файла " + pluginFile + where)
	}
	p := &pluginPackage{file: to, files: len(list)}
	if err := p.copy(list); err != nil {
		p.drop()
		return nil, err
	}
	if err := p.open(); err != nil {
		p.drop()
		return nil, err
	}
	if err := p.check(); err != nil {
		p.drop()
		return nil, err
	}
	return p, nil
}

// copy writes the files in order and without compression. Sizes are counted
// as they are read: the headers of the archive are not believed.
func (p *pluginPackage) copy(list map[string]*zip.File) error {
	out, err := os.OpenFile(p.file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	h := sha256.New()
	w := zip.NewWriter(io.MultiWriter(out, h))
	var total int64
	for _, name := range slices.Sorted(maps.Keys(list)) {
		f := list[name]
		in, err := f.Open()
		if err != nil {
			return bad("Не удалось распаковать " + clipName(name, 120))
		}
		left := maxPluginSize - total
		sum, n := crc32.NewIEEE(), int64(0)
		// The sizes go before the data, so a file is counted first.
		n, err = io.Copy(sum, io.LimitReader(in, left+1))
		in.Close()
		if err != nil || n != int64(f.UncompressedSize64) {
			return bad("Файл " + clipName(name, 120) + " в архиве повреждён")
		}
		if total += n; total > maxPluginSize {
			return bad(fmt.Sprintf("Распакованный пакет больше %d МиБ", maxPluginSize>>20))
		}
		to, err := w.CreateRaw(&zip.FileHeader{Name: name, Method: zip.Store, CRC32: sum.Sum32(), CompressedSize64: uint64(n), UncompressedSize64: uint64(n)})
		if err != nil {
			return err
		}
		if in, err = f.Open(); err != nil {
			return err
		}
		_, err = io.Copy(to, io.LimitReader(in, n))
		in.Close()
		if err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	p.size, p.hash = total, hex.EncodeToString(h.Sum(nil))
	return out.Close()
}

func (p *pluginPackage) open() error {
	z, err := zip.OpenReader(p.file)
	if err != nil {
		return err
	}
	p.z, p.byName, p.files = z, map[string]*zip.File{}, len(z.File)
	for _, f := range z.File {
		p.byName[f.Name] = f
	}
	return nil
}

var iconTypes = map[string]string{".svg": "image/svg+xml", ".png": "image/png", ".webp": "image/webp"}

// check reads the manifest and every file it names.
func (p *pluginPackage) check() error {
	b, err := p.read(pluginFile, maxSpec)
	if err != nil {
		return err
	}
	if p.m, err = readPluginManifest(b); err != nil {
		return err
	}
	var errs specErrors
	tree, _ := parseDoc(b)
	add := func(field, why string) {
		errs = append(errs, specError{lineOf(tree, field), pluginFile + ": " + field, why})
	}
	if p.m.Icon != "" {
		kind := iconTypes[strings.ToLower(path.Ext(p.m.Icon))]
		if kind == "" {
			add("icon", "иконка — файл SVG, PNG или WebP")
		} else if b, err := p.read(p.m.Icon, maxPluginIcon); err != nil {
			add("icon", err.Error())
		} else {
			p.icon = "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString(b)
		}
	}
	for i, x := range p.m.UI {
		if p.byName[x.Entry] == nil {
			add(fmt.Sprintf("ui[%d].entry", i), "в пакете нет файла "+x.Entry)
		}
	}
	size := 0
	for i, t := range p.m.Tools {
		at := fmt.Sprintf("tools[%d]", i)
		b, err := p.read(t.Template, maxSpec)
		if err != nil {
			add(at+".template", err.Error())
			continue
		}
		size += len(b)
		tool, params, err := p.tool(t, b)
		if err != nil {
			var list specErrors
			errors.As(inFile(t.Template, err), &list)
			if list == nil {
				list = specErrors{{Field: t.Template, Text: err.Error()}}
			}
			errs = append(errs, list...)
			continue
		}
		if t.Menu != nil {
			name := menuParam(t.Menu, params)
			k := slices.IndexFunc(params, func(p Param) bool { return p.Name == name })
			if k < 0 || params[k].Type != "file" && params[k].Type != "folder" {
				add(at+".menu.param", "в шаблоне нет параметра типа file или folder для выбранного файла")
			}
		}
		p.tools = append(p.tools, tool)
	}
	if size > maxPluginText {
		add("tools", "шаблоны плагина больше 2 МиБ")
	}
	if len(errs) > 0 {
		return errs
	}
	for _, name := range []string{"README.md", "readme.md", "Readme.md"} {
		if f := p.byName[name]; f != nil && f.UncompressedSize64 <= 256<<10 {
			if b, err := p.read(name, 256<<10); err == nil {
				p.readme = strings.ToValidUTF8(string(b), "?")
			}
			break
		}
	}
	if !slices.ContainsFunc([]string{"LICENSE", "LICENSE.md", "LICENSE.txt", "COPYING"}, func(n string) bool { return p.byName[n] != nil }) {
		p.warn = append(p.warn, "Файл LICENSE в пакете отсутствует.")
	}
	return nil
}

/* Templates of tools */

// setChild puts a scalar into a mapping, or takes a field away with "".
func setChild(n *yaml.Node, key, tag, value string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			if tag == "" {
				n.Content = slices.Delete(n.Content, i, i+2)
			} else {
				n.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value, Line: n.Content[i].Line}
			}
			return
		}
	}
	if tag != "" {
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key, Line: n.Line}, &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value, Line: n.Line})
	}
}

// pinnedImage names an image by its contents: a tag may be moved tomorrow.
var pinnedImage = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
var pinnedPackage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(\[[A-Za-z0-9._,-]+\])?==[A-Za-z0-9.!+_-]+$`)

// tool checks a template of the package and makes it one that runs.
func (p *pluginPackage) tool(t PluginTool, text []byte) (pluginTool, []Param, error) {
	out := pluginTool{ID: t.ID}
	tree, err := parseDoc(text)
	if err != nil {
		return out, nil, err
	}
	var errs specErrors
	add := func(field, why string) { errs = append(errs, specError{lineOf(tree, field), field, why}) }
	need := func(field, perm, why string) {
		if !p.m.allows(perm) {
			add(field, why+": добавьте в "+pluginFile+" разрешение "+perm)
		}
	}
	var params []Param
	if n := child(tree, "params"); n != nil {
		fillInto(n, &params, "params", &errs)
	}
	if isOpen(tree) {
		add("open", "шаблон плагина не может выбирать программу при запуске")
	}
	if child(tree, "schedule") != nil {
		add("schedule", "расписание задаёт пользователь, а не плагин")
	}
	if child(tree, "notify") != nil {
		need("notify", allowNetwork, "уведомление отправляется на внешний адрес")
	}
	for i, x := range params {
		if (x.Type == "file" || x.Type == "folder") && x.Default != nil {
			add(fmt.Sprintf("params[%d].default", i), "файлы и папки выбирает пользователь, значение по умолчанию недопустимо")
		}
		if x.Type == "secret" {
			need(fmt.Sprintf("params[%d].type", i), allowSecrets, "инструмент получает секрет")
		}
	}
	secret := secretParams(params)
	task := func(n *yaml.Node, at string) {
		if n == nil {
			return
		}
		prog := child(n, "program")
		if prog == nil || prog.Kind != yaml.MappingNode {
			return // reported by the usual checks
		}
		for _, k := range []string{"git", "job", "module"} {
			if child(prog, k) != nil {
				add(at+".program."+k, "программа плагина поставляется в самом пакете: используйте file, code или image")
			}
		}
		for _, k := range []string{"files", "systems", "convert"} {
			if child(prog, k) != nil {
				add(at+".program."+k, "в инструментах плагинов это поле не поддерживается: опишите отдельные инструменты")
			}
		}
		native := child(prog, "code") != nil
		if f := child(prog, "file"); f != nil && child(prog, "code") == nil {
			name := strings.TrimPrefix(f.Value, "./")
			command := child(prog, "command")
			switch {
			case name == "." || name == "":
				if command == nil {
					add(at+".program.command", "укажите команду запуска")
				}
			case p.byName[name] == nil:
				add(at+".program.file", "в пакете нет файла "+clipName(name, 200))
			case strings.EqualFold(path.Ext(name), ".wasm"):
				if out.wasm != "" && out.wasm != name {
					add(at+".program.file", "в одном шаблоне допускается один модуль WASM; другие вынесите в отдельные инструменты")
				}
				out.wasm = name
				d, err := p.digestOf(name)
				if err != nil {
					add(at+".program.file", err.Error())
				}
				out.Module = d
				setChild(prog, "module", "!!str", d)
				setChild(prog, "file", "!!str", "main.wasm")
				return
			case command == nil:
				start := map[string]string{".py": "python ", ".js": "node ", ".sh": "sh "}[strings.ToLower(path.Ext(name))]
				if start == "" {
					add(at+".program.command", "укажите команду запуска файла "+name)
				}
				if strings.Contains(name, " ") {
					name = `"` + name + `"`
				}
				setChild(prog, "command", "!!str", start+name)
			}
			native = true
			setChild(prog, "module", "!!str", p.hash)
			setChild(prog, "file", "!!str", "plugin.zip")
		}
		if native {
			out.Native = true
			need(at+".program", allowNative, "программа выполняется на устройстве без контейнера")
		}
		if x := child(prog, "image"); x != nil && !pinnedImage.MatchString(x.Value) {
			add(at+".program.image", "закрепите образ по содержимому: имя@sha256:… (docker image inspect --format '{{index .RepoDigests 0}}')")
		}
		env := child(n, "environment")
		if list := items(child(env, "packages")); len(list) > 0 {
			need(at+".environment.packages", allowInstall, "на устройство загружаются пакеты Python")
			for i, x := range list {
				if !pinnedPackage.MatchString(x.Value) {
					add(fmt.Sprintf("%s.environment.packages[%d]", at, i), "укажите точную версию: пакет==1.2.3")
				}
			}
		}
		if child(env, "setup") != nil {
			need(at+".environment.setup", allowInstall, "на устройстве выполняется подготовка окружения")
		}
		if x := child(env, "mounts"); x != nil {
			need(at+".environment.mounts", allowMounts, "инструмент подключает папки хранилища")
		}
		if x := child(env, "secrets"); x != nil && x.Kind == yaml.MappingNode {
			for i := 1; i < len(x.Content); i += 2 {
				m := placeholder.FindStringSubmatch(x.Content[i].Value)
				if m == nil || m[0] != strings.TrimSpace(x.Content[i].Value) || !secret(m[1]) {
					add(at+".environment.secrets."+x.Content[i-1].Value, "секрет выбирает пользователь: укажите параметр типа secret")
				}
			}
		}
		for i, x := range items(child(env, "tools")) {
			need, _ := toolCondition(x.Value)
			for _, one := range strings.Split(need, "|") {
				name, _, _, ok := parseTool(one)
				if ok && !knownTool(name) && !slices.ContainsFunc(p.m.Dependencies, func(d PluginDepend) bool { return d.Tool == name }) {
					add(fmt.Sprintf("%s.environment.tools[%d]", at, i), "опишите программу «"+name+"» в dependencies файла "+pluginFile)
				}
			}
		}
		if child(child(n, "resources"), "gpu") != nil {
			need(at+".resources.gpu", allowGPU, "инструмент использует видеокарту")
		}
		if child(child(n, "result"), "notify") != nil {
			need(at+".result.notify", allowNetwork, "уведомление отправляется на внешний адрес")
		}
	}
	task(child(tree, "task"), "task")
	for i, s := range items(child(tree, "stages")) {
		at := fmt.Sprintf("stages[%d]", i)
		task(child(s, "task"), at+".task")
		if x := child(s, "template"); x != nil {
			// A stage runs a tool of the same version of the same plugin.
			if !slices.ContainsFunc(p.m.Tools, func(y PluginTool) bool { return y.ID == x.Value }) {
				add(at+".template", "этап использует инструмент этого же плагина: укажите его id")
			}
			if x.Value == t.ID {
				add(at+".template", "цепочка не может запускать саму себя")
			}
			if child(s, "version") != nil {
				add(at+".version", "версию закрепляет сама Орбита")
			}
			x.Value = pluginToolID(p.m.ID, x.Value)
		}
		if f := child(s, "files"); f != nil {
			if do := child(f, "do"); do != nil && do.Value != "write" && do.Value != "list" {
				need(at+".files", allowManage, "этап копирует, перемещает или удаляет файлы")
			} else if do != nil && do.Value == "write" {
				need(at+".files", allowOutputs, "этап сохраняет файл")
			}
		}
		if child(s, "http") != nil {
			need(at+".http", allowNetwork, "этап обращается к внешнему адресу")
			for i, x := range childItems(child(child(s, "http"), "secrets")) {
				if m := placeholder.FindStringSubmatch(x.Value); m == nil || m[0] != strings.TrimSpace(x.Value) || !secret(m[1]) {
					add(fmt.Sprintf("%s.http.secrets[%d]", at, i), "секрет выбирает пользователь: укажите параметр типа secret")
				}
			}
		}
		if x := child(s, "notify"); x != nil && child(x, "to") != nil {
			need(at+".notify.to", allowNetwork, "уведомление отправляется на внешний адрес")
		}
	}
	// The manifest names the tool; the template may say more.
	setChild(tree, "name", "!!str", t.Name)
	if t.Description != "" {
		setChild(tree, "description", "!!str", t.Description)
	}
	if t.Category != "" || t.Icon != "" {
		about := child(tree, "about")
		if about == nil || about.Kind != yaml.MappingNode {
			about = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Line: 1}
			tree.Content = append(tree.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "about", Line: 1}, about)
		}
		if t.Category != "" {
			setChild(about, "category", "!!str", t.Category)
		}
		if t.Icon != "" {
			setChild(about, "icon", "!!str", t.Icon)
		}
	}
	if len(errs) == 0 {
		// The usual checks, with sample answers.
		sample := &launch{owner: "", author: pluginAuthor(p.m.ID), check: true}
		if err = new(queue).expandLaunch(sample, tree, samples(params)); err != nil {
			return out, params, err
		}
		if out.Text, err = formatDoc(tree); err != nil {
			return out, params, err
		}
		// Whatever changes in the package needs a new consent.
		sum := sha256.Sum256([]byte(p.hash + "\n" + t.ID + "\n" + out.Text))
		out.Code = hex.EncodeToString(sum[:])
		return out, params, nil
	}
	return out, params, errs
}

func (p *pluginPackage) digestOf(name string) (string, error) {
	f := p.byName[name]
	r, err := f.Open()
	if err != nil {
		return "", err
	}
	defer r.Close()
	h, first := sha256.New(), make([]byte, 4)
	if _, err := io.ReadFull(r, first); err != nil || !bytes.Equal(first, []byte("\x00asm")) {
		return "", bad("файл " + name + " не является модулем WASM")
	}
	h.Write(first)
	_, err = io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), err
}
