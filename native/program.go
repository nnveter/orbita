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
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Uploaded code ("program" tasks) runs only on agents started with
// -allow-code. The owner of the device opts in; the code runs with the
// rights of the agent, so a container or a dedicated account is advised.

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
		name := "pwsh"
		if runtime.GOOS == "windows" {
			name = "powershell"
		}
		return []string{name, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", file}
	case ".js":
		return []string{"node", file}
	case ".ts":
		return append(strings.Fields(codeCommands["ts"]), file)
	case ".rb":
		return []string{"ruby", file}
	case ".php":
		return []string{"php", file}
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
func unpack(m *cachedModule, file string, mostMiB int) (string, error) {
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
	if isZip(m.path) && strings.EqualFold(filepath.Ext(file), ".zip") {
		if err := extract(m.path, dir, mostMiB); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
	} else if err := copyTo(m.path, filepath.Join(dir, file), 0o755); err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, ".ready"), nil, 0o644)
}

// extract unpacks a zip, refusing paths that leave dir.
func extract(file, dir string, mostMiB int) error {
	r, err := zip.OpenReader(file)
	if err != nil {
		return fmt.Errorf("zip: %w", err)
	}
	defer r.Close()
	return extractFiles(r.File, dir, false, mostMiB)
}

func isZip(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 4)
	_, err = io.ReadFull(f, b)
	return err == nil && string(b) == "PK\x03\x04"
}

