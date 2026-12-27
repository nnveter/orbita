package main

// Command line for plugins: cluster plugin …. "check" and "pack" work without
// Main, for those who write plugins.

import (
	"archive/zip"
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const pluginUsage = `cluster plugin check FOLDER|FILE.zip        check a package here, without Main
cluster plugin pack FOLDER [-o FILE.zip]   make the archive of a plugin
cluster plugin dev FOLDER [-files DIR]     open its pages here, with files of DIR
                                           and made-up runs, and follow changes
cluster plugin dev FOLDER -install         also install every change on Main
cluster plugin list                        installed plugins
cluster plugin show ID                     tools, permissions, versions, devices
cluster plugin preview SOURCE              what installing would mean
cluster plugin install SOURCE [-yes]       install or update after a consent
cluster plugin enable|disable ID
cluster plugin updates ID                  look for a newer version
cluster plugin update ID [-ref REF] [-yes]
cluster plugin rollback ID VERSION         return to a kept version
cluster plugin verify|reinstall ID
cluster plugin settings ID -p NAME=VALUE…  change the named settings, others stay;
                                           NAME= returns one to its default
cluster plugin remove ID [-data]           tasks, results and files stay

SOURCE is owner/repo, an address of github.com, FILE.zip or a FOLDER.
  -ref REF         tag, branch or commit (default: the latest release)
  -path FOLDER     folder of the plugin in the repository
  -connection ID   access to a private repository, from the panel
  -yes             agree to the permissions shown
  -port N          port of cluster plugin dev (default: any free one)
  -other-source    allow another source than the plugin came from

Tools run like templates: cluster run template:PLUGIN:TOOL -p NAME=VALUE.
Common flags: -server https://main (or CLUSTER_SERVER). The key is
CLUSTER_ADMIN_TOKEN: the administrator's or a user's key.`

func pluginCLI(args []string) {
	log.SetFlags(0)
	if len(args) == 0 {
		log.Fatal(pluginUsage)
	}
	cmd := args[0]
	f := flag.NewFlagSet("plugin", flag.ExitOnError)
	f.Usage = func() { fmt.Fprintln(os.Stderr, pluginUsage) }
	base := f.String("server", env("CLUSTER_SERVER", "http://127.0.0.1:8080"), "Main origin")
	ref := f.String("ref", "", "tag, branch or commit")
	folder := f.String("path", "", "folder in the repository")
	connection := f.String("connection", "", "GitHub connection")
	yes := f.Bool("yes", false, "agree to the permissions")
	other := f.Bool("other-source", false, "allow another source")
	data := f.Bool("data", false, "with settings and data")
	dataDir := f.String("files", "", "")
	port := f.Int("port", 0, "port of plugin dev")
	toMain := f.Bool("install", false, "plugin dev: install changes on Main")
	output := f.String("o", "", "file for the archive")
	params := paramFlags{}
	f.Var(params, "p", "setting name=value")
	pos := parseMixed(f, args[1:])
	need := func(n int) {
		if len(pos) != n {
			log.Fatal(pluginUsage)
		}
	}
	fail := func(err error) {
		if err != nil {
			log.Fatal(err)
		}
	}
	switch cmd {
	case "check", "pack":
		need(1)
		p, err := localPlugin(pos[0])
		fail(err)
		defer p.drop()
		printPlugin(factsOf(p.m, p.tools, ""), p.hash, p.size, p.files, p.warn)
		if cmd == "pack" {
			to := *output
			if to == "" {
				to = p.m.ID + "-" + p.m.Version + ".zip"
			}
			p.close()
			fail(copyTo(p.file, to, 0o644))
			fmt.Println("\nАрхив:", to)
		} else {
			fmt.Println("\nПакет исправен")
		}
		return
	}
	u, err := url.Parse(strings.TrimRight(*base, "/"))
	if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) {
		log.Fatal("use https://host, or http:// only for this computer")
	}
	if cmd == "dev" && !*toMain {
		need(1)
		fail(pluginDev(pos[0], *dataDir, *port, nil, false))
		return
	}
	c := runClient{u.String(), token("ADMIN")}
	if cmd == "dev" {
		need(1)
		fail(pluginDev(pos[0], *dataDir, *port, &c, *yes))
		return
	}
	do := func(action string, r pluginRequest, version int, out any) {
		id := ""
		if len(pos) > 0 && action != "plugin-preview" && action != "plugin-install" {
			id = pos[0]
		}
		if out == nil {
			out = new(any)
		}
		fail(c.work(workRequest{Action: action, ID: id, Version: version, Plugin: &r}, out))
	}
	install := func(r pluginRequest) {
		var p pluginPreview
		do("plugin-preview", r, 0, &p)
		printPlugin(p.pluginFacts, p.Hash, p.Size, p.Files, p.Warnings)
		fmt.Println("Источник:", p.Source.title(), p.Source.Ref, p.Source.SHA)
		if ch := p.Change; ch != nil {
			fmt.Printf("Установлена версия %s\n", ch.From)
			if len(ch.Permissions) > 0 {
				fmt.Println("НОВЫЕ разрешения:", strings.Join(ch.Permissions, ", "))
			}
			fmt.Printf("Файлы: добавлено %d, изменено %d, удалено %d\n", len(ch.Added), len(ch.Changed), len(ch.Removed))
		}
		if p.OtherSource != "" {
			fmt.Println("ВНИМАНИЕ: установленный плагин получен из другого источника:", p.OtherSource)
		}
		if p.Problem != "" {
			log.Fatal("Установка невозможна: ", p.Problem)
		}
		if cmd == "preview" {
			do("plugin-cancel", pluginRequest{Token: p.Token}, 0, nil)
			return
		}
		if !*yes {
			fmt.Print("\nУстановить и разрешить перечисленное? [y/N] ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if !slices.Contains([]string{"y", "yes", "д", "да"}, strings.ToLower(strings.TrimSpace(line))) {
				do("plugin-cancel", pluginRequest{Token: p.Token}, 0, nil)
				log.Fatal("Установка отменена")
			}
		}
		var out struct{ ID, Version string }
		do("plugin-install", pluginRequest{Token: p.Token, Hash: p.Hash, Permissions: p.Manifest.Permissions, OtherSource: *other}, 0, &out)
		fmt.Println("Установлен", out.ID, out.Version)
	}
	switch cmd {
	case "list":
		var list []pluginView
		do("plugins", pluginRequest{}, 0, &list)
		for _, p := range list {
			state := "включён"
			switch {
			case p.Removed > 0:
				state = "удалён, данные сохранены"
			case p.Problem != "":
				state = "несовместим: " + p.Problem
			case p.Disabled:
				state = "выключен"
			}
			fmt.Printf("%s %s\n  %s, %s\n", p.ID, p.Version, p.Name, state)
			if p.Available != nil {
				fmt.Println("  доступна версия", orText(p.Available.Version, p.Available.Ref))
			}
			for _, t := range p.Tools {
				fmt.Printf("  template:%s  %s\n", t.ID, t.Name)
			}
		}
	case "show":
		need(1)
		var d struct {
			pluginView
			Needs    []pluginDependView
			Versions []struct {
				N             int
				Version, Hash string
				Installed     int64
				Current       bool
			}
		}
		do("plugin", pluginRequest{}, 0, &d)
		fmt.Printf("%s %s (%s)\n%s\nРазрешения: %s\n", d.Name, d.Version, d.ID, d.Description, orText(strings.Join(d.Permissions, ", "), "нет"))
		for _, t := range d.Tools {
			fmt.Printf("  template:%s  %s\n", t.ID, t.Name)
		}
		for _, n := range d.Needs {
			fmt.Printf("  требуется %s; есть на устройствах: %d, нет: %d\n", n.Want, len(n.Have), len(n.Lack))
		}
		for _, v := range d.Versions {
			mark := " "
			if v.Current {
				mark = "*"
			}
			fmt.Printf("%s %d  %s  %s  %s\n", mark, v.N, v.Version, v.Hash[:12], time.Unix(v.Installed, 0).Format("02.01.2006 15:04"))
		}
	case "preview", "install":
		need(1)
		if info, err := os.Stat(pos[0]); err == nil {
			file := pos[0]
			if info.IsDir() {
				p, err := localPlugin(file)
				fail(err)
				defer p.drop()
				p.close()
				file = p.file
			}
			kept, err := c.program(cleanFile(filepath.Base(strings.TrimSuffix(pos[0], ".zip"))+".zip"), file)
			fail(err)
			install(pluginRequest{Module: kept.Module})
			return
		}
		install(pluginRequest{Source: &PluginSource{Repo: pos[0], Ref: *ref, Path: *folder, Connection: *connection}})
	case "update":
		need(1)
		var d pluginView
		do("plugin", pluginRequest{}, 0, &d)
		if d.Source.Kind != "github" {
			log.Fatal("Плагин установлен из архива: используйте cluster plugin install FILE.zip")
		}
		src := d.Source
		if src.Ref = *ref; src.Ref == "" {
			var got struct{ Available *PluginRelease }
			do("plugin-check", pluginRequest{}, 0, &got)
			if got.Available == nil {
				fmt.Println("Установлена последняя версия")
				return
			}
			src.RefKind, src.Ref = got.Available.RefKind, got.Available.Ref
		} else {
			src.RefKind = ""
		}
		install(pluginRequest{Source: &src})
	case "updates":
		need(1)
		var got struct{ Available *PluginRelease }
		do("plugin-check", pluginRequest{}, 0, &got)
		if a := got.Available; a == nil {
			fmt.Println("Установлена последняя версия")
		} else {
			fmt.Println("Доступна версия", orText(a.Version, a.Ref), a.URL)
			if a.Problem != "" {
				fmt.Println("Установка невозможна:", a.Problem)
			}
			if len(a.Permissions) > 0 {
				fmt.Println("Новые разрешения:", strings.Join(a.Permissions, ", "))
			}
		}
	case "enable", "disable", "reinstall":
		need(1)
		if cmd == "disable" {
			var got struct {
				Uses   []pluginUse
				Active int
			}
			do("plugin-uses", pluginRequest{}, 0, &got)
			for _, x := range got.Uses {
				fmt.Printf("  использует %s: %s\n", x.Kind, orText(x.Name, x.ID))
			}
		}
		do("plugin-"+cmd, pluginRequest{}, 0, nil)
		fmt.Println("Готово")
	case "verify":
		need(1)
		var got struct {
			OK    bool
			Error string
		}
		do("plugin-verify", pluginRequest{}, 0, &got)
		if !got.OK {
			log.Fatal("Пакет повреждён или недоступен: ", got.Error)
		}
		fmt.Println("Пакет исправен")
	case "rollback":
		need(2)
		var d struct {
			Versions []struct {
				N       int
				Version string
				Current bool
			}
		}
		do("plugin", pluginRequest{}, 0, &d)
		n := 0
		for _, v := range d.Versions {
			if strconv.Itoa(v.N) == pos[1] || v.Version == pos[1] && !v.Current && n == 0 {
				n = v.N
			}
		}
		if n == 0 {
			log.Fatal("Такой версии нет: смотрите cluster plugin show ", pos[0])
		}
		do("plugin-rollback", pluginRequest{}, n, nil)
		fmt.Println("Готово")
	case "settings":
		need(1)
		do("plugin-settings", pluginRequest{Settings: params, Merge: true}, 0, nil)
		fmt.Println("Готово")
	case "remove":
		need(1)
		do("plugin-remove", pluginRequest{Data: *data}, 0, nil)
		fmt.Println("Плагин удалён. Задачи и файлы сохранены")
	default:
		log.Fatal(pluginUsage)
	}
}

