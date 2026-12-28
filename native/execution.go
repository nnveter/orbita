package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

type Program struct {
	Command string
	Args    []string
}

func configure(n *Node, file, gpus string) (map[string]Program, error) {
	programs := map[string]Program{}
	// Without a usable GPU the agent still works, only without GPU tasks: a
	// container restarted in a loop helps nobody. A card the owner did not
	// offer is only mentioned in the panel.
	if cards, err := queryGPUs(); err == nil {
		n.GPUFound, n.GPUMiB, n.GPUUsedMiB = cardTotals(cards[:1])
		if gpus != "" {
			offered, err := pickCards(cards, gpus)
			if err != nil {
				return nil, err
			}
			n.GPUs = offered
			n.GPU, n.GPUMiB, n.GPUUsedMiB = cardTotals(offered)
			n.GPUFound = n.GPU
			for _, c := range offered {
				log.Printf("video card %d: %s, %d MiB%s", c.Index, c.Name, c.MiB, map[bool]string{true: " of shared memory"}[c.Shared])
			}
		}
	} else if gpus != "" {
		log.Printf("видеокарты недоступны, агент работает без них: %v", err)
	}
	if file != "" {
		var err error
		if programs, n.Profiles, err = loadProfiles(file); err != nil {
			return nil, err
		}
	}
	return programs, nil
}

type limitedOutput struct {
	sync.Mutex
	buf     bytes.Buffer
	clipped bool
	// keep: the whole goes to a file when it does not fit (fulltext.go).
	keep, lost bool
	why        error
	file       *os.File
	size       int64
}

func (o *limitedOutput) Write(b []byte) (int, error) {
	o.Lock()
	defer o.Unlock()
	left := maxOutput - o.buf.Len()
	if len(b) > left {
		o.clipped = true
		o.spool(b)
	}
	o.buf.Write(b[:min(left, len(b))])
	return len(b), nil
}

// lastLine is the last line with text, where programs put the reason they
// stopped.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(strings.ToValidUTF8(s, "?")), "\n")
	return clip(strings.TrimSpace(lines[len(lines)-1]), 500)
}

