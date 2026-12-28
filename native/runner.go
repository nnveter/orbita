package main

// One run on a device: its log, what the program reports about itself, the
// resources it took and its checkpoints. A program talks through files, so
// any language can: it appends JSON lines to CLUSTER_PROGRESS.
//
//	{"progress": 0.4, "step": "эпоха 3", "message": "…", "metrics": {"loss": 0.12}}
//	{"checkpoint": "0003"}     a finished folder inside CLUSTER_CHECKPOINTS
//	{"file": "report.csv"}     send this file of CLUSTER_OUTPUT at once
//	{"redo": ["000003"]}       with a failure: parts whose results are unusable

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxRunLog    = 8 << 20 // of one attempt, on Main
	maxMetrics   = 50
	controlInBox = "/orbita"
)

// runUse is what a run took. Zero means unknown.
type runUse struct {
	CPUSeconds float64 `json:",omitempty"`
	PeakMiB    float64 `json:",omitempty"`
	GPUPeakMiB int     `json:",omitempty"`
	DiskMiB    float64 `json:",omitempty"`
	PrepareMS  int64   `json:",omitempty"` // files, libraries and setup
	// NetInMiB came over the network for the run, NetOutMiB are its files.
	NetInMiB  float64 `json:",omitempty"`
	NetOutMiB float64 `json:",omitempty"`
}

// logLine is a line of the log of a run.
type logLine struct {
	T int64  `json:"t"`           // milliseconds
	S string `json:"s"`           // out, err, sys or event
	M string `json:"m,omitempty"` // text
	// D is the event of a program.
	D json.RawMessage `json:"d,omitempty"`
}

// report is what a program said last.
type runReport struct {
	Progress *float64           `json:"progress,omitempty"`
	Step     string             `json:"step,omitempty"`
	Message  string             `json:"message,omitempty"`
	Metrics  map[string]float64 `json:"metrics,omitempty"`
}

type runner struct {
	base, key string
	node      Node
	j         Job
	dir       string // control files
	outDir    string
	mask      func(string) string

	mu      sync.Mutex
	lines   []logLine
	size    int
	last    runReport
	fresh   bool // last was not sent yet
	use     runUse
	errTail string
	sent    []string // output files already sent
	noLog   bool     // Main is older than this agent
	redo    []string // parts to send back
	net     moved
	streams []string // addresses of files read in ranges
	old     *logStream

	stop chan struct{}
	wg   sync.WaitGroup
	// events guards pos and part: the loop and the end of a task both read.
	events sync.Mutex
	pos    int64 // read of the events file
	part   []byte
}

func startRunner(base, key string, node Node, j Job, outDir string) (*runner, error) {
	dir, err := os.MkdirTemp(workDir("tmp"), "ctl-*")
	if err != nil {
		return nil, err
	}
	os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o644)
	os.Chmod(dir, 0o777) // a container may run as another user
	for _, d := range []string{"checkpoints", "restore"} {
		os.Mkdir(filepath.Join(dir, d), 0o777)
		os.Chmod(filepath.Join(dir, d), 0o777)
	}
	if f, err := os.OpenFile(filepath.Join(dir, "progress"), os.O_CREATE|os.O_WRONLY, 0o666); err == nil {
		f.Close()
		os.Chmod(filepath.Join(dir, "progress"), 0o666)
	}
	if j.ParamFile != "" {
		at := filepath.Join(dir, "params.json")
		if err := os.WriteFile(at, []byte(j.ParamFile), 0o644); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		os.Chmod(at, 0o644)
	}
	r := &runner{base: base, key: key, node: node, j: j, dir: dir, outDir: outDir, stop: make(chan struct{}), mask: func(s string) string { return s }}
	if len(j.SecretEnv) > 0 {
		rep, _ := secretReplacer(j.SecretEnv)
		r.mask = rep.Replace
	}
	r.wg.Add(1)
	go r.loop()
	return r, nil
}