// localPlugin checks a folder or an archive on this computer.
func localPlugin(at string) (*pluginPackage, error) {
	info, err := os.Stat(at)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "orbita-plugin-")
	if err != nil {
		return nil, err
	}
	archive := at
	if info.IsDir() {
		f, err := os.Create(filepath.Join(dir, "raw.zip"))
		if err != nil {
			return nil, err
		}
		left, err := packProject(at, f)
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
		if len(left) > 0 {
			log.Printf("не вошли файлы, похожие на секреты: %s", strings.Join(left, ", "))
		}
		archive = f.Name()
		defer os.Remove(archive)
	}
	p, err := readPlugin(archive, "", false, filepath.Join(dir, "plain.zip"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	p.dir = dir
	if err := p.compress(filepath.Join(dir, "plugin.zip")); err != nil {
		p.drop()
		return nil, err
	}
	return p, nil
}

// compress puts the checked files into an archive to be sent. The copy Main
// keeps is not compressed and may be larger than an archive is allowed to be;
// the contents, and so the digest, are the same.
func (p *pluginPackage) compress(to string) error {
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	defer out.Close()
	w := zip.NewWriter(out)
	for _, f := range p.z.File {
		in, err := f.Open()
		if err != nil {
			return err
		}
		x, err := w.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate})
		if err == nil {
			_, err = io.Copy(x, in)
		}
		in.Close()
		if err != nil {
			return err
		}
	}
	if err := errors.Join(w.Close(), out.Close()); err != nil {
		return err
	}
	info, err := os.Stat(to)
	if err != nil {
		return err
	}
	if info.Size() > maxPluginZip {
		return bad(fmt.Sprintf("Сжатый архив больше %d МиБ: Main его не примет", maxPluginZip>>20))
	}
	p.close()
	removeFile(p.file)
	p.file = to
	return nil
}