// extractFiles unpacks entries into dir. With strip, a single top-level folder
// shared by all entries (as in GitHub archives) is removed. Symbolic links are
// kept only when they point inside dir, which node_modules/.bin needs.
func extractFiles(files []*zip.File, dir string, strip bool, mostMiB int) error {
	if mostMiB <= 0 {
		mostMiB = 1 << 30 // checked elsewhere
	}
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
		if total > bytesOf(mostMiB) {
			return fmt.Errorf("zip: распакованный проект больше %d МиБ", mostMiB)
		}
		in, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err == nil {
			_, err = io.Copy(out, io.LimitReader(in, int64(f.UncompressedSize64)))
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
func runProgram(ctx context.Context, run *runner, m *cachedModule, j Job, stdin io.Reader, out, errs io.Writer, node Node, outDir, files string) error {
	began := time.Now()
	dir, err := run.prepareProject(ctx, m)
	if err != nil {
		return err
	}
	py, packages := pythonFor(j), ""
	switch {
	case (j.Editor == "js" || j.Editor == "ts") && len(j.Packages) > 0:
		if dir, err = nodeProject(ctx, j, m.digest, dir, errs); err != nil {
			return environmentError{err}
		}
	default:
		if packages, err = preparePackages(ctx, j.Packages, dir, py, errs); err != nil {
			return environmentError{err}
		}
	}
	script := j.File
	if j.Entry != "" {
		script = j.Entry
	}
	if err := run.restore(ctx); err != nil {
		return err
	}
	args, err := splitCommand(j.Command)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		switch args = defaultCommand(script); {
		case strings.EqualFold(filepath.Ext(script), ".ps1"):
			args = powerShell(j, filepath.Join(dir, script))
		case j.Editor == "go":
			exe, err := goProgram(ctx, m.digest, dir, j.Folder, errs)
			if err != nil {
				return err
			}
			args = []string{exe}
		}
	}
	switch args[0] {
	case "python", "python3", "py", python():
		args[0] = py // the name differs between systems
	case "blender":
		args[0] = toolPath(j, args[0])
	}
	atHand := toolbox.toolsAtHand(j)
	if at := atHand[args[0]]; at != "" {
		args[0] = at
	}
	if stdin, err = fillInput(args, stdin); err != nil {
		return err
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
	if files != "" && !strings.EqualFold(filepath.Ext(script), ".zip") {
		// A lone script finds its files right where it runs.
		cmd.Dir = files
		for i := range cmd.Args {
			if i > 0 && cmd.Args[i] == script {
				cmd.Args[i] = filepath.Join(dir, script)
			}
		}
	}
	cmd.Stdin = stdin
	cmd.Stdout = out
	cmd.Stderr = errs
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(baseEnv(j), "CLUSTER_TMP="+tmp, "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp,
		"CLUSTER_PART="+fmt.Sprint(j.Index), "CLUSTER_TASK="+j.ID, "HOME="+tmp, "CLUSTER_OUTPUT="+outDir)
	cmd.Env = append(append(append(cmd.Env, cardEnv(j, node)...), gpuEnv(j)...), fileEnv(j, files)...)
	if _, set := j.Env["TERM"]; j.Editor == "ps1" && !set {
		cmd.Env = append(cmd.Env, "TERM=dumb") // else its errors come with codes of a terminal
	}
	if packages != "" {
		cmd.Env = append(cmd.Env, "PYTHONPATH="+packages, "PATH="+filepath.Join(packages, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if t, ok := toolbox.choose(j, "blender"); ok && filepath.IsAbs(t.command[0]) {
		// A program may start it by name.
		for i, e := range cmd.Env {
			if strings.HasPrefix(e, "PATH=") {
				cmd.Env[i] = e + string(os.PathListSeparator) + filepath.Dir(t.command[0])
			}
		}
	}
	cmd.Env = toolEnv(cmd.Env, atHand)
	for k, v := range j.SecretEnv {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(append(cmd.Env, run.env(run.dir)...), run.streams...)
	drop, err := run.openMounts(ctx, cmd)
	if err != nil {
		return err
	}
	read := []string{packages, files}
	if j.Editor == "go" {
		read = append(read, filepath.Dir(cmd.Path))
	}
	if err := isolate(cmd, read, dir, tmp, run.dir, outDir, files); err != nil {
		drop(false)
		return err
	}
	run.mu.Lock()
	run.use.PrepareMS = time.Since(began).Milliseconds()
	run.mu.Unlock()
	err = run.runMeasured(cmd, tmp, outDir)
	if e := drop(err == nil); err == nil {
		err = e
	}
	return err
}

// inputMark in a command stands for the run's input, so programs that take
// parameters as arguments need no wrapper. {1}, {2}… are its columns: the
// input "0.1; 32" gives {1} = 0.1 and {2} = 32.
const inputMark = "{input}"

var columnMark = regexp.MustCompile(`\{([1-9][0-9]?)\}`)

func fillInput(args []string, stdin io.Reader) (io.Reader, error) {
	if !slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, inputMark) || columnMark.MatchString(a) }) {
		return stdin, nil
	}
	b, err := io.ReadAll(io.LimitReader(stdin, 8<<10+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 8<<10 {
		return nil, errors.New("{input} в команде: входные данные больше 8 КиБ, читайте их из stdin")
	}
	text := strings.TrimSpace(string(b))
	columns := inputColumns(text)
	for i := range args {
		args[i] = columnMark.ReplaceAllStringFunc(args[i], func(m string) string {
			n, _ := strconv.Atoi(m[1 : len(m)-1])
			if n > len(columns) {
				return m // not a column: perhaps meant literally
			}
			return columns[n-1]
		})
		args[i] = strings.ReplaceAll(args[i], inputMark, text)
	}
	return bytes.NewReader(b), nil
}

// inputColumns splits a line at tabs, else semicolons, commas or spaces.
func inputColumns(text string) []string {
	for _, sep := range []string{"\t", ";", ","} {
		if strings.Contains(text, sep) {
			out := strings.Split(text, sep)
			for i := range out {
				out[i] = strings.TrimSpace(out[i])
			}
			return out
		}
	}
	return strings.Fields(text)
}

func baseEnv(j Job) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "PYTHONIOENCODING=utf-8", "PYTHONUNBUFFERED=1",
		"OMP_NUM_THREADS=" + fmt.Sprint(j.CPU), "OPENBLAS_NUM_THREADS=" + fmt.Sprint(j.CPU), "MKL_NUM_THREADS=" + fmt.Sprint(j.CPU),
		"CLUSTER_CPU=" + fmt.Sprint(j.CPU), "CLUSTER_MEMORY_MIB=" + fmt.Sprint(j.MiB)}
	for k, v := range j.Env {
		env = append(env, k+"="+v)
	}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"SystemRoot", "SystemDrive", "PATHEXT", "COMSPEC", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "NUMBER_OF_PROCESSORS",
			// Drivers and libraries look here: without ProgramFiles, NVIDIA's do not start.
			"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "ProgramData", "PROCESSOR_ARCHITECTURE"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	return env
}

// cleanEnviron is the environment of the agent without its keys and settings,
// for programs that run foreign code: installers of packages, docker.
func cleanEnviron() []string {
	return slices.DeleteFunc(os.Environ(), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		name = strings.ToUpper(name)
		return strings.HasPrefix(name, "CLUSTER_") || strings.HasPrefix(name, "ORBITA_")
	})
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

// agentFiles names the agent of each platform in the bundle.
var agentFiles = map[string]string{"windows-amd64": "cluster.exe", "linux-amd64": "cluster", "linux-arm64": "cluster-linux-arm64",
	"darwin-arm64": "cluster-darwin-arm64", "darwin-amd64": "cluster-darwin-amd64", "android-arm64": "cluster-android-arm64",
	// The app for phones, with an agent inside.
	"android-apk": "orbita.apk"}

// agentBinary finds the agent executable Main offers for download.
func agentBinary(platform string) string {
	exe, _ := os.Executable()
	name := agentFiles[platform]
	if name == "" {
		return ""
	}
	if platform == runtime.GOOS+"-"+runtime.GOARCH && exe != "" {
		return exe
	}
	for _, d := range agentDirs() {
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
	name := agentFiles[platform]
	w.Header().Set("Content-Type", "application/octet-stream")
	if strings.HasSuffix(name, ".apk") {
		w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	}
	if s := agentSignature(platform); s != "" {
		w.Header().Set(signatureHeader, s)
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, &http.Request{Method: "GET", Header: http.Header{}}, name, time.Time{}, f)
}
