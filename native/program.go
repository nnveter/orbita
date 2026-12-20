package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Uploaded code ("program" tasks) runs only on agents started with
// -allow-code. The owner of the device opts in; the code runs with the
// rights of the agent, so a container or a dedicated account is advised.

const maxUnpacked = 1 << 30 // total size of an extracted zip project

// cleanFile keeps a safe base name for the uploaded file.
func cleanFile(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	s := strings.TrimLeft(b.String(), ".")
	if s == "" {
		s = "program"
	}
	if len(s) > 64 {
		s = s[len(s)-64:]
	}
	return s
}

// runnable reports whether a single file can start without a command.
func runnable(file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".exe", ".py", ".sh", ".bat", ".cmd", ".ps1", ".js", "":
		return true
	}
	return false
}

// splitCommand splits a command line on spaces, honouring double quotes.
func splitCommand(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	quoted, started := false, false
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			started = true
		case unicode.IsSpace(r) && !quoted:
			if started {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if quoted {
		return nil, errors.New("в команде не закрыта кавычка")
	}
	if started {
		out = append(out, cur.String())
	}
	return out, nil
}

// defaultCommand picks an interpreter for a single uploaded file.
func defaultCommand(file string) []string {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".py":
		return []string{python(), file}
	case ".sh":
		return []string{"sh", file}
	case ".bat", ".cmd":
		return []string{"cmd", "/c", file}
	case ".ps1":
		return []string{"powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", file}
	case ".js":
		return []string{"node", file}
	}
	return []string{file}
}

func python() string {
	names := []string{"python3", "python"}
	if runtime.GOOS == "windows" {
		// python3.exe on Windows is often the Microsoft Store stub.
		names = []string{"python", "py", "python3"}
	}
	for _, name := range names {
		if _, err := exec.LookPath(name); err == nil {
			return name
		}
	}
	return "python"
}

var unpackMu sync.Mutex

// unpack prepares the project directory for a module digest once per agent.
func unpack(m *cachedModule, file string) (string, error) {
	dir := filepath.Join(workDir("code"), m.digest)
	unpackMu.Lock()
	defer unpackMu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, ".ready")); err == nil {
		touch(dir)
		return dir, nil
	}
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if bytes.HasPrefix(m.binary, []byte("PK\x03\x04")) && strings.EqualFold(filepath.Ext(file), ".zip") {
		if err := extract(m.binary, dir); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
	} else if err := os.WriteFile(filepath.Join(dir, file), m.binary, 0o755); err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, ".ready"), nil, 0o644)
}

// extract unpacks a zip, refusing paths that leave dir.
func extract(data []byte, dir string) error {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("zip: %w", err)
	}
	return extractFiles(r.File, dir, false)
}

