package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// runBuild builds a hosting project on this agent: unpack the source, run the
// install and build commands, pack the result and upload it to Main.
func runBuild(ctx context.Context, m *cachedModule, j Job, out io.Writer, base, key string, node Node) (err error) {
	// The tail goes into the task result; the stream shows progress live.
	tl := &tail{}
	stream := newLogStream(base, key, node, "job="+j.ID)
	log := io.MultiWriter(tl, stream)
	defer func() {
		if err != nil {
			fmt.Fprintf(stream, "\nОшибка: %v\n", err)
		}
		stream.Close()
		out.Write([]byte(tl.String()))
	}()
	work, err := os.MkdirTemp(workDir("tmp"), "build-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	src := filepath.Join(work, "src")
	r, err := zip.OpenReader(m.path)
	if err != nil {
		return fmt.Errorf("исходный архив: %w", err)
	}
	err = extractFiles(r.File, src, true, j.caps().UnpackMiB)
	r.Close()
	if err != nil {
		return err
	}
	dir := filepath.Join(src, filepath.FromSlash(j.Root))
	cache := workDir("build-cache")
	home := filepath.Join(work, "home")
	os.MkdirAll(home, 0o755)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "TMP=" + work, "TEMP=" + work, "TMPDIR=" + work,
		"npm_config_cache=" + filepath.Join(cache, "npm"), "npm_config_update_notifier=false", "PIP_CACHE_DIR=" + filepath.Join(cache, "pip"),
		"PIP_DISABLE_PIP_VERSION_CHECK=1", "GOCACHE=" + filepath.Join(cache, "go-build"), "GOPATH=" + filepath.Join(cache, "go"),
		"GOFLAGS=-trimpath", "PYTHONIOENCODING=utf-8", "CGO_ENABLED=0"}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"SystemRoot", "SystemDrive", "PATHEXT", "COMSPEC", "NUMBER_OF_PROCESSORS", "APPDATA", "LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	for k, v := range j.BuildEnv {
		env = append(env, k+"="+v)
	}
	shell := []string{"sh", "-c", j.Command}
	if runtime.GOOS == "windows" {
		shell = []string{"cmd", "/d", "/s", "/c", j.Command}
	}
	fmt.Fprintf(log, "Сборка на %s (%s)\n$ %s\n", node.Name, runtime.GOOS, j.Command)
	cmd := exec.CommandContext(ctx, shell[0], shell[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, log, log
	cmd.WaitDelay = 5 * time.Second
	if err := isolate(cmd, nil, work, cache); err != nil {
		return err
	}
	start := time.Now()
	if err := runLow(cmd); err != nil {
		return fmt.Errorf("команда сборки завершилась с ошибкой: %w", err)
	}
	fmt.Fprintf(log, "\nСборка заняла %s\n", time.Since(start).Round(time.Second))
	art := filepath.Join(src, filepath.FromSlash(j.ArtifactDir))
	if info, err := os.Stat(art); err != nil || !info.IsDir() {
		return fmt.Errorf("папка результата %q не найдена после сборки", j.ArtifactDir)
	}
	packed := filepath.Join(work, "artifact.zip")
	size, err := packDir(art, packed, bytesOf(j.caps().BuildMiB))
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "Результат: %.1f МиБ\n", float64(size)/(1<<20))
	sum, err := uploadArtifact(ctx, base, key, node, j.ID, packed, size)
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "ORBITA_ARTIFACT %s %s\n", sum, runtime.GOOS)
	return nil
}

// packDir zips a folder, skipping .git, keeping symbolic links as links.
func packDir(dir, dest string, most int64) (int64, error) {
	f, err := os.Create(dest)
	if err != nil {
		return 0, err
	}
	zw := zip.NewWriter(f)
	var total int64
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if d.IsDir() {
			h.Name += "/"
			_, err = zw.CreateHeader(h)
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return nil
			}
			w, err := zw.CreateHeader(h)
			if err == nil {
				_, err = io.WriteString(w, filepath.ToSlash(link))
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		total += info.Size()
		if total > 4*most {
			return errors.New("результат сборки слишком большой")
		}
		h.Method = zip.Deflate
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, in)
		in.Close()
		return err
	})
	if e := zw.Close(); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(dest)
	if err != nil {
		return 0, err
	}
	if info.Size() > most {
		return 0, fmt.Errorf("результат сборки %d МиБ, допустимо до %d МиБ", info.Size()>>20, most>>20)
	}
	return info.Size(), nil
}

func uploadArtifact(ctx context.Context, base, key string, node Node, job, file string, size int64) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/hosting/artifact?job="+job, f)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Orbita-Name", node.Name)
	req.Header.Set("X-Orbita-Session", node.Session)
	req.Header.Set("Content-Type", "application/zip")
	resp, err := streamClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("загрузка результата: %s %s", resp.Status, bytes.TrimSpace(body))
	}
	var r struct{ Digest string }
	if err := json.Unmarshal(body, &r); err != nil || len(r.Digest) != 64 {
		return "", errors.New("Main не подтвердил результат сборки")
	}
	return r.Digest, nil
}

// tail keeps the last 56 KiB of a build log, which hold the errors.
type tail struct {
	mu      sync.Mutex
	buf     []byte
	dropped bool
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > 56<<10 {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-48<<10:]...)
		t.dropped = true
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := strings.ToValidUTF8(string(t.buf), "?")
	if t.dropped {
		s = "[начало журнала сокращено]\n" + s
	}
	return s
}

// fetchToFile downloads a hosting replica's code into the cache with a hash check.
func fetchToFile(ctx context.Context, req *http.Request, dest, want string) error {
	resp, err := streamClient.Do(req.WithContext(ctx))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("не удалось загрузить код: %s", resp.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(dest), ".code-*")
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body) // the digest proves it
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != want {
		err = errors.New("контрольная сумма кода не совпадает")
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), dest)
}