func printPlugin(f pluginFacts, hash string, size int64, files int, warnings []string) {
	m := f.Manifest
	fmt.Printf("%s %s (%s)\n%s\nАвтор: %s, лицензия: %s\nSHA-256 %s, файлов %d, %d КиБ\n", m.Name, m.Version, m.ID, m.Description, m.Author, m.License, hash, files, (size+1023)>>10)
	for _, t := range f.Tools {
		fmt.Printf("  %s: %s, %s\n", t.Tool, t.Name, map[string]string{"native": "программа без изоляции", "container": "контейнер", "wasm": "WebAssembly", "profile": "программа устройства", "builtin": "без собственного кода"}[t.Isolation])
	}
	for _, p := range m.UI {
		fmt.Printf("  страница %s: %s\n", p.ID, p.Name)
	}
	fmt.Println("Разрешения:", orText(strings.Join(m.Permissions, ", "), "нет"))
	for _, n := range f.Needs {
		fmt.Println("Требуется на устройстве:", n.Want)
	}
	if len(f.Images) > 0 {
		fmt.Println("Образы:", strings.Join(f.Images, ", "))
	}
	if len(f.Packages) > 0 {
		fmt.Println("Пакеты Python:", strings.Join(f.Packages, ", "))
	}
	for _, x := range f.Setup {
		fmt.Println("Подготовка окружения:", x)
	}
	for _, w := range warnings {
		fmt.Println("Внимание:", w)
	}
}
