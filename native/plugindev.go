package main

// "cluster plugin dev": pages of a plugin from its folder, without Main. The
// page gets the same SDK and the same policy as in Orbita; what the panel and
// Main do is played by web/plugindev.html, with files of a folder and made-up
// runs. With -install every change also goes to a real Main.

import (
	"bufio"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/plugindev.html
var pluginDevPage []byte

// devRuns is the file of the folder with files that says how runs end.
const devRuns = "runs.json"

type pluginDevServer struct {
	folder, files, token, host string
	temp                       string // what the page saves and uploads

	mu    sync.Mutex
	turn  int // grows with every change
	facts map[string]any
	pages []string // of the package
	err   string
	next  chan struct{} // closed with the next change
}

func newPluginDev(folder, files, host string) (*pluginDevServer, error) {
	if files != "" {
		if info, err := os.Stat(files); err != nil || !info.IsDir() {
			return nil, errors.New("папка с файлами не найдена: " + files)
		}
	}
	temp, err := os.MkdirTemp("", "orbita-dev-")
	if err != nil {
		return nil, err
	}
	return &pluginDevServer{folder: folder, files: files, token: rand.Text() + rand.Text(), host: host, temp: temp, next: make(chan struct{})}, nil
}

// load reads the plugin anew. A mistake is shown instead of the page.
func (d *pluginDevServer) load() (*pluginPackage, error) {
	p, err := localPlugin(d.folder)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.turn++
	close(d.next)
	d.next = make(chan struct{})
	if err != nil {
		d.err = err.Error()
		return nil, err
	}
	d.err, d.pages = "", nil
	set, err := (&Plugin{}).settingsOf(&PluginVersion{Manifest: p.m})
	if err != nil { // a setting somebody has to fill in
		set = map[string]any{}
	}
	tools, needs := []map[string]any{}, []uiNeed{}
	facts := factsOf(p.m, p.tools, "")
	for _, t := range facts.Tools {
		tools = append(tools, map[string]any{"id": t.Tool, "name": t.Name, "description": t.Description, "kind": t.Kind, "params": t.Params})
	}
	for _, n := range facts.Needs {
		needs = append(needs, uiNeed{Tool: n.Tool, Title: orText(n.Title, n.Tool), Want: n.Want, Homepage: n.Homepage, Optional: n.Optional, Purpose: n.Purpose, Devices: 1, Found: 1, CanInstall: true})
	}
	pages := []map[string]any{}
	for _, x := range p.m.UI {
		pages = append(pages, map[string]any{"id": x.ID, "name": x.Name, "dialog": x.Placement == "dialog", "url": uiPrefix + d.token + "/a/" + escapePath(x.Entry)})
	}
	perms := p.m.Permissions
	if perms == nil {
		perms = []string{}
	}
	d.facts = map[string]any{"pages": pages, "needs": needs, "methods": uiPermissions, "problem": p.m.fitsOrbita(),
		"context": map[string]any{"api": pluginAPI, "plugin": map[string]any{"id": p.m.ID, "name": p.m.Name, "version": p.m.Version}, "user": map[string]string{"name": "Разработчик"}, "permissions": perms, "tools": tools, "settings": set, "files": []any{}}}
	for name := range p.byName {
		d.pages = append(d.pages, name)
	}
	return p, nil
}

func (d *pluginDevServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	// Other sites open in the same browser must not get here under a name of
	// their own.
	if r.Host != d.host {
		http.Error(w, "unknown host", http.StatusForbidden)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, uiPrefix+d.token+"/"); ok && (r.Method == "GET" || r.Method == "HEAD") {
		d.page(w, r, rest)
		return
	}
	if r.URL.Path == "/" {
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("X-Frame-Options", "DENY")
		w.Write(pluginDevPage)
		return
	}
	if r.Header.Get("X-Orbita-Dev") == "" { // only the page above can send it
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	reply := func(v any, err error) {
		h.Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			v = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/dev/state":
		d.mu.Lock()
		turn, next := d.turn, d.next
		d.mu.Unlock()
		if r.URL.Query().Get("after") == fmt.Sprint(turn) {
			select {
			case <-next:
			case <-time.After(25 * time.Second):
			case <-r.Context().Done():
				return
			}
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		reply(map[string]any{"turn": d.turn, "error": d.err, "facts": d.facts}, nil)
	case "/dev/files":
		reply(d.list())
	case "/dev/runs":
		out := map[string]any{}
		if d.files != "" {
			if b, err := os.ReadFile(filepath.Join(d.files, devRuns)); err == nil {
				if err := json.Unmarshal(b, &out); err != nil {
					reply(nil, errors.New(devRuns+": "+err.Error()))
					return
				}
			}
		}
		reply(out, nil)
	case "/dev/save":
		if r.Method != "POST" {
			http.Error(w, "POST", http.StatusMethodNotAllowed)
			return
		}
		name, ok := cleanStorePath(r.URL.Query().Get("name"))
		if !ok || name == "" || badPackagePath(name) != "" {
			reply(nil, errors.New("некорректное имя файла"))
			return
		}
		to := filepath.Join(d.temp, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			reply(nil, err)
			return
		}
		f, err := os.Create(to)
		if err == nil {
			_, err = io.Copy(f, r.Body)
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			reply(nil, err)
			return
		}
		info, err := os.Stat(to)
		if err != nil {
			reply(nil, err)
			return
		}
		reply(devFile("new/"+name, info), nil)
	default:
		http.NotFound(w, r)
	}
}

// devFile describes a file. Its ID is where it lies: "own/PATH" in the folder
// with files, "new/PATH" when the page has made it.
func devFile(id string, info fs.FileInfo) uiFile {
	_, name, _ := strings.Cut(id, "/")
	return uiFile{ID: id, Name: path.Base(name), Path: name, Size: info.Size(), Type: strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")), Time: info.ModTime().Unix()}
}

func (d *pluginDevServer) list() ([]uiFile, error) {
	out := []uiFile{}
	for kind, root := range map[string]string{"own": d.files, "new": d.temp} {
		if root == "" {
			continue
		}
		err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() || len(out) >= 5000 {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil || rel == devRuns {
				return err
			}
			info, err := e.Info()
			if err == nil {
				out = append(out, devFile(kind+"/"+filepath.ToSlash(rel), info))
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(out, func(a, b uiFile) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// page sends a file of the plugin (a/) or one the page works with (f/).
func (d *pluginDevServer) page(w http.ResponseWriter, r *http.Request, rest string) {
	kind, name, _ := strings.Cut(rest, "/")
	h := w.Header()
	base := pageBase(r, d.token+"/")
	h.Set("Content-Security-Policy", pagePolicy(base+"a/", base+"f/"))
	h.Set("Access-Control-Allow-Origin", "*") // the frame has no origin
	root := d.folder
	if kind == "f" {
		var where string
		where, name, _ = strings.Cut(name, "/")
		root = map[string]string{"own": d.files, "new": d.temp}[where]
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'self'")
	} else if kind != "a" {
		root = ""
	}
	if kind == "a" && name == "_orbita/v1.js" {
		h.Set("Content-Type", pageTypes[".js"])
		w.Write(pluginSDK)
		return
	}
	mime := pageTypes[strings.ToLower(path.Ext(name))]
	d.mu.Lock()
	packed := slices.Contains(d.pages, name)
	d.mu.Unlock()
	// The same files are missing here as in Orbita: scripts, templates and
	// what does not get into the package.
	if root == "" || kind == "a" && (mime == "" || !packed) {
		http.NotFound(w, r)
		return
	}
	in, err := os.OpenRoot(root)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer in.Close()
	f, err := in.Open(filepath.FromSlash(name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if h.Set("Content-Type", orText(mime, "application/octet-stream")); kind == "a" && strings.HasPrefix(mime, "text/html") {
		b, err := io.ReadAll(io.LimitReader(f, 64<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Write(withSDK(b, uiPrefix+d.token+"/a/_orbita/v1.js"))
		return
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// folderMark changes with the files of the folder.
func folderMark(root string) string {
	var b strings.Builder
	rules := packRules("", packSkip)
	filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil // it goes away while its author works
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return nil
		}
		if out, _ := packed(rules, filepath.ToSlash(rel), e.IsDir()); out {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info, err := e.Info(); err == nil && !e.IsDir() {
			fmt.Fprintln(&b, rel, info.Size(), info.ModTime().UnixNano())
		}
		return nil
	})
	return digest([]byte(b.String()))
}

// pluginDev runs until it is stopped.
func pluginDev(folder, files string, port int, main *runClient, yes bool) error {
	if info, err := os.Stat(folder); err != nil || !info.IsDir() {
		return errors.New("укажите папку плагина")
	}
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	d, err := newPluginDev(folder, files, l.Addr().String())
	if err != nil {
		return err
	}
	defer os.RemoveAll(d.temp)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	fmt.Println("Страницы плагина: http://" + d.host)
	if files == "" {
		fmt.Println("Файлов нет: укажите папку с примерами, -files ПАПКА")
	}
	agreed := []string(nil)
	step := func() {
		p, err := d.load()
		if err != nil {
			log.Print(time.Now().Format("15:04:05 "), "ошибка: ", err)
			return
		}
		defer p.drop()
		fmt.Println(time.Now().Format("15:04:05"), p.m.Name, p.m.Version, p.hash[:12])
		if main != nil {
			if agreed, err = devInstall(main, p, agreed, yes); err != nil {
				log.Print("установка: ", err)
			}
		}
	}
	go func() {
		was := folderMark(folder)
		step()
		for {
			time.Sleep(500 * time.Millisecond)
			now := folderMark(folder)
			if now == was {
				continue
			}
			for { // an editor or a bundler may still be writing
				time.Sleep(300 * time.Millisecond)
				again := folderMark(folder)
				if again == now {
					break
				}
				now = again
			}
			was = now
			step()
		}
	}()
	if err := http.Serve(l, d); ctx.Err() == nil {
		return err
	}
	return nil
}

// devInstall puts the package on Main. The author agrees once; new
// permissions are asked about again. It returns the permissions agreed to.
func devInstall(c *runClient, p *pluginPackage, agreed []string, yes bool) ([]string, error) {
	p.close()
	kept, err := c.program(cleanFile(p.m.ID+".zip"), p.file)
	if err != nil {
		return agreed, err
	}
	var v pluginPreview
	if err := c.work(workRequest{Action: "plugin-preview", Plugin: &pluginRequest{Module: kept.Module}}, &v); err != nil {
		return agreed, err
	}
	cancel := func() { c.work(workRequest{Action: "plugin-cancel", Plugin: &pluginRequest{Token: v.Token}}, new(any)) }
	if v.Problem != "" {
		cancel()
		return agreed, errors.New(v.Problem)
	}
	fresh := slices.DeleteFunc(slices.Clone(p.m.Permissions), func(x string) bool { return slices.Contains(agreed, x) })
	if agreed == nil || len(fresh) > 0 {
		if agreed == nil {
			fmt.Printf("Изменения папки будут устанавливаться на %s без отдельных вопросов.\n", c.base)
			if v.OtherSource != "" {
				fmt.Println("ВНИМАНИЕ: установленный плагин получен из другого источника:", v.OtherSource)
			}
		}
		fmt.Println("Разрешения:", orText(strings.Join(fresh, ", "), "нет"))
		if !yes {
			fmt.Print("Продолжить? [y/N] ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if !slices.Contains([]string{"y", "yes", "д", "да"}, strings.ToLower(strings.TrimSpace(line))) {
				cancel()
				return agreed, errors.New("отменена")
			}
		}
	}
	var out struct{ ID, Version string }
	if err := c.work(workRequest{Action: "plugin-install", Plugin: &pluginRequest{Token: v.Token, Hash: v.Hash, Permissions: v.Manifest.Permissions, OtherSource: true, Dev: true}}, &out); err != nil {
		cancel()
		return agreed, err
	}
	fmt.Println("Установлен", out.ID, out.Version)
	return append(append([]string{}, agreed...), fresh...), nil
}
