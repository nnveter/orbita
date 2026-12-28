package main

// Scripts in WebAssembly. A device whose owner allows no programs still runs
// JavaScript and Python: the agent starts their interpreter inside the
// sandbox it uses for WASM tasks. The script sees a folder of its own, its
// files and the folder for results; it has no network and starts nothing.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	wsys "github.com/tetratelabs/wazero/sys"
)

// wasmEngine is an interpreter built for WASI. Sum pins the file.
type wasmEngine struct {
	Title, Version, Sum, URL string
	Module                   string // in the archive, "" for a plain module
	Languages                []string
}

// wasmEngines by the name a task carries. QuickJS travels with Main; CPython
// is fetched by Main when it is first needed.
var wasmEngines = map[string]wasmEngine{
	"js": {Title: "QuickJS", Version: "0.19.0", Sum: "bfc10fe54bea5428cc25c90284eefa06e91f48ec57c4c5c2407f838da61d4f22", Languages: []string{"js"}},
	"py": {Title: "CPython", Version: "3.14.11", Sum: "b14b2a33a64ab8b48cc21ab0fcc87d6164de8b60edb174d75a031ccea5112a81",
		URL:    "https://github.com/brettcannon/cpython-wasi-build/releases/download/v3.14.11/python-3.14.11-wasi_sdk-24.zip",
		Module: "python.wasm", Languages: []string{"py"}},
}

//go:embed engines/qjs.wasm
var quickJS []byte

// nodeLike gives scripts written for Node.js what QuickJS has under other
// names: require, process, files and paths.
//
//go:embed engines/node.js
var nodeLike []byte

// engineMark names an engine with its exact build: an agent takes only work
// for the builds it knows.
func engineMark(name string) string { return name + "@" + wasmEngines[name].Sum[:12] }

// engineOf is the engine for a language, "" when there is none.
func engineOf(lang string) string {
	for name, e := range wasmEngines {
		if slices.Contains(e.Languages, lang) {
			return name
		}
	}
	return ""
}

func ownEngines() []string {
	out := []string{}
	for name := range wasmEngines {
		out = append(out, engineMark(name))
	}
	slices.Sort(out)
	return out
}

/* Agent */

var engineCache struct {
	sync.Mutex
	wazero.CompilationCache
}

// compiledEngines keeps machine code of the interpreters on the disk: Python
// takes many seconds to compile.
func compiledEngines() wazero.CompilationCache {
	engineCache.Lock()
	defer engineCache.Unlock()
	if engineCache.CompilationCache == nil {
		c, err := wazero.NewCompilationCacheWithDir(filepath.Join(workDir("code"), "engines"))
		if err != nil {
			c = wazero.NewCompilationCache()
		}
		engineCache.CompilationCache = c
	}
	return engineCache.CompilationCache
}

// openEngine prepares an engine; fetch brings its file, checked by the sum.
func openEngine(name string, fetch func(to string) error) (string, error) {
	e, ok := wasmEngines[name]
	if !ok {
		return "", errors.New("агент не поддерживает среду WebAssembly «" + clip(name, 40) + "»")
	}
	return cacheEntry("wasm-"+e.Sum[:24], func(dir string) error {
		file := filepath.Join(dir, "engine")
		if err := fetch(file); err != nil {
			return err
		}
		if e.Module == "" {
			return nil
		}
		defer os.Remove(file)
		return extract(file, dir, 512)
	})
}

// guestRun is one start of a script in the sandbox.
type guestRun struct {
	engine, engineDir string
	project           string // the folder with the script, only for reading
	entry             string // the script in it
	files             string // files next to the script, only for reading
	scratch, output   string // where it may write
	run               string // the folder of the runner: progress
	env               []string
	mib               int
	most              int64 // bytes it may write
	in                io.Reader
	out, errs         io.Writer
}