// env tells a program where to talk. dir is the control folder as it sees it.
func (r *runner) env(dir string) []string {
	at := func(name string) string {
		if dir == controlInBox {
			return dir + "/" + name
		}
		return filepath.Join(dir, name)
	}
	out := []string{"CLUSTER_PROGRESS=" + at("progress")}
	if len(r.j.Attach) > 0 {
		out = append(out, "CLUSTER_FILES_MAP="+at("files.json"))
	}
	if r.j.ParamFile != "" {
		out = append(out, "CLUSTER_PARAMS="+at("params.json"))
	}
	if r.j.Checkpoints {
		out = append(out, "CLUSTER_CHECKPOINTS="+at("checkpoints"))
		if r.j.Checkpoint != nil {
			out = append(out, "CLUSTER_RESTORE="+at("restore"))
		}
	}
	return out
}

// mapFiles writes where the files of the run are, by their IDs: a path inside
// CLUSTER_FILES, or the address of a file read in ranges. Names may repeat or
// change in the storage, IDs do not.
func (r *runner) mapFiles() {
	if len(r.j.Attach) == 0 {
		return
	}
	urls := map[string]string{}
	for _, e := range r.streams {
		if list, ok := strings.CutPrefix(e, "CLUSTER_STREAMS="); ok {
			json.Unmarshal([]byte(list), &urls)
		}
	}
	out := map[string]string{}
	for _, a := range r.j.Attach {
		if at := urls[a.Name]; a.Stream && at != "" {
			out[a.File] = at
		} else {
			out[a.File] = localName(a.Name)
		}
	}
	b, _ := json.Marshal(out)
	os.WriteFile(filepath.Join(r.dir, "files.json"), b, 0o644)
}

func (r *runner) sys(format string, args ...any) { r.add("sys", fmt.Sprintf(format, args...)) }

func (r *runner) add(stream, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.put(logLine{T: time.Now().UnixMilli(), S: stream, M: text})
}

// put keeps a line until it is sent. While Main is away the oldest lines go.
func (r *runner) put(l logLine) {
	r.size += len(l.M) + len(l.D) + 40
	r.lines = append(r.lines, l)
	for r.size > 2<<20 && len(r.lines) > 1 {
		r.size -= len(r.lines[0].M) + len(r.lines[0].D) + 40
		r.lines = r.lines[1:]
	}
}

// lineWriter cuts a stream into lines for the log and passes the text on.
type lineWriter struct {
	r      *runner
	stream string
	next   io.Writer
	mask   *maskWriter
	buf    []byte
}

func (r *runner) writer(stream string, next io.Writer) *lineWriter {
	w := &lineWriter{r: r, stream: stream, next: next}
	if len(r.j.SecretEnv) > 0 {
		w.mask = newMask(r.j.SecretEnv, w.take)
	}
	return w
}

func (w *lineWriter) Write(b []byte) (int, error) {
	if w.mask != nil {
		return w.mask.Write(b)
	}
	w.take(b)
	return len(b), nil
}

func (w *lineWriter) take(b []byte) {
	if w.next != nil {
		w.next.Write(b)
	}
	w.buf = append(w.buf, b...)
	for {
		i := bytes.IndexAny(w.buf, "\n\r")
		if i < 0 && len(w.buf) < 8<<10 {
			return
		}
		if i < 0 {
			i = 8 << 10
			w.line(w.buf[:i])
			w.buf = w.buf[i:]
			continue
		}
		w.line(w.buf[:i])
		if w.buf[i] == '\r' && i+1 < len(w.buf) && w.buf[i+1] == '\n' {
			i++
		}
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) line(b []byte) {
	if len(b) == 0 {
		return
	}
	text := strings.ToValidUTF8(string(b), "?")
	w.r.add(w.stream, text)
	if w.stream == "err" && strings.TrimSpace(text) != "" {
		w.r.mu.Lock()
		w.r.errTail = strings.TrimSpace(text)
		w.r.mu.Unlock()
	}
}

func (w *lineWriter) flush() {
	if w.mask != nil {
		w.mask.flush()
	}
	if len(w.buf) > 0 {
		w.line(w.buf)
		w.buf = nil
	}
}

func (r *runner) loop() {
	defer r.wg.Done()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			r.readEvents()
			r.flush()
		case <-r.stop:
			r.readEvents()
			r.flush()
			return
		}
	}
}

// close sends what is left and removes the control files.
func (r *runner) close() {
	close(r.stop)
	r.wg.Wait()
	if r.old != nil {
		r.old.Close()
	}
	os.RemoveAll(r.dir)
}

