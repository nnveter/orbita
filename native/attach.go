package main

// Files a task brings along: a model, a scene, a table that every run needs,
// or, when a folder is processed file by file, the file of this run. The
// agent keeps them in its cache, so a hundred runs on one device download a
// file once. Python packages are prepared the same way.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	attachLevel = 11                // agents that know attachments, packages and long tasks
	maxTimeout  = 100 * 365 * 86400 // in nanoseconds an int64 holds 292 years
	filesInBox  = "/input"
	// attachReserve is what must stay free on a device besides a file, in MiB.
	attachReserve = 512
	noRoomText    = "не хватает места на диске устройства"
)

// Attachment is a stored file placed next to a run under Name.
type Attachment struct {
	File, Name string
	Size       int64
	// Stream: the program reads ranges of it (stream.go), nothing is copied.
	Stream bool `json:",omitempty"`
	// Until is about where the run stops reading: nothing past it is fetched
	// ahead.
	Until int64 `json:",omitempty"`
	// Remote: the file is read from a connected bucket.
	Remote bool `json:",omitempty"`
}

var packageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(\[[A-Za-z0-9._,-]+\])?((==|>=|<=|~=|!=|>|<)[A-Za-z0-9.*+!_-]+(,(==|>=|<=|~=|!=|>|<)[A-Za-z0-9.*+!_-]+)*)?$`)

// npmName is a package of npm with a version or a range of them.
var npmName = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][A-Za-z0-9._-]*(@[A-Za-z0-9^~<>=*][A-Za-z0-9.^~<>=*+_-]*)?$`)

func validPackages(list []string, lang string) bool {
	if lang == "js" || lang == "ts" {
		return len(list) <= 100 && !slices.ContainsFunc(list, func(p string) bool { return len(p) > 200 || !npmName.MatchString(p) })
	}
	return len(list) <= 100 && !slices.ContainsFunc(list, func(p string) bool { return len(p) > 200 || !packageName.MatchString(p) })
}

// attachments resolves files and folders ("folder:PATH") of the storage. A
// folder keeps its name, so a program sees models/a.bin. Called with q
// locked.
func (q *queue) attachments(ids []string, owner string) ([]Attachment, error) {
	return q.attachmentsAt(ids, owner, false)
}

// attachmentsAt serves chains with earlier: it also takes files replaced
// since, for a chain that began with a version goes on with it, and files of
// one name get folders of their own (apart).
func (q *queue) attachmentsAt(ids []string, owner string, earlier bool) ([]Attachment, error) {
	var out []Attachment
	names := map[string]bool{}
	for _, id := range slices.Clone(ids) {
		if list, ok := strings.CutPrefix(id, "files:"); ok {
			ids = append(slices.DeleteFunc(slices.Clone(ids), func(x string) bool { return x == id }), strings.Split(list, ",")...)
		}
	}
	for _, id := range ids {
		files, err := q.datasetFiles(id, owner)
		if f := q.storedFile(id); err != nil && earlier && f != nil && f.Superseded > 0 && f.Deleted == 0 && (owner == "" || q.visible(*f, &owner)) {
			files, err = []StoredFile{*f}, nil
		}
		if err != nil {
			return nil, err
		}
		base := ""
		if p, ok := strings.CutPrefix(id, "folder:"); ok {
			p, _ = cleanStorePath(p)
			base = parentOf(p)
		}
		for _, f := range files {
			name := path.Base(f.Name)
			if strings.HasPrefix(id, "folder:") {
				name = strings.TrimPrefix(strings.TrimPrefix(f.Name, base), "/")
			}
			if names[name] && !earlier {
				return nil, bad("Имена приложенных файлов совпадают: " + name)
			}
			names[name] = true
			out = append(out, Attachment{File: f.ID, Name: name, Size: f.Size, Remote: f.Remote != nil})
		}
	}
	if earlier {
		out = q.apart(out)
	}
	return out, nil
}

// apart gives files that share a name folders of their own, all of them, so
// none depends on the order: stage/part/name for a result of a part, else the
// ID of the file. A program finds a file by its ID in CLUSTER_FILES_MAP
// whatever it is called. Called with q locked.
func (q *queue) apart(list []Attachment) []Attachment {
	many := map[string]int{}
	for _, a := range list {
		many[strings.ToLower(a.Name)]++ // one name on many devices
	}
	if len(many) == len(list) {
		return list
	}
	from := map[string]string{}
	for i := range q.Jobs {
		root := &q.Jobs[i]
		if root.Parent != "" || root.Chain == "" || len(root.Outputs) == 0 {
			continue
		}
		var ids map[int]string
		for _, o := range root.Outputs {
			if ids == nil {
				ids = map[int]string{}
				for at := range q.Jobs {
					p := &q.Jobs[at]
					if p.Parent == root.ID && p.Spec == "" {
						ids[p.Index] = p.partID() + "/"
					}
				}
			}
			from[o.File] = root.Stage + "/" + ids[o.Part]
		}
	}
	out, used := slices.Clone(list), map[string]bool{}
	for i, a := range out {
		if many[strings.ToLower(a.Name)] > 1 {
			folder := from[a.File]
			if folder == "" || used[strings.ToLower(folder+a.Name)] {
				folder = "file-" + a.File + "/"
			}
			out[i].Name = folder + a.Name
		}
		used[strings.ToLower(out[i].Name)] = true
	}
	return out
}

