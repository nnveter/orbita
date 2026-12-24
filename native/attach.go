package main

// Files a task brings along: a model, a scene, a table that every run needs,
// or, when a folder is processed file by file, the file of this run. The
// agent keeps them in its cache, so a hundred runs on one device download a
// file once. Python packages are prepared the same way.

import (
	"bytes"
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
	maxAttached = 500
	attachLevel = 11 // agents that know attachments, packages and long tasks
	maxTimeout  = 30 * 86400
	filesInBox  = "/input"
)

// Attachment is a stored file placed next to a run under Name.
type Attachment struct {
	File, Name string
	Size       int64
}

var packageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(\[[A-Za-z0-9._,-]+\])?((==|>=|<=|~=|!=|>|<)[A-Za-z0-9.*+!_-]+(,(==|>=|<=|~=|!=|>|<)[A-Za-z0-9.*+!_-]+)*)?$`)

func validPackages(list []string) bool {
	return len(list) <= 100 && !slices.ContainsFunc(list, func(p string) bool { return len(p) > 200 || !packageName.MatchString(p) })
}

// attachments resolves files and folders ("folder:PATH") of the storage. A
// folder keeps its name, so a program sees models/a.bin. Called with q
// locked.
func (q *queue) attachments(ids []string, owner string) ([]Attachment, error) {
	var out []Attachment
	names := map[string]bool{}
	for _, id := range slices.Clone(ids) {
		if list, ok := strings.CutPrefix(id, "files:"); ok {
			ids = append(slices.DeleteFunc(slices.Clone(ids), func(x string) bool { return x == id }), strings.Split(list, ",")...)
		}
	}
	for _, id := range ids {
		files, err := q.datasetFiles(id, owner)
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
			if names[name] {
				return nil, bad("Два приложенных файла называются одинаково: " + name)
			}
			names[name] = true
			out = append(out, Attachment{f.ID, name, f.Size})
			if len(out) > maxAttached {
				return nil, bad(fmt.Sprintf("К задаче можно приложить до %d файлов; упакуйте их в архив", maxAttached))
			}
		}
	}
	return out, nil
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
		files = append(files, Attachment{f.ID, name, f.Size})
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
		(slices.ContainsFunc(q.allAttached(j), func(a Attachment) bool { return a.File == id }) || j.Checkpoint != nil && j.Checkpoint.File == id)
	f := q.storedFile(id)
	var file StoredFile
	if f != nil {
		file = *f
	}
	q.Unlock()
	if !ok {
		http.Error(w, "Нет такой задачи", http.StatusForbidden)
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

func fetchAttached(ctx context.Context, base, key string, node Node, j Job, a Attachment) (string, error) {
	dir, err := cacheEntry("file-"+a.File, func(dir string) error {
		if free, _ := freeDiskMiB(dir); int64(free) < a.Size>>20+512 {
			return fmt.Errorf("для файла %s не хватает места на диске устройства", a.Name)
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
		if err == nil && n != a.Size {
			err = fmt.Errorf("файл %s загружен не целиком", a.Name)
		}
		return err
	})
	return filepath.Join(dir, "data"), err
}

// placeFiles puts the attachments into a folder of this run. Links cost
// nothing; where the file system has none, files are copied.
func placeFiles(ctx context.Context, base, key string, node Node, j Job) (string, func(), error) {
	if len(j.Attach) == 0 {
		return "", func() {}, nil
	}
	dir, err := os.MkdirTemp(workDir("tmp"), "in-*")
	if err != nil {
		return "", nil, err
	}
	drop := func() { os.RemoveAll(dir) }
	for _, a := range j.Attach {
		name, ok := cleanOutputName(a.Name)
		if !ok {
			// A name this system cannot hold, e.g. with ":" on Windows.
			name = strings.Map(func(r rune) rune {
				if strings.ContainsRune(`\:*?"<>|`, r) || r < 32 {
					return '_'
				}
				return r
			}, path.Base(a.Name))
		}
		src, err := fetchAttached(ctx, base, key, node, j, a)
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
		cmd.Env = append(os.Environ(), "PIP_CACHE_DIR="+filepath.Join(workDir("build-cache"), "pip"))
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