var metricName = regexp.MustCompile(`^[\p{L}0-9_./ -]{1,60}$`)

// sentFiles reads the last events and lists the output files sent for them.
func (r *runner) sentFiles() []string {
	r.readEvents()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

// readEvents takes new lines of the events file.
func (r *runner) readEvents() {
	r.events.Lock()
	defer r.events.Unlock()
	f, err := os.Open(filepath.Join(r.dir, "progress"))
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(r.pos, io.SeekStart); err != nil {
		return
	}
	b, _ := io.ReadAll(io.LimitReader(f, 4<<20))
	r.pos += int64(len(b))
	r.part = append(r.part, b...)
	for {
		i := bytes.IndexByte(r.part, '\n')
		if i < 0 {
			if len(r.part) > 64<<10 {
				r.part = nil
			}
			return
		}
		line := r.part[:i]
		r.part = r.part[i+1:]
		r.event(line)
	}
}

func (r *runner) event(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	var e struct {
		runReport
		Checkpoint, File string
		Redo             []string
	}
	if err := json.Unmarshal(line, &e); err != nil {
		r.sys("Нераспознанная строка в CLUSTER_PROGRESS: %s", clipName(string(line), 200))
		return
	}
	if len(e.Redo) > 0 {
		if validRedo(e.Redo) {
			r.mu.Lock()
			r.redo = e.Redo
			r.mu.Unlock()
			r.sys("Непригодные части: %s", clipName(strings.Join(e.Redo, ", "), 500))
		} else {
			r.sys("В redo ожидаются id частей манифеста")
		}
	}
	if e.File != "" {
		if err := r.sendFile(e.File); err != nil {
			r.sys("Файл %s не отправлен: %v", clipName(e.File, 200), err)
		}
	}
	if e.Checkpoint != "" {
		if err := r.sendCheckpoint(e.Checkpoint); err != nil {
			r.sys("Контрольная точка %s не сохранена: %v", clipName(e.Checkpoint, 100), err)
		} else {
			r.sys("Контрольная точка %s сохранена", clipName(e.Checkpoint, 100))
		}
	}
	e.Step, e.Message = r.mask(clipName(e.Step, 200)), r.mask(clipName(e.Message, 1000))
	for k, v := range e.Metrics {
		if !metricName.MatchString(k) || v != v || len(e.Metrics) > maxMetrics {
			delete(e.Metrics, k)
		}
	}
	if e.Progress == nil && e.Step == "" && e.Message == "" && len(e.Metrics) == 0 {
		return
	}
	if e.Progress != nil {
		p := max(0, min(1, *e.Progress))
		e.Progress = &p
	}
	data, _ := json.Marshal(e.runReport)
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.Progress != nil {
		r.last.Progress = e.Progress
	}
	if e.Step != "" {
		r.last.Step = e.Step
	}
	if e.Message != "" {
		r.last.Message = e.Message
	}
	for k, v := range e.Metrics {
		if r.last.Metrics == nil {
			r.last.Metrics = map[string]float64{}
		}
		if len(r.last.Metrics) < maxMetrics {
			r.last.Metrics[k] = v
		}
	}
	r.fresh = true
	r.put(logLine{T: time.Now().UnixMilli(), S: "event", D: data})
}

func (r *runner) post(ctx context.Context, path string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", r.base+path, body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("X-Orbita-Name", r.node.Name)
	req.Header.Set("X-Orbita-Session", r.node.Session)
	return streamClient.Do(req)
}

// flush sends lines and the last report to Main.
func (r *runner) flush() {
	r.mu.Lock()
	lines, off := r.lines, r.noLog
	r.lines, r.size = nil, 0
	var rep []byte
	if r.fresh && !off {
		x := struct {
			runReport
			Use runUse `json:"use"`
		}{r.last, r.used()}
		rep, _ = json.Marshal(x)
		r.fresh = false
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for len(lines) > 0 && !off {
		var b bytes.Buffer
		n := 0
		for ; n < len(lines) && b.Len() < 192<<10; n++ {
			x, _ := json.Marshal(lines[n])
			b.Write(x)
			b.WriteByte('\n')
		}
		resp, err := r.post(ctx, "/run/log?job="+r.j.ID, &b, int64(b.Len()))
		if err != nil {
			r.mu.Lock() // try again with the next lines
			r.lines = append(slices.Clone(lines), r.lines...)
			for _, l := range lines {
				r.size += len(l.M) + len(l.D) + 40
			}
			r.mu.Unlock()
			return
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
			off = true
			r.mu.Lock()
			r.noLog = true
			if r.j.Parent == "" {
				r.old = newLogStream(r.base, r.key, r.node, "job="+r.j.ID+"&kind=run")
			}
			r.mu.Unlock()
			break
		}
		lines = lines[n:]
	}
	if off && r.old != nil {
		for _, l := range lines {
			if l.S == "out" || l.S == "err" {
				r.old.Write([]byte(l.M + "\n"))
			}
		}
	}
	if rep != nil {
		if resp, err := r.post(ctx, "/run/report?job="+r.j.ID, bytes.NewReader(rep), int64(len(rep))); err == nil {
			resp.Body.Close()
		}
	}
}

func (r *runner) sendFile(name string) error {
	rel, ok := cleanOutputName(filepath.ToSlash(name))
	if !ok || r.outDir == "" {
		return errors.New("имя файла внутри папки результата")
	}
	p := filepath.Join(r.outDir, filepath.FromSlash(rel))
	if info, err := os.Lstat(p); err != nil || !info.Mode().IsRegular() {
		return errors.New("файл не найден в папке результата")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	r.sentBytes(p)
	if err := uploadOutput(ctx, r.base, r.key, r.node, r.j, rel, p); err != nil {
		return err
	}
	r.mu.Lock()
	r.sent = append(r.sent, rel)
	r.mu.Unlock()
	return nil
}

/* Checkpoints */

func (r *runner) sendCheckpoint(name string) error {
	if !r.j.Checkpoints {
		return errors.New("для задачи не включены контрольные точки")
	}
	if name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return errors.New("некорректное имя")
	}
	src := filepath.Join(r.dir, "checkpoints", name)
	if _, err := os.Lstat(src); err != nil {
		return errors.New("папка не найдена")
	}
	tmp := src + ".zip.tmp"
	defer os.Remove(tmp)
	defer os.RemoveAll(src) // it is on Main, or lost either way
	if err := zipDir(src, tmp); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	defer f.Close()
	info, _ := f.Stat()
	if most := r.j.caps().CheckpointMiB; info.Size() > bytesOf(most) {
		return fmt.Errorf("больше %d МиБ", most)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	resp, err := r.post(ctx, "/run/checkpoint?job="+r.j.ID+"&name="+url.QueryEscape(name), f, info.Size())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return errors.New(strings.TrimSpace(string(msg)))
	}
	return nil
}

// zipDir packs a folder, or one file, keeping regular files only.
func zipDir(src, dest string) error {
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	z := zip.NewWriter(out)
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if p == src {
			rel = filepath.Base(src)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		w, err := z.CreateHeader(&zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Store})
		if err == nil {
			_, err = io.Copy(w, in)
		}
		return err
	})
	if e := z.Close(); err == nil {
		err = e
	}
	if e := out.Close(); err == nil {
		err = e
	}
	return err
}

