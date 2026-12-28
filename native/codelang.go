package main

// What an agent prepares for languages that need more than their
// interpreter: packages of npm next to the script, programs in Go.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// nodeProject puts the code below a folder with its packages: Node.js looks
// for them in the folders above a script. The packages of one list are
// installed once.
func nodeProject(ctx context.Context, j Job, module, dir string, out io.Writer) (string, error) {
	list := slices.Sorted(slices.Values(j.Packages))
	h := sha256.New()
	fmt.Fprintln(h, list, output(5*time.Second, "node", "--version"), runtime.GOARCH)
	base, err := cacheEntry("npm-"+hex.EncodeToString(h.Sum(nil))[:24], func(to string) error {
		if err := os.WriteFile(filepath.Join(to, "package.json"), []byte(`{"name":"task","private":true}`), 0o644); err != nil {
			return err
		}
		args := append([]string{"install", "--no-audit", "--no-fund", "--no-update-notifier", "--loglevel=error"}, list...)
		if runtime.GOOS == "windows" { // npm is a script there
			args = append([]string{"/d", "/c", "npm"}, args...)
		}
		cmd := exec.CommandContext(ctx, map[bool]string{true: "cmd", false: "npm"}[runtime.GOOS == "windows"], args...)
		cache := filepath.Join(workDir("build-cache"), "npm")
		var log bytes.Buffer
		cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = to, &log, &log, 2*time.Second
		cmd.Env = append(cleanEnviron(), "npm_config_cache="+cache, "HOME="+workDir("build-cache"), "CI=1")
		if err := isolate(cmd, nil, to, workDir("build-cache")); err != nil {
			return err
		}
		if err := runLow(cmd); err != nil {
			out.Write(log.Bytes())
			return fmt.Errorf("не удалось установить библиотеки npm (%s): %w", strings.Join(list, ", "), err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(module + "\n" + j.Folder))
	to := filepath.Join(base, "run-"+hex.EncodeToString(sum[:])[:24])
	defer lockEntry(filepath.Base(base))()
	if _, err := os.Stat(to); err == nil {
		return to, nil
	}
	part, err := os.MkdirTemp(base, "part-*")
	if err != nil {
		return "", err
	}
	os.Chmod(part, 0o755)
	if err := copyProject(dir, part); err != nil {
		os.RemoveAll(part)
		return "", err
	}
	return to, os.Rename(part, to)
}

func copyProject(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil || rel == "." || rel == ".ready" {
			return err
		}
		switch at := filepath.Join(to, rel); {
		case d.IsDir():
			return os.MkdirAll(at, 0o755)
		case d.Type().IsRegular():
			return copyTo(p, at, 0o755)
		}
		return nil
	})
}

// goProgram builds a program in Go, once for a version of its code.
func goProgram(ctx context.Context, module, dir, folder string, out io.Writer) (string, error) {
	name := "task"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	sum := sha256.Sum256([]byte(module + "\n" + folder + "\n" + output(5*time.Second, "go", "version")))
	built, err := cacheEntry("go-"+hex.EncodeToString(sum[:])[:24], func(to string) error {
		cmd := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", filepath.Join(to, name), ".")
		cache := workDir("build-cache")
		var log bytes.Buffer
		cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = dir, &log, &log, 2*time.Second
		cmd.Env = append(cleanEnviron(), "GOCACHE="+filepath.Join(cache, "go"), "GOPATH="+filepath.Join(cache, "gopath"), "GOFLAGS=-mod=mod", "HOME="+cache, "TMPDIR="+to, "GOTMPDIR="+to)
		if err := isolate(cmd, nil, dir, to, cache); err != nil {
			return environmentError{err}
		}
		if err := runLow(cmd); err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				return environmentError{errors.New("на устройстве не установлен Go")}
			}
			out.Write(log.Bytes())
			return err
		}
		return nil
	})
	return filepath.Join(built, name), err
}