// extractFiles unpacks entries into dir. With strip, a single top-level folder
// shared by all entries (as in GitHub archives) is removed. Symbolic links are
// kept only when they point inside dir, which node_modules/.bin needs.
func extractFiles(files []*zip.File, dir string, strip bool) error {
	prefix := ""
	if strip {
		prefix = commonTop(files)
	}
	var total int64
	root := filepath.Clean(dir) + string(os.PathSeparator)
	inside := func(p string) bool { return strings.HasPrefix(filepath.Clean(p)+string(os.PathSeparator), root) }
	for _, f := range files {
		rel := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), prefix)
		if rel == "" {
			continue
		}
		name := filepath.FromSlash(rel)
		target := filepath.Join(dir, name)
		if !inside(target) || filepath.IsAbs(name) {
			return fmt.Errorf("zip: недопустимый путь %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if f.Mode()&os.ModeSymlink != 0 {
			in, err := f.Open()
			if err != nil {
				return err
			}
			link, _ := io.ReadAll(io.LimitReader(in, 4096))
			in.Close()
			dest := filepath.FromSlash(string(link))
			if filepath.IsAbs(dest) || !inside(filepath.Join(filepath.Dir(target), dest)) {
				return fmt.Errorf("zip: ссылка %q указывает за пределы проекта", f.Name)
			}
			os.Symlink(dest, target) // best effort: Windows may refuse links
			continue
		}
		total += int64(f.UncompressedSize64)
		if total > maxUnpacked {
			return errors.New("zip: размер распакованного проекта превышает 1 ГиБ")
		}
		in, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err == nil {
			_, err = io.Copy(out, io.LimitReader(in, maxUnpacked))
			if e := out.Close(); err == nil {
				err = e
			}
		}
		in.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// runProgram starts uploaded code with stdin and the task budget in the env.
func runProgram(ctx context.Context, m *cachedModule, j Job, stdin io.Reader, out io.Writer, outDir string) error {
	dir, err := unpack(m, j.File)
	if err != nil {
		return err
	}
	args, err := splitCommand(j.Command)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = defaultCommand(j.File)
	}
	// A relative program name refers to the project first, then to PATH.
	if local := filepath.Join(dir, args[0]); !filepath.IsAbs(args[0]) {
		if info, e := os.Stat(local); e == nil && !info.IsDir() {
			args[0] = local
		}
	}
	tmp, err := os.MkdirTemp(workDir("tmp"), "run-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = 2 * time.Second
	visible := "-1"
	if j.GPU {
		visible = "0"
	}
	cmd.Env = append(baseEnv(j), "CUDA_VISIBLE_DEVICES="+visible, "CLUSTER_TMP="+tmp, "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp,
		"CLUSTER_PART="+fmt.Sprint(j.Index), "CLUSTER_TASK="+j.ID, "HOME="+tmp, "CLUSTER_OUTPUT="+outDir)
	return cmd.Run()
}

func baseEnv(j Job) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "PYTHONIOENCODING=utf-8", "PYTHONUNBUFFERED=1",
		"OMP_NUM_THREADS=" + fmt.Sprint(j.CPU), "OPENBLAS_NUM_THREADS=" + fmt.Sprint(j.CPU), "MKL_NUM_THREADS=" + fmt.Sprint(j.CPU),
		"CLUSTER_CPU=" + fmt.Sprint(j.CPU), "CLUSTER_MEMORY_MIB=" + fmt.Sprint(j.MiB)}
	for k, v := range j.Env {
		env = append(env, k+"="+v)
	}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"SystemRoot", "SystemDrive", "PATHEXT", "COMSPEC", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "NUMBER_OF_PROCESSORS"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	return env
}

// amount is a resource flag that also accepts "max".
type amount struct {
	v   int
	max bool
}

func (a *amount) String() string {
	if a.max {
		return "max"
	}
	return fmt.Sprint(a.v)
}
func (a *amount) Set(s string) error {
	if strings.EqualFold(s, "max") {
		a.max = true
		return nil
	}
	_, err := fmt.Sscan(s, &a.v)
	a.max = false
	return err
}
func (a *amount) resolve(limit int) int {
	if a.max {
		return limit
	}
	return a.v
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func removeFile(p string) {
	if p != "" {
		os.Remove(p)
	}
}

func renameFile(from, to string) error { return os.Rename(from, to) }

// saveStream writes r next to file and returns the temp path, sha256 and size.
func saveStream(file string, r io.Reader) (string, string, int64, error) {
	f, err := os.CreateTemp(filepath.Dir(file), ".upload-*")
	if err != nil {
		return "", "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(f.Name())
		return "", "", n, err
	}
	return f.Name(), hex.EncodeToString(h.Sum(nil)), n, nil
}

// agentBinary finds the agent executable Main offers for download.
func agentBinary(platform string) string {
	exe, _ := os.Executable()
	want := map[string]string{"windows-amd64": "windows", "linux-amd64": "linux"}[platform]
	if want == "" {
		return ""
	}
	if want == runtime.GOOS && runtime.GOARCH == "amd64" && exe != "" {
		return exe
	}
	name := map[string]string{"windows": "cluster.exe", "linux": "cluster"}[want]
	dirs := []string{os.Getenv("ORBITA_AGENT_DIR"), "/opt/orbita", "bin"}
	if exe != "" {
		dirs = append(dirs, filepath.Dir(exe), filepath.Join(filepath.Dir(exe), "bin"))
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		p := filepath.Join(d, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && p != exe {
			return p
		}
	}
	return ""
}

func serveAgent(w http.ResponseWriter, platform string) {
	path := agentBinary(platform)
	if path == "" {
		http.Error(w, "На Main нет агента для "+platform+". Соберите комплект через build.ps1.", http.StatusNotFound)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "Не удалось открыть агент", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	name := map[string]string{"windows-amd64": "cluster.exe", "linux-amd64": "cluster"}[platform]
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, &http.Request{Method: "GET", Header: http.Header{}}, name, time.Time{}, f)
}