// restore brings the last checkpoint for the program to go on from.
func (r *runner) restore(ctx context.Context) error {
	c := r.j.Checkpoint
	if !r.j.Checkpoints || c == nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", r.base+"/storage/attached?job="+r.j.ID+"&file="+url.QueryEscape(c.File), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	req.Header.Set("X-Orbita-Name", r.node.Name)
	req.Header.Set("X-Orbita-Session", r.node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return networkError{err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return networkError{fmt.Errorf("контрольная точка недоступна: %s", resp.Status)}
	}
	file := filepath.Join(r.dir, "restore.zip")
	defer os.Remove(file)
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return networkError{err}
	}
	z, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	if err := extractFiles(z.File, filepath.Join(r.dir, "restore"), false, 0); err != nil {
		return err
	}
	filepath.WalkDir(filepath.Join(r.dir, "restore"), func(p string, d fs.DirEntry, err error) error {
		if err == nil {
			os.Chmod(p, 0o777)
		}
		return nil
	})
	r.sys("Продолжение с контрольной точки %s (%s)", c.Name, time.Unix(c.At, 0).Format("02.01 15:04:05"))
	return nil
}

/* Failures */

// networkError and environmentError mark failures that are not the
// program's own.
type networkError struct{ error }
type environmentError struct{ error }