func execute(parent context.Context, j Job, programs map[string]Program, base, key string, node Node) (r Result) {
	lowGoroutine()
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, time.Duration(max(1, j.Timeout))*time.Second)
	defer cancel()
	output := &limitedOutput{keep: j.Caps != nil && j.Caps.Said}
	defer output.drop()
	var err error
	var run *runner
	var stdout, stderr *lineWriter
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("аварийное завершение выполнения: %v", v)
		}
		if stdout != nil {
			stdout.flush()
			stderr.flush()
		}
		timeout := errors.Is(ctx.Err(), context.DeadlineExceeded)
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if isDiskFull(err) && !strings.Contains(err.Error(), noRoomText) {
			// The run could not even be prepared: Main finds another device.
			err = fmt.Errorf("%s: %w", noRoomText, err)
		}
		text := strings.ToValidUTF8(output.buf.String(), "?")
		if err != nil {
			said := text
			if j.Stdout == "data" && run != nil {
				said = run.errTail // the last words went to the log
			}
			r.Error, r.Fail = strings.ToValidUTF8(err.Error(), "?"), failureKind(err, said, timeout)
			// "exit status 1" says nothing: the last line of the output does.
			var exit *exec.ExitError
			last := lastLine(said)
			var code exitCode
			switch {
			case j.Editor == "ps1" || j.Kind == "program" && strings.EqualFold(filepath.Ext(j.File), ".ps1"):
				last = shellError(said)
			case j.Editor == "js" || j.Editor == "ts":
				last = scriptError(said)
			}
			if (errors.As(err, &exit) || errors.As(err, &code)) && last != "" && ctx.Err() == nil {
				r.Error = last + " (" + r.Error + ")"
			}
			if timeout {
				r.Error = fmt.Sprintf("превышено ограничение времени: %s", time.Duration(max(1, j.Timeout))*time.Second)
			}
			if len(r.Error) > 2048 {
				r.Error = strings.ToValidUTF8(r.Error[:2048], "")
			}
		}
		r.Output = text
		if output.clipped {
			r.Output += cutMark
			if err == nil && output.keep {
				var e error
				if r.Full, e = output.send(ctx, base, key, node, j); e != nil && run != nil {
					run.sys("Полный вывод не сохранён, доступны первые %d КиБ: %v", maxOutput>>10, e)
				}
			}
		}
		r.DurationMS = time.Since(start).Milliseconds()
		if run != nil {
			r.Error = run.mask(r.Error)
			r.Place = run.place()
			if r.Error != "" {
				run.sys("Завершено с ошибкой: %s", r.Error)
			} else {
				run.sys("Завершено за %s с", strings.Replace(strconv.FormatFloat(time.Since(start).Seconds(), 'f', 1, 64), ".", ",", 1))
			}
			run.close()
			use := run.used()
			r.Use, r.Metrics = &use, run.last.Metrics
			r.Step = run.last.Step
			if r.Error != "" {
				r.Redo = run.redo
			}
		}
	}()
	if j.MeshToken != "" {
		env := map[string]string{}
		for k, v := range j.Env {
			env[k] = v
		}
		origin := base
		if j.MeshSite != nil {
			// A container cannot reach the agent's own door and goes through
			// Main to the same device.
			if origin = j.MeshSite.Origin; origin == "" && j.Kind != "image" {
				gate, closeGate, e := openMeshGate(base, node, j)
				if err = e; err != nil {
					return
				}
				defer closeGate()
				origin = gate
			} else if origin == "" {
				origin = base
			}
		}
		env["CLUSTER_MESH_URL"] = origin + "/mesh/" + j.Parent
		env["CLUSTER_MESH_TOKEN"] = j.MeshToken
		env["CLUSTER_PARTS"] = fmt.Sprint(j.MeshParts)
		env["CLUSTER_PART"] = fmt.Sprint(j.Index)
		j.Env = env
	}
	stdin, err := openInput(ctx, base, key, node, j, run)
	if err != nil {
		err = networkError{err}
		return
	}
	defer stdin.Close()
	// Programs of whole tasks stream their output, so the panel shows it
	// while they run. Parts of distributed tasks report only results.
	var sink io.Writer = output
	// Files left in the output folder go to storage after a good run.
	outDir := ""
	if j.Kind == "local" || j.Kind == "program" || j.Kind == "image" || j.Engine != "" {
		if outDir, err = os.MkdirTemp(workDir("tmp"), "out-*"); err != nil {
			return
		}
		defer os.RemoveAll(outDir)
		defer func() {
			if err == nil && ctx.Err() == nil {
				var sent []string
				if run != nil {
					sent = run.sentFiles() // with those the program has just announced
				}
				if e := uploadOutputs(ctx, base, key, node, j, outDir, sent, run); e != nil {
					err = networkError{e}
				}
			}
		}()
	}
	var errSink io.Writer = output
	if j.Kind == "local" || j.Kind == "wasm" || j.Kind == "program" || j.Kind == "image" {
		if run, err = startRunner(base, key, node, j, outDir); err != nil {
			return
		}
		run.sys("Запуск на устройстве %s", node.Name)
		stdout = run.writer("out", output)
		stderr = run.writer("err", output)
		if j.Stdout == "data" {
			stderr = run.writer("err", nil)
		}
		sink, errSink = stdout, stderr
	}
	files, dropFiles, err := placeFiles(ctx, base, key, node, j, run)
	if err != nil {
		err = networkError{err}
		return
	}
	defer dropFiles()
	var streams []string
	if run != nil && j.Kind != "image" {
		var closeStreams func()
		if streams, closeStreams, err = run.openStreams(ctx); err != nil {
			return
		}
		defer closeStreams()
		run.streams = streams
	}
	if run != nil {
		run.mapFiles()
	}
	switch j.Kind {
	case "pi", "":
		r.Pi = integrate(ctx, j.Task)
		fmt.Fprintf(output, "%.15f", r.Pi)
	case "image":
		if !node.Code {
			err = errors.New("агент не выполняет загружаемый код; требуется запуск с флагом -allow-code")
			return
		}
		err = runImage(ctx, run, j, stdin, sink, errSink, node, outDir, files)
	case "fetch":
		err = fetchInto(ctx, j, base, key, node, sink)
	case "grep":
		var n int64
		if n, err = search(ctx, stdin, j.Pattern, j.Count == "matches"); err == nil {
			fmt.Fprint(output, n)
		}
	case "local":
		p, ok := programs[j.Profile]
		if !ok {
			err = errors.New("локальная программа не описана в профилях устройства")
			return
		}
		// The device owner fixes the executable and all arguments. Only stdin is remote.
		cmd := exec.CommandContext(ctx, p.Command, p.Args...)
		cmd.Stdin = stdin
		cmd.Stdout = sink
		cmd.Stderr = errSink
		cmd.WaitDelay = 2 * time.Second
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "PYTHONIOENCODING=utf-8", "OMP_NUM_THREADS=" + fmt.Sprint(j.CPU), "OPENBLAS_NUM_THREADS=" + fmt.Sprint(j.CPU), "CLUSTER_CPU=" + fmt.Sprint(j.CPU), "CLUSTER_MEMORY_MIB=" + fmt.Sprint(j.MiB), "CLUSTER_OUTPUT=" + outDir}
		if j.MeshToken != "" {
			for _, k := range []string{"CLUSTER_MESH_URL", "CLUSTER_MESH_TOKEN", "CLUSTER_PARTS", "CLUSTER_PART"} {
				cmd.Env = append(cmd.Env, k+"="+j.Env[k])
			}
		}
		if runtime.GOOS == "windows" {
			cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"), "ProgramFiles="+os.Getenv("ProgramFiles"), "ProgramData="+os.Getenv("ProgramData"), "TEMP="+os.TempDir(), "TMP="+os.TempDir())
		}
		cmd.Env = append(append(append(cmd.Env, cardEnv(j, node)...), gpuEnv(j)...), fileEnv(j, files)...)
		cmd.Dir = files
		if err = run.restore(ctx); err != nil {
			return
		}
		cmd.Env = append(append(cmd.Env, run.env(run.dir)...), streams...)
		err = run.runMeasured(cmd, outDir)
	case "wasm":
		if j.Engine != "" {
			err = runScript(ctx, run, j, stdin, sink, errSink, node, outDir, files)
			return
		}
		var m *cachedModule
		if m, err = acquireModule(ctx, base, key, node, j); err != nil {
			return
		}
		defer releaseModule(m)
		var wasm []byte
		if wasm, err = os.ReadFile(m.path); err != nil {
			return
		}
		err = runWASM(ctx, wasm, j.Task, stdin, sink, m.compiled)
	case "program":
		if !node.Code {
			err = errors.New("агент не выполняет загружаемый код; требуется запуск с флагом -allow-code")
			return
		}
		var m *cachedModule
		if m, err = acquireModule(ctx, base, key, node, j); err != nil {
			err = networkError{err}
			return
		}
		defer releaseModule(m)
		err = runProgram(ctx, run, m, j, stdin, sink, errSink, node, outDir, files)
	case "build":
		if !node.Code {
			err = errors.New("агент не выполняет сборку проектов; требуется запуск с флагом -allow-code")
			return
		}
		var m *cachedModule
		if m, err = acquireModule(ctx, base, key, node, j); err != nil {
			return
		}
		defer releaseModule(m)
		err = runBuild(ctx, m, j, output, base, key, node)
	default:
		err = errors.New("тип задачи не поддерживается агентом")
	}
	return
}
func wasm(ctx context.Context, data []byte, t Task, out io.Writer) error {
	return runWASM(ctx, data, t, strings.NewReader(t.Input), out, nil)
}
func runWASM(ctx context.Context, data []byte, t Task, in io.Reader, out io.Writer, cache wazero.CompilationCache) error {
	pages := uint32(min(t.MiB-64, 4096) * 16)
	cfg := wazero.NewRuntimeConfig().WithCloseOnContextDone(true).WithMemoryLimitPages(pages)
	if cache != nil {
		cfg = cfg.WithCompilationCache(cache)
	}
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer rt.Close(context.Background())
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return err
	}
	mc := wazero.NewModuleConfig().WithArgs("task").WithStdin(in).WithStdout(out).WithStderr(out)
	_, err := rt.InstantiateWithConfig(ctx, data, mc)
	return err
}