func (g guestRun) start(ctx context.Context) error {
	e := wasmEngines[g.engine]
	file := filepath.Join(g.engineDir, "engine")
	if e.Module != "" {
		file = filepath.Join(g.engineDir, e.Module)
	}
	code, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	left := &atomic.Int64{}
	left.Store(g.most)
	var open []*os.Root
	defer func() {
		for _, r := range open {
			r.Close()
		}
	}()
	root := func(dir string) (*os.Root, error) {
		r, err := os.OpenRoot(dir)
		if err == nil {
			open = append(open, r)
		}
		return r, err
	}
	work := &guestFS{left: left}
	if work.up, err = root(g.scratch); err != nil {
		return err
	}
	for _, dir := range []string{g.files, g.project} {
		if dir == "" {
			continue
		}
		r, err := root(dir)
		if err != nil {
			return err
		}
		work.lower = append(work.lower, r)
	}
	conf := wazero.NewFSConfig().(sysfs.FSConfig).WithSysFSMount(work, "/")
	for at, dir := range map[string]string{"/output": g.output, "/run": g.run} {
		if dir == "" {
			continue
		}
		r, err := root(dir)
		if err != nil {
			return err
		}
		conf = conf.(sysfs.FSConfig).WithSysFSMount(&guestFS{up: r, left: left}, at)
	}
	args := []string{"python", "/" + g.entry}
	if g.engine == "js" {
		args = []string{"qjs", "--std", "-I", "/.engine/node.js", "/" + g.entry}
		conf = conf.WithFSMount(oneFile{"node.js", nodeLike}, "/.engine")
	} else {
		r, err := root(g.engineDir)
		if err != nil {
			return err
		}
		conf = conf.WithFSMount(r.FS(), "/.engine")
	}
	mc := wazero.NewModuleConfig().WithArgs(args...).WithStdin(g.in).WithStdout(g.out).WithStderr(g.errs).WithFSConfig(conf).
		WithSysWalltime().WithSysNanotime().WithSysNanosleep().WithRandSource(rand.Reader).WithName("")
	for _, x := range g.env {
		k, v, _ := strings.Cut(x, "=")
		if k != "" && !strings.ContainsRune(x, 0) {
			mc = mc.WithEnv(k, v)
		}
	}
	if g.engine == "py" {
		mc = mc.WithEnv("PYTHONHOME", "/.engine").WithEnv("PYTHONDONTWRITEBYTECODE", "1").WithEnv("PYTHONUTF8", "1")
	}
	pages := uint32(min(max(g.mib-64, 64), 4096) * 16)
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCloseOnContextDone(true).WithMemoryLimitPages(pages).WithCompilationCache(compiledEngines()))
	defer rt.Close(context.Background())
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return err
	}
	_, err = rt.InstantiateWithConfig(ctx, code, mc)
	if err != nil && left.Load() < 0 {
		return fmt.Errorf("программа записала больше %d МиБ, отведённых задаче", g.most>>20)
	}
	var exit *wsys.ExitError
	if errors.As(err, &exit) {
		switch {
		case exit.ExitCode() == 0:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		}
		return exitCode(exit.ExitCode())
	}
	return err
}

// exitCode is how a script in the sandbox ended, told as for any program.
type exitCode uint32

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", uint32(e)) }

/* The files a script sees */

// guestFS shows a folder to write to over folders to read. Everything goes
// through os.Root: neither ".." nor a link leads out of them.
type guestFS struct {
	sys.UnimplementedFS
	up    *os.Root
	lower []*os.Root
	left  *atomic.Int64
}

func guestPath(p string) string {
	if p = strings.TrimPrefix(path.Clean("/"+p), "/"); p == "" {
		return "."
	}
	return p
}

// at is the first folder that has the file.
func (g *guestFS) at(p string) (*os.Root, fs.FileInfo) {
	for _, r := range append([]*os.Root{g.up}, g.lower...) {
		if info, err := r.Stat(p); err == nil {
			return r, info
		}
	}
	return nil, nil
}

func (g *guestFS) OpenFile(p string, flag sys.Oflag, perm fs.FileMode) (sys.File, sys.Errno) {
	p = guestPath(p)
	r, info := g.at(p)
	write := flag&(sys.O_WRONLY|sys.O_RDWR) != 0
	if info != nil && info.IsDir() {
		if write {
			return nil, sys.EISDIR
		}
		at, e := (&sysfs.AdaptFS{FS: r.FS()}).OpenFile(p, sys.O_RDONLY|sys.O_DIRECTORY, 0)
		if e != 0 {
			return nil, e
		}
		return &guestDir{File: at, fs: g, path: p}, 0
	}
	if flag&sys.O_DIRECTORY != 0 && info != nil {
		return nil, sys.ENOTDIR
	}
	if info == nil && flag&sys.O_CREAT == 0 {
		return nil, sys.ENOENT
	}
	if r == nil {
		r = g.up
	}
	how := os.O_RDONLY
	if write {
		if r != g.up {
			if flag&sys.O_TRUNC == 0 { // the given files stay as they are
				return nil, sys.EACCES
			}
			r = g.up
			flag |= sys.O_CREAT
		}
		if d := path.Dir(p); d != "." {
			if _, up := g.at(d); up == nil {
				return nil, sys.ENOENT
			}
			if err := g.up.MkdirAll(d, 0o755); err != nil {
				return nil, sys.UnwrapOSError(err)
			}
		}
		how = os.O_RDWR
		for from, to := range map[sys.Oflag]int{sys.O_CREAT: os.O_CREATE, sys.O_EXCL: os.O_EXCL, sys.O_TRUNC: os.O_TRUNC} {
			if flag&from != 0 {
				how |= to
			}
		}
	}
	if !write {
		return (&sysfs.AdaptFS{FS: r.FS()}).OpenFile(p, sys.O_RDONLY, 0)
	}
	// Opened through the root first: the script made no links, and has no way
	// to make one, but what is checked twice holds.
	f, err := r.OpenFile(p, how, 0o644)
	if err != nil {
		return nil, sys.UnwrapOSError(err)
	}
	f.Close()
	at, e := sysfs.DirFS(r.Name()).OpenFile(p, flag&^(sys.O_CREAT|sys.O_EXCL|sys.O_TRUNC), 0)
	if e != 0 {
		return nil, e
	}
	return &guestFile{File: at, left: g.left}, 0
}