func (e networkError) Unwrap() error     { return e.error }
func (e environmentError) Unwrap() error { return e.error }

var noMemory = regexp.MustCompile(`(?i)\bMemoryError\b|out of memory|cannot allocate memory|std::bad_alloc|No space left on device|not enough space on the disk|Not enough memory resources|WinError 1455|WinError 8\b|paging file is too small`)
var noModule = regexp.MustCompile(`ModuleNotFoundError|Cannot find module|command not found|is not recognized as an internal|error while loading shared libraries`)

// failureKind sorts an error by who has to do something about it.
func failureKind(err error, output string, timeout bool) string {
	var net networkError
	var place environmentError
	var exit *exec.ExitError
	switch {
	case err == nil:
		return ""
	case timeout || errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &net):
		return "network"
	case errors.As(err, &place), errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrPermission):
		return "environment"
	case errors.As(err, &exit):
		code := exit.ExitCode()
		tail := output
		if len(tail) > 4096 {
			tail = tail[len(tail)-4096:]
		}
		switch {
		case code == 137 || noMemory.MatchString(tail):
			return "resources"
		case code == 125 || code == 126 || code == 127 || noModule.MatchString(tail):
			return "environment"
		}
	case noMemory.MatchString(err.Error()), strings.Contains(err.Error(), noRoomText):
		return "resources"
	}
	return "program"
}

/* Preparing a project */