// Each part of a group uses the same module. The agent downloads and
// compiles it once and keeps a few recent modules.
type cachedModule struct {
	digest   string
	path     string // the program on disk
	compiled wazero.CompilationCache
	refs     int
	used     time.Time
}

const keepModules = 8

var modules = struct {
	sync.Mutex
	m map[string]*cachedModule
}{m: map[string]*cachedModule{}}

func acquireModule(ctx context.Context, base, key string, node Node, j Job) (*cachedModule, error) {
	modules.Lock()
	if m := modules.m[j.Module]; m != nil && fileExists(m.path) { // cleaning may take it
		m.refs++
		m.used = time.Now()
		modules.Unlock()
		return m, nil
	}
	modules.Unlock()
	path, err := fetchModule(ctx, base, key, node, j)
	if err != nil {
		return nil, err
	}
	modules.Lock()
	defer modules.Unlock()
	m := modules.m[j.Module]
	if m != nil && !fileExists(m.path) {
		m.path = path
	} else if m == nil {
		m = &cachedModule{digest: j.Module, path: path, compiled: wazero.NewCompilationCache()}
		modules.m[j.Module] = m
	} else {
		os.Remove(path) // another run was faster
	}
	m.refs++
	m.used = time.Now()
	return m, nil
}

func releaseModule(m *cachedModule) {
	modules.Lock()
	defer modules.Unlock()
	m.refs--
	for len(modules.m) > keepModules {
		var oldest *cachedModule
		for _, c := range modules.m {
			if c.refs == 0 && (oldest == nil || c.used.Before(oldest.used)) {
				oldest = c
			}
		}
		if oldest == nil {
			return
		}
		delete(modules.m, oldest.digest)
		oldest.compiled.Close(context.Background())
		os.Remove(oldest.path)
	}
}