// fileRuns makes a run of every whole file of a folder: images, videos and
// archives must not be cut at line breaks. Called with q locked.
func (q *queue) fileRuns(dataset, owner string) (inputs []string, files []Attachment, err error) {
	list, err := q.datasetFiles(dataset, owner)
	if err != nil {
		return nil, nil, err
	}
	base := ""
	if p, ok := strings.CutPrefix(dataset, "folder:"); ok {
		base, _ = cleanStorePath(p)
	}
	for _, f := range list {
		name := path.Base(f.Name)
		if base != "" {
			name = strings.TrimPrefix(strings.TrimPrefix(f.Name, base), "/")
		}
		inputs = append(inputs, name)
		files = append(files, Attachment{File: f.ID, Name: name, Size: f.Size, Remote: f.Remote != nil})
	}
	return
}

// allAttached is what a run gets: the files of its task and its own.
func (q *queue) allAttached(j Job) []Attachment {
	if j.Parent == "" {
		return j.Attach
	}
	root, _ := q.find(j.Parent)
	return append(slices.Clone(root.Attach), j.Attach...)
}

// serveAttached streams a file to the agent that runs a task with it.
func (q *queue) serveAttached(w http.ResponseWriter, r *http.Request, key string) {
	session, id := r.Header.Get("X-Orbita-Session"), r.URL.Query().Get("file")
	q.Lock()
	j, ok := q.find(r.URL.Query().Get("job"))
	ok = ok && q.leases[j.ID].Owner == session && q.nodes[session].Key == key &&
		(slices.ContainsFunc(q.allAttached(j), func(a Attachment) bool { return a.File == id }) || j.Slice != nil && j.Slice.File == id || j.Checkpoint != nil && j.Checkpoint.File == id)
	f := q.storedFile(id)
	var file StoredFile
	if f != nil {
		file = *f
	}
	q.Unlock()
	if !ok {
		http.Error(w, "Задача не найдена", http.StatusForbidden)
		return
	}
	if f == nil {
		http.Error(w, "Файл удалён из хранилища", http.StatusNotFound)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/octet-stream")
	rd := q.openFile(file)
	defer rd.Close()
	http.ServeContent(w, r, "", time.Time{}, rd)
}

/* Agent */

var cacheLocks sync.Map // cache entry -> *sync.Mutex

func lockEntry(name string) func() {
	v, _ := cacheLocks.LoadOrStore(name, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// cacheEntry fills workDir("code")/name once; the cache cleaner removes it
// after a week without use.
func cacheEntry(name string, fill func(dir string) error) (string, error) {
	defer lockEntry(name)()
	dir := filepath.Join(workDir("code"), name)
	if _, err := os.Stat(filepath.Join(dir, ".ready")); err == nil {
		touch(dir)
		return dir, nil
	}
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	err := fill(dir)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, ".ready"), nil, 0o644)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// keptFiles are the attached files in the cache, the largest first: Main
// need not find room for them. Read again at most every few seconds.
var keptFiles = func() func() []string {
	var at time.Time
	var list []string
	return func() []string {
		if time.Since(at) < 10*time.Second {
			return list
		}
		at = time.Now()
		type kept struct {
			id   string
			size int64
		}
		var all []kept
		entries, _ := os.ReadDir(workDir("code"))
		for _, e := range entries {
			id, ok := strings.CutPrefix(e.Name(), "file-")
			if !ok || !fileExists(filepath.Join(workDir("code"), e.Name(), ".ready")) {
				continue
			}
			if info, err := os.Stat(filepath.Join(workDir("code"), e.Name(), "data")); err == nil {
				all = append(all, kept{id, info.Size()})
			}
		}
		slices.SortFunc(all, func(a, b kept) int { return cmp.Or(cmp.Compare(b.size, a.size), strings.Compare(a.id, b.id)) })
		list = nil
		for _, k := range all[:min(len(all), 200)] {
			list = append(list, k.id)
		}
		return list
	}
}()

func fetchAttached(ctx context.Context, base, key string, node Node, j Job, a Attachment, run *runner) (string, error) {
	dir, err := cacheEntry("file-"+a.File, func(dir string) error {
		if free, _ := freeDiskMiB(dir); int64(free) < a.Size>>20+attachReserve {
			return fmt.Errorf("для файла %s "+noRoomText, a.Name)
		}
		if a.Remote && run != nil {
			f, err := os.OpenFile(filepath.Join(dir, "data"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			err = run.attachedRange(ctx, a).download(f)
			if e := f.Close(); err == nil {
				err = e
			}
			return err
		}
		req, err := http.NewRequestWithContext(ctx, "GET", base+"/storage/attached?job="+j.ID+"&file="+url.QueryEscape(a.File), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Orbita-Name", node.Name)
		req.Header.Set("X-Orbita-Session", node.Session)
		resp, err := streamClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			return fmt.Errorf("файл %s: %s", a.Name, bytes.TrimSpace(msg))
		}
		f, err := os.OpenFile(filepath.Join(dir, "data"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, resp.Body)
		if e := f.Close(); err == nil {
			err = e
		}
		if run != nil {
			run.net.in.Add(n)
		}
		if err == nil && n != a.Size {
			err = fmt.Errorf("файл %s загружен не целиком", a.Name)
		}
		return err
	})
	return filepath.Join(dir, "data"), err
}

// localName is the path of an attached file next to a run.
func localName(name string) string {
	if clean, ok := cleanOutputName(name); ok {
		return clean
	}
	// A name this system cannot hold, e.g. with ":" on Windows.
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(`\:*?"<>|`, r) || r < 32 {
			return '_'
		}
		return r
	}, path.Base(name))
}

// placeFiles puts the attachments into a folder of this run. Links cost
// nothing; where the file system has none, files are copied.
func placeFiles(ctx context.Context, base, key string, node Node, j Job, run *runner) (string, func(), error) {
	// Containers cannot reach the loopback of the agent: they get whole files.
	whole := slices.DeleteFunc(slices.Clone(j.Attach), func(a Attachment) bool { return a.Stream && j.Kind != "image" })
	if len(whole) == 0 {
		return "", func() {}, nil
	}
	dir, err := os.MkdirTemp(workDir("tmp"), "in-*")
	if err != nil {
		return "", nil, err
	}
	drop := func() { os.RemoveAll(dir) }
	for _, a := range whole {
		name := localName(a.Name)
		src, err := fetchAttached(ctx, base, key, node, j, a, run)
		if err == nil {
			dest := filepath.Join(dir, filepath.FromSlash(name))
			os.MkdirAll(filepath.Dir(dest), 0o755)
			if err = os.Link(src, dest); err != nil {
				err = copyFile(src, dest)
			}
		}
		if err != nil {
			drop()
			return "", nil, err
		}
	}
	return dir, drop, nil
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if e := out.Close(); err == nil {
		err = e
	}
	return err
}

// preparePackages installs Python packages once per set and returns the
// folder for PYTHONPATH. "requirements.txt" stands for that file of the
// project.
func preparePackages(ctx context.Context, list []string, project, py string, out io.Writer) (string, error) {
	if len(list) == 0 {
		return "", nil
	}
	list = slices.Clone(list)
	sort.Strings(list)
	h := sha256.New()
	fmt.Fprintln(h, output(5*time.Second, py, "-c", "import sys,platform;print(sys.version_info[:2],platform.machine())"))
	args := []string{"-m", "pip", "install", "--quiet", "--disable-pip-version-check", "--no-input"}
	for _, p := range list {
		if p == "requirements.txt" {
			b, err := os.ReadFile(filepath.Join(project, p))
			if err != nil {
				return "", errors.New("в архиве проекта нет requirements.txt")
			}
			h.Write(b)
			args = append(args, "-r", filepath.Join(project, p))
			continue
		}
		fmt.Fprintln(h, p)
		args = append(args, p)
	}
	return cacheEntry("pip-"+hex.EncodeToString(h.Sum(nil))[:24], func(dir string) error {
		cmd := exec.CommandContext(ctx, py, append(args, "--target", dir)...)
		var log bytes.Buffer
		cmd.Stdout, cmd.Stderr = &log, &log
		cmd.WaitDelay = 2 * time.Second
		cmd.Env = append(cleanEnviron(), "PIP_CACHE_DIR="+filepath.Join(workDir("build-cache"), "pip"))
		if err := isolate(cmd, []string{project}, dir, workDir("build-cache")); err != nil {
			return err
		}
		if err := runLow(cmd); err != nil {
			out.Write(log.Bytes())
			return fmt.Errorf("не удалось установить библиотеки Python (%s): %w", strings.Join(list, ", "), err)
		}
		return nil
	})
}

// fileEnv tells a program where its files are.
func fileEnv(j Job, dir string) []string {
	if dir == "" {
		return nil
	}
	env := []string{"CLUSTER_FILES=" + dir}
	if j.PerFile {
		env = append(env, "CLUSTER_INPUT_FILE="+filepath.Join(dir, filepath.FromSlash(j.Input)))
	}
	return env
}

// copyTo copies a file with a mode of its own.
func copyTo(from, to string, mode os.FileMode) error {
	if err := copyFile(from, to); err != nil {
		return err
	}
	return os.Chmod(to, mode)
}