func guestStat(info fs.FileInfo) wsys.Stat_t {
	return wsys.Stat_t{Mode: info.Mode(), Nlink: 1, Size: info.Size(), Atim: info.ModTime().UnixNano(), Mtim: info.ModTime().UnixNano(), Ctim: info.ModTime().UnixNano()}
}

func (g *guestFS) Stat(p string) (wsys.Stat_t, sys.Errno) {
	_, info := g.at(guestPath(p))
	if info == nil {
		return wsys.Stat_t{}, sys.ENOENT
	}
	return guestStat(info), 0
}

func (g *guestFS) Lstat(p string) (wsys.Stat_t, sys.Errno) { return g.Stat(p) }

func (g *guestFS) Mkdir(p string, _ fs.FileMode) sys.Errno {
	p = guestPath(p)
	if _, info := g.at(p); info != nil {
		return sys.EEXIST
	}
	if _, info := g.at(path.Dir(p)); info == nil {
		return sys.ENOENT
	}
	return sys.UnwrapOSError(g.up.MkdirAll(p, 0o755))
}

func (g *guestFS) own(p string) sys.Errno {
	if _, err := g.up.Lstat(p); err == nil {
		return 0
	}
	if _, info := g.at(p); info != nil {
		return sys.EACCES
	}
	return sys.ENOENT
}

func (g *guestFS) Rename(from, to string) sys.Errno {
	from, to = guestPath(from), guestPath(to)
	if e := g.own(from); e != 0 {
		return e
	}
	return sys.UnwrapOSError(g.up.Rename(from, to))
}

func (g *guestFS) Rmdir(p string) sys.Errno  { return g.remove(p) }
func (g *guestFS) Unlink(p string) sys.Errno { return g.remove(p) }
func (g *guestFS) remove(p string) sys.Errno {
	p = guestPath(p)
	if e := g.own(p); e != 0 {
		return e
	}
	return sys.UnwrapOSError(g.up.Remove(p))
}

func (g *guestFS) Utimens(string, int64, int64) sys.Errno { return 0 }

// guestDir lists a folder of all roots at once.
type guestDir struct {
	sys.File
	fs   *guestFS
	path string
	list []sys.Dirent
	read bool
}

func (d *guestDir) Readdir(n int) ([]sys.Dirent, sys.Errno) {
	if !d.read {
		d.read, d.list = true, nil
		seen := map[string]bool{".ready": true}
		for _, r := range append([]*os.Root{d.fs.up}, d.fs.lower...) {
			f, err := r.Open(d.path)
			if err != nil {
				continue
			}
			list, _ := f.ReadDir(-1)
			f.Close()
			for _, x := range list {
				if !seen[x.Name()] {
					seen[x.Name()] = true
					d.list = append(d.list, sys.Dirent{Name: x.Name(), Type: x.Type()})
				}
			}
		}
	}
	if n <= 0 || n > len(d.list) {
		n = len(d.list)
	}
	if n == 0 {
		d.read = false // the end; a reader may begin again
	}
	out := d.list[:n]
	d.list = d.list[n:]
	return out, 0
}

// guestFile counts what is written.
type guestFile struct {
	sys.File
	left *atomic.Int64
}

func (f *guestFile) room(n int64) sys.Errno {
	if f.left.Add(-n) < 0 {
		return sys.EIO
	}
	return 0
}

func (f *guestFile) Write(b []byte) (int, sys.Errno) {
	if e := f.room(int64(len(b))); e != 0 {
		return 0, e
	}
	return f.File.Write(b)
}

func (f *guestFile) Pwrite(b []byte, at int64) (int, sys.Errno) {
	info, e := f.Stat()
	if e != 0 {
		return 0, e
	}
	if e := f.room(int64(len(b)) + max(0, at-info.Size)); e != 0 {
		return 0, e
	}
	return f.File.Pwrite(b, at)
}