// fetchModule streams a program to a file and checks its digest.
func fetchModule(ctx context.Context, base, key string, node Node, j Job) (string, error) {
	b, err := json.Marshal(Poll{Node: node})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/module?raw=1&id="+j.ID, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := streamClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("не удалось загрузить модуль: %s", resp.Status)
	}
	f, err := os.CreateTemp(workDir("tmp"), "module-*")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != j.Module {
		err = errors.New("контрольная сумма модуля не совпадает")
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// loadProfiles reads the device owner's program profiles.
func loadProfiles(file string) (map[string]Program, []string, error) {
	programs := map[string]Program{}
	b, e := os.ReadFile(file)
	if e != nil {
		return nil, nil, e
	}
	if e = json.Unmarshal(b, &programs); e != nil {
		return nil, nil, e
	}
	if len(programs) > 64 {
		return nil, nil, errors.New("up to 64 profiles")
	}
	var names []string
	for name, p := range programs {
		if !safeName.MatchString(name) {
			return nil, nil, fmt.Errorf("invalid profile %q", name)
		}
		path, e := exec.LookPath(p.Command)
		if e != nil {
			return nil, nil, e
		}
		if p.Command, e = filepath.Abs(path); e != nil {
			return nil, nil, e
		}
		programs[name] = p
		names = append(names, name)
	}
	sort.Strings(names)
	return programs, names, nil
}

// gpuEnv tells a program how much video memory it was given.
func gpuEnv(j Job) []string {
	if !j.GPU || j.GPUMiB == 0 {
		return nil
	}
	return []string{fmt.Sprintf("CLUSTER_GPU_MIB=%d", j.GPUMiB)}
}

// search counts lines that contain pattern, or all its occurrences. It
// streams the input, so a chunk of any size needs little memory.
func search(ctx context.Context, in io.Reader, pattern string, all bool) (int64, error) {
	p := []byte(pattern)
	r := bufio.NewReaderSize(in, 1<<20)
	var n int64
	var long []byte
	for i := 0; ; i++ {
		if i%4096 == 0 && ctx.Err() != nil {
			return n, ctx.Err()
		}
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			// A line longer than the buffer: keep its end to find matches
			// across the boundary, at most the pattern length.
			long = append(long, line...)
			if len(long) > 64<<20 {
				long = long[len(long)-len(p):]
			}
			continue
		}
		if long != nil {
			line = append(long, line...)
			long = nil
		}
		if len(line) > 0 {
			if all {
				n += int64(bytes.Count(line, p))
			} else if bytes.Contains(line, p) {
				n++
			}
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}
