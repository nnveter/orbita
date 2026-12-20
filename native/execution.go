package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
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

func configure(n *Node, file string, gpu bool) (map[string]Program, error) {
	programs := map[string]Program{}
	if gpu {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		b, e := exec.CommandContext(ctx, "nvidia-smi", "-i", "0", "--query-gpu=name", "--format=csv,noheader").Output()
		if e != nil {
			return nil, fmt.Errorf("NVIDIA GPU 0: %w", e)
		}
		n.GPU = strings.TrimSpace(string(b))
	}
	if file != "" {
		b, e := os.ReadFile(file)
		if e != nil {
			return nil, e
		}
		if e = json.Unmarshal(b, &programs); e != nil {
			return nil, e
		}
		if len(programs) > 64 {
			return nil, errors.New("up to 64 profiles")
		}
		for name, p := range programs {
			if !safeName.MatchString(name) {
				return nil, fmt.Errorf("invalid profile %q", name)
			}
			path, e := exec.LookPath(p.Command)
			if e != nil {
				return nil, e
			}
			p.Command, e = filepath.Abs(path)
			if e != nil {
				return nil, e
			}
			programs[name] = p
			n.Profiles = append(n.Profiles, name)
		}
		sort.Strings(n.Profiles)
	}
	return programs, nil
}

type limitedOutput struct {
	sync.Mutex
	buf     bytes.Buffer
	clipped bool
}

func (o *limitedOutput) Write(b []byte) (int, error) {
	o.Lock()
	defer o.Unlock()
	left := maxOutput - o.buf.Len()
	if len(b) > left {
		o.clipped = true
	}
	o.buf.Write(b[:min(left, len(b))])
	return len(b), nil
}
func execute(parent context.Context, j Job, programs map[string]Program, base, key string, node Node) (r Result) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, time.Duration(max(1, j.Timeout))*time.Second)
	defer cancel()
	output := &limitedOutput{}
	var err error
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("execution: %v", v)
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			r.Error = strings.ToValidUTF8(err.Error(), "?")
			if len(r.Error) > 2048 {
				r.Error = r.Error[:2048]
			}
		}
		r.Output = strings.ToValidUTF8(output.buf.String(), "?")
		if output.clipped {
			r.Output += "\n[output truncated]"
		}
		r.DurationMS = time.Since(start).Milliseconds()
	}()
	stdin, err := openInput(ctx, base, key, node, j)
	if err != nil {
		return
	}
	defer stdin.Close()
	switch j.Kind {
	case "pi", "":
		r.Pi = integrate(ctx, j.Task)
		fmt.Fprintf(output, "%.15f", r.Pi)
	case "local":
		p, ok := programs[j.Profile]
		if !ok {
			err = errors.New("unknown local program")
			return
		}
		// The device owner fixes the executable and all arguments. Only stdin is remote.
		cmd := exec.CommandContext(ctx, p.Command, p.Args...)
		cmd.Stdin = stdin
		cmd.Stdout = output
		cmd.Stderr = output
		cmd.WaitDelay = 2 * time.Second
		visible := "-1"
		if j.GPU {
			visible = "0"
		}
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "PYTHONIOENCODING=utf-8", "CUDA_VISIBLE_DEVICES=" + visible, "OMP_NUM_THREADS=" + fmt.Sprint(j.CPU), "OPENBLAS_NUM_THREADS=" + fmt.Sprint(j.CPU), "CLUSTER_CPU=" + fmt.Sprint(j.CPU), "CLUSTER_MEMORY_MIB=" + fmt.Sprint(j.MiB)}
		if runtime.GOOS == "windows" {
			cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"), "TEMP="+os.TempDir(), "TMP="+os.TempDir())
		}
		err = cmd.Run()
	case "wasm":
		var binary []byte
		if err = call(base, "module?id="+j.ID, key, Poll{Node: node}, &binary); err != nil {
			return
		}
		if len(binary) > maxModule || digest(binary) != j.Module {
			err = errors.New("module mismatch")
			return
		}
		err = runWASM(ctx, binary, j.Task, stdin, output)
	default:
		err = errors.New("unsupported task")
	}
	return
}
func wasm(ctx context.Context, data []byte, t Task, out io.Writer) error {
	return runWASM(ctx, data, t, strings.NewReader(t.Input), out)
}
func runWASM(ctx context.Context, data []byte, t Task, in io.Reader, out io.Writer) error {
	pages := uint32(min(t.MiB-64, 4096) * 16)
	cfg := wazero.NewRuntimeConfig().WithCloseOnContextDone(true).WithMemoryLimitPages(pages)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer rt.Close(context.Background())
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return err
	}
	mc := wazero.NewModuleConfig().WithArgs("task").WithStdin(in).WithStdout(out).WithStderr(out)
	_, err := rt.InstantiateWithConfig(ctx, data, mc)
	return err
}