func (f *guestFile) Truncate(n int64) sys.Errno {
	info, e := f.Stat()
	if e != 0 {
		return e
	}
	if e := f.room(max(0, n-info.Size)); e != 0 {
		return e
	}
	return f.File.Truncate(n)
}

// oneFile is a folder with a single file.
type oneFile struct {
	name string
	data []byte
}

func (o oneFile) Open(name string) (fs.File, error) {
	switch name {
	case ".":
		return &memFile{Reader: bytes.NewReader(nil), name: ".", dir: true}, nil
	case o.name:
		return &memFile{Reader: bytes.NewReader(o.data), name: o.name, size: int64(len(o.data))}, nil
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

type memFile struct {
	*bytes.Reader
	name string
	size int64
	dir  bool
}

func (f *memFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f *memFile) Close() error               { return nil }
func (f *memFile) Name() string               { return f.name }
func (f *memFile) Size() int64                { return f.size }
func (f *memFile) ModTime() time.Time         { return time.Unix(0, 0) }
func (f *memFile) IsDir() bool                { return f.dir }
func (f *memFile) Sys() any                   { return nil }
func (f *memFile) Mode() fs.FileMode {
	if f.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}

// guestEnv is what a script in the sandbox learns about its run; paths of
// the device become those it sees.
func guestEnv(j Job, files string, run *runner) []string {
	env := []string{"CLUSTER_CPU=1", "CLUSTER_MEMORY_MIB=" + fmt.Sprint(j.MiB), "CLUSTER_PART=" + fmt.Sprint(j.Index), "CLUSTER_TASK=" + j.ID,
		"CLUSTER_OUTPUT=/output", "CLUSTER_TMP=/", "CLUSTER_WASM=1", "HOME=/", "TMPDIR=/", "PYTHONIOENCODING=utf-8", "PYTHONUNBUFFERED=1"}
	if files != "" {
		env = append(env, "CLUSTER_FILES=/")
		if j.PerFile {
			env = append(env, "CLUSTER_INPUT_FILE=/"+strings.TrimPrefix(j.Input, "/"))
		}
	}
	for k, v := range j.Env {
		env = append(env, k+"="+v)
	}
	for k, v := range j.SecretEnv {
		env = append(env, k+"="+v)
	}
	if run != nil {
		for _, x := range run.env(run.dir) {
			if k, v, _ := strings.Cut(x, "="); strings.HasPrefix(v, run.dir) {
				env = append(env, k+"=/run"+filepath.ToSlash(strings.TrimPrefix(v, run.dir)))
			}
		}
	}
	return env
}

// runScript runs a script of a task in the sandbox.
func runScript(ctx context.Context, run *runner, j Job, in io.Reader, out, errs io.Writer, node Node, outDir, files string) error {
	m, err := acquireModule(ctx, run.base, run.key, node, j)
	if err != nil {
		return networkError{err}
	}
	defer releaseModule(m)
	dir, err := unpack(m, j.File, j.caps().UnpackMiB)
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, filepath.FromSlash(j.Folder))
	engine, err := openEngine(j.Engine, func(to string) error { return fetchEngine(ctx, run.base, run.key, node, j.Engine, to) })
	if err != nil {
		return networkError{err}
	}
	entry := j.File
	if j.Entry != "" {
		entry = j.Entry
	}
	tmp, err := os.MkdirTemp(workDir("tmp"), "wasm-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	e := wasmEngines[j.Engine]
	run.sys("Программа выполняется в WebAssembly: %s %s", e.Title, e.Version)
	most := bytesOf(j.DiskMiB)
	if most == 0 {
		most = 1 << 30
	}
	began := time.Now()
	stop := run.watch(func() (float64, float64) { return time.Since(began).Seconds(), 0 }, tmp, outDir)
	defer stop()
	return guestRun{engine: j.Engine, engineDir: engine, project: dir, entry: entry, files: files, scratch: tmp, output: outDir, run: run.dir,
		env: guestEnv(j, files, run), mib: j.MiB, most: most, in: in, out: out, errs: errs}.start(ctx)
}

// fetchEngine takes an interpreter from Main.
func fetchEngine(ctx context.Context, base, key string, node Node, name, to string) error {
	b, err := json.Marshal(Poll{Node: node})
	if err != nil {
		return err
	}
	sum := wasmEngines[name].Sum
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/engine?name="+name+"&sum="+sum, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
		return errors.New("среда WebAssembly не получена: " + strings.TrimSpace(string(text)))
	}
	f, err := os.Create(to)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != sum {
		err = errors.New("контрольная сумма среды WebAssembly не совпадает")
	}
	return err
}