// prepareProject unpacks a program and runs its setup once per version of
// the code, system, interpreter and owner. It returns the working folder.
func (r *runner) prepareProject(ctx context.Context, m *cachedModule) (string, error) {
	j := r.j
	dir, err := unpack(m, j.File, j.caps().UnpackMiB)
	if err != nil {
		return "", err
	}
	if j.Setup != "" {
		name := "env-" + digest([]byte(strings.Join([]string{m.digest, j.Folder, j.Setup, runtime.GOOS, runtime.GOARCH, pythonFor(j), output(5*time.Second, pythonFor(j), "--version"), j.Owner}, "\n")))[:24]
		dir, err = cacheEntry(name, func(dir string) error {
			r.sys("Подготовка окружения: %s", j.Setup)
			if strings.EqualFold(filepath.Ext(j.File), ".zip") {
				if err := extract(m.path, dir, j.caps().UnpackMiB); err != nil {
					return err
				}
			} else if err := copyTo(m.path, filepath.Join(dir, j.File), 0o755); err != nil {
				return err
			}
			shell := []string{"sh", "-c", j.Setup}
			if runtime.GOOS == "windows" {
				shell = []string{"cmd", "/d", "/s", "/c", j.Setup}
			}
			cmd := exec.CommandContext(ctx, shell[0], shell[1:]...)
			setCommandLine(cmd, j.Setup)
			cmd.Dir = filepath.Join(dir, filepath.FromSlash(j.Folder))
			out, errs := r.writer("out", nil), r.writer("err", nil)
			cmd.Stdout, cmd.Stderr = out, errs
			cmd.WaitDelay = 2 * time.Second
			cache := workDir("build-cache")
			tmp, err := os.MkdirTemp(workDir("tmp"), "setup-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			x := j
			x.Env = nil // values of one task must not stay in a shared folder
			cmd.Env = append(baseEnv(x), "HOME="+cache, "PIP_CACHE_DIR="+filepath.Join(cache, "pip"), "npm_config_cache="+filepath.Join(cache, "npm"), "PIP_DISABLE_PIP_VERSION_CHECK=1", "CI=1",
				"TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp)
			if err = isolate(cmd, nil, dir, cache, tmp); err != nil {
				return err
			}
			err = runLow(cmd)
			out.flush()
			errs.flush()
			if err != nil {
				return environmentError{fmt.Errorf("подготовка окружения не удалась (%s): %w", clipName(j.Setup, 200), err)}
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	work := filepath.Join(dir, filepath.FromSlash(j.Folder))
	if info, err := os.Stat(work); err != nil || !info.IsDir() {
		return "", environmentError{errors.New("в проекте нет папки " + j.Folder)}
	}
	return work, nil
}

/* Measuring */

// meter watches a running program and its children.
type meter struct {
	mu      sync.Mutex
	seconds float64
	peak    float64
	gpu     int
	disk    float64
	stop    chan struct{}
	done    chan struct{}
}

// runMeasured is runLow with an account of what the program took.
func (r *runner) runMeasured(cmd *exec.Cmd, dirs ...string) error {
	lowPriority(cmd)
	done := func() string { return "" }
	if r.j.Kind == "program" || r.j.Kind == "local" {
		done = confine(cmd, r.j.Resources)
	}
	kill, err := startTree(cmd)
	if err != nil {
		done()
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return environmentError{fmt.Errorf("программа %s не найдена на устройстве: %w", filepath.Base(cmd.Path), err)}
		}
		return err
	}
	pid := cmd.Process.Pid
	startedLow(pid)
	stop := r.watch(func() (float64, float64) { return groupUsage(pid) }, dirs...)
	err = cmd.Wait()
	if s, m := groupUsage(pid); s > 0 || m > 0 {
		r.took(s, m, 0, 0)
	}
	if st := cmd.ProcessState; st != nil {
		r.took((st.UserTime() + st.SystemTime()).Seconds(), 0, 0, 0)
	}
	stop()
	kill()
	if why := done(); why != "" && err != nil {
		return errors.New(why)
	}
	return err
}

// used is what the run took so far. Called with r.mu locked.
func (r *runner) used() runUse {
	u := r.use
	u.NetInMiB, u.NetOutMiB = float64(r.net.in.Load())/(1<<20), float64(r.net.out.Load())/(1<<20)
	return u
}

func (r *runner) sentBytes(file string) {
	if info, err := os.Stat(file); err == nil {
		r.net.out.Add(info.Size())
	}
}

func (r *runner) took(seconds, mib float64, gpu int, disk float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := &r.use
	u.CPUSeconds, u.PeakMiB, u.GPUPeakMiB, u.DiskMiB = max(u.CPUSeconds, seconds), max(u.PeakMiB, mib), max(u.GPUPeakMiB, gpu), max(u.DiskMiB, disk)
}

// watch samples until the returned function is called.
func (r *runner) watch(read func() (float64, float64), dirs ...string) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for n := 0; ; n++ {
			wait := 2 * time.Second
			if n == 0 {
				wait = 300 * time.Millisecond
			}
			select {
			case <-stop:
				return
			case <-time.After(wait):
			}
			s, m := read()
			gpu := 0
			if r.j.GPU && len(r.j.GPUCards) > 0 {
				gpu = gpuUse.of(r.j.GPUCards)
			}
			var disk float64
			if n%10 == 1 { // walking folders is not free
				for _, d := range dirs {
					disk += dirMiB(d)
				}
			}
			r.took(s, m, gpu, disk)
			r.mu.Lock()
			r.fresh = r.fresh || n%5 == 0
			r.mu.Unlock()
		}
	}()
	return func() {
		close(stop)
		<-done
		var disk float64
		for _, d := range dirs {
			disk += dirMiB(d)
		}
		r.took(0, 0, 0, disk)
	}
}

func dirMiB(dir string) float64 {
	var total int64
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if n++; err != nil || n > 200_000 {
			return fs.SkipAll
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return float64(total) / (1 << 20)
}

// place describes where a run happened, to tell why results differ.
func (r *runner) place() map[string]string {
	out := map[string]string{"os": runtime.GOOS + "/" + runtime.GOARCH, "agent": version}
	if r.j.Kind == "image" {
		if id := output(5*time.Second, "docker", "image", "inspect", "--format", "{{if .RepoDigests}}{{index .RepoDigests 0}}{{else}}{{.Id}}{{end}}", r.j.Image); id != "" {
			out["image"] = strings.TrimSpace(id)
		}
	}
	for _, name := range []string{"python", "node"} {
		if v := toolbox.version(r.j, name); v != "" {
			out[name] = v
		}
	}
	return out
}
