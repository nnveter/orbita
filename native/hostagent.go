package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// hosted is one service replica on this device.
type hosted struct {
	spec            replicaSpec
	dir             string
	port            int
	state, err      string
	log             *ring
	live            *logStream // output sent to Main for the panel
	restarts, quick int
	started, next   time.Time
	alive, halted   bool
	// ok is the last good health check; a running copy is not declared down
	// for being slow on a busy computer.
	ok   time.Time
	stop func()
	gen  int
}

// ring keeps the tail of a replica's output.
type ring struct {
	mu  sync.Mutex
	buf []byte
}

func (r *ring) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, b...)
	if len(r.buf) > 16<<10 {
		r.buf = append([]byte(nil), r.buf[len(r.buf)-8<<10:]...)
	}
	return len(b), nil
}
func (r *ring) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.ToValidUTF8(string(r.buf), "?")
}

type hoster struct {
	base, key, public string
	node              Node
	secret            string
	listen            int
	mu                sync.Mutex
	reps              map[string]*hosted
	disks             diskUse
	wake              chan struct{}
	own               []string                      // gateways from ORBITA_GATEWAYS
	extra             map[string]context.CancelFunc // gateways Main told about
	tunnelClient      *http.Client
	ctx               context.Context
	cancel            context.CancelFunc
	ln                net.Listener
}

// startHosting runs services assigned by Main until the process exits.
func startHosting(base, key string, node Node, listen, public string) (*hoster, error) {
	h := &hoster{base: base, key: key, node: node, public: public, secret: rand.Text() + rand.Text(),
		reps: map[string]*hosted{}, wake: make(chan struct{}, 1)}
	gateways, err := clusterOrigins(os.Getenv("ORBITA_GATEWAYS"))
	if err != nil {
		return nil, fmt.Errorf("ORBITA_GATEWAYS: %w", err)
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.own, h.extra = gateways, map[string]context.CancelFunc{}
	// Tunnels need HTTP/1.1 upgrades, so HTTP/2 is disabled for them.
	h.tunnelClient = &http.Client{CheckRedirect: client.CheckRedirect, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}}
	if listen != "" {
		ln, err := net.Listen("tcp", listen)
		if err != nil {
			return nil, fmt.Errorf("host-listen: %w", err)
		}
		h.listen = ln.Addr().(*net.TCPAddr).Port
		h.ln = ln
		go h.serveDirect(ln)
		log.Printf("hosting: direct access listener on %s", ln.Addr())
	}
	go h.keepTunnels(h.ctx, base+"/hosting/tunnel", key)
	for _, g := range gateways {
		go h.keepTunnels(h.ctx, g+"/gateway/tunnel", gatewayTicket(h.secret))
	}
	go h.loop()
	return h, nil
}

// setGateways follows the gateways Main knows of.
func (h *hoster) setGateways(list []string) {
	want := map[string]bool{}
	for _, g := range list {
		if o, err := clusterOrigin(g); err == nil && !slices.Contains(h.own, o) {
			want[o] = true
		}
	}
	for g, stop := range h.extra {
		if !want[g] {
			stop()
			delete(h.extra, g)
		}
	}
	for g := range want {
		if h.extra[g] == nil {
			ctx, stop := context.WithCancel(h.ctx)
			h.extra[g] = stop
			log.Printf("hosting: gateway %s", g)
			go h.keepTunnels(ctx, g+"/gateway/tunnel", gatewayTicket(h.secret))
		}
	}
}

func (h *hoster) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.key)
	req.Header.Set("X-Orbita-Name", h.node.Name)
	req.Header.Set("X-Orbita-Session", h.node.Session)
	req.Header.Set("Content-Type", "application/json")
	return streamClient.Do(req)
}

func (h *hoster) loop() {
	var rtt time.Duration
	var measured time.Time
	for h.ctx.Err() == nil {
		// Wait at Main while everything runs; check often while replicas start.
		wait := 10 * time.Second
		h.mu.Lock()
		for _, r := range h.reps {
			if r.state != "running" && r.state != "failed" {
				wait = 0
			}
		}
		h.mu.Unlock()
		if time.Since(measured) > 30*time.Second {
			wait = 0 // a quick sync measures latency to Main
		}
		ctx, cancel := context.WithCancel(h.ctx)
		stop := make(chan struct{})
		if wait > 0 {
			go func() {
				select {
				case <-h.wake:
					cancel()
				case <-stop:
				}
			}()
		}
		start := time.Now()
		specs, err := h.sync(ctx, rtt, wait)
		close(stop)
		interrupted := ctx.Err() != nil
		cancel()
		if wait == 0 && err == nil {
			rtt, measured = time.Since(start), time.Now()
		}
		switch {
		case interrupted:
		case err != nil:
			log.Print("hosting: ", err)
			time.Sleep(3 * time.Second)
		default:
			h.apply(specs)
		}
		h.restartDue()
		if wait == 0 && !interrupted {
			select {
			case <-time.After(time.Second):
			case <-h.wake:
			}
		}
	}
}

func (h *hoster) poke() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *hoster) sync(parent context.Context, rtt, wait time.Duration) ([]replicaSpec, error) {
	h.mu.Lock()
	m := hostSync{Name: h.node.Name, Session: h.node.Session, Secret: h.secret, Public: h.public, Listen: h.listen,
		RTTMS: max(1, int(rtt.Milliseconds())), WaitMS: int(wait.Milliseconds())}
	reps := make([]*hosted, 0, len(h.reps))
	for _, r := range h.reps {
		reps = append(reps, r)
	}
	h.mu.Unlock()
	states := make([]string, len(reps))
	var wg sync.WaitGroup
	for i, r := range reps {
		wg.Go(func() { states[i] = h.check(r) })
	}
	wg.Wait()
	for i, r := range reps {
		state := states[i]
		h.mu.Lock()
		m.Replicas = append(m.Replicas, replicaReport{ID: r.spec.ID, Service: r.spec.Service, State: state, Error: r.err, Log: clip(r.log.String(), 4096),
			Port: r.port, Restarts: r.restarts, Revision: r.spec.Revision})
		h.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(parent, wait+15*time.Second)
	defer cancel()
	resp, err := h.request(ctx, "POST", "/hosting/sync", m)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		return nil, errors.New("waiting for the agent to connect")
	}
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return nil, fmt.Errorf("sync: %s %s", resp.Status, bytes.TrimSpace(msg))
	}
	var specs []replicaSpec
	return specs, json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&specs)
}

const (
	healthPatience = 45 * time.Second // failed checks a running copy may have
	hungAfter      = 4 * time.Minute
)

// Each check opens a new connection: a kept one says little about a server
// that is about to restart.
var probeTransport = &http.Transport{DisableKeepAlives: true}

// check reports a replica state, probing its health path when it runs.
func (h *hoster) check(r *hosted) string {
	h.mu.Lock()
	state, alive, port, path := r.state, r.alive, r.port, r.spec.Health
	h.mu.Unlock()
	if !alive || state == "failed" || state == "restarting" {
		return state
	}
	c := http.Client{Timeout: 5 * time.Second, Transport: probeTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if r.spec.Worker || r.spec.HealthCmd != "" {
		return h.checkBox(r)
	}
	if path == "" {
		path = "/"
	}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
	if err == nil {
		resp.Body.Close()
	}
	if err != nil || resp.StatusCode >= 500 {
		h.mu.Lock()
		defer h.mu.Unlock()
		if r.halted || !r.alive || r.state != "running" {
			return r.state
		}
		switch silent := time.Since(r.ok); {
		case silent < healthPatience:
			return "running" // slow, not down: the process is alive
		case silent > hungAfter && r.stop != nil:
			// It answered before and has been silent for minutes: start over.
			log.Printf("hosting: %s does not answer for %v, restarting", r.spec.Name, silent.Round(time.Second))
			r.state = "restarting"
			go r.stop()
			return "restarting"
		}
		return "starting"
	}
	h.mu.Lock()
	r.state, r.ok = "running", time.Now()
	h.mu.Unlock()
	return "running"
}

func (h *hoster) apply(specs []replicaSpec) {
	want := map[string]replicaSpec{}
	for _, s := range specs {
		want[s.ID] = s
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, r := range h.reps {
		if s, ok := want[id]; !ok || s.Revision != r.spec.Revision {
			h.halt(r)
			delete(h.reps, id)
			log.Printf("hosting: stopped %s (%s)", r.spec.Name, id)
		}
	}
	for _, s := range specs {
		if _, ok := h.reps[s.ID]; ok {
			continue
		}
		r := &hosted{spec: s, log: &ring{}, state: "starting", live: newLogStream(h.base, h.key, h.node, "replica="+s.ID+"&kind=run")}
		h.reps[s.ID] = r
		log.Printf("hosting: starting %s (%s)", s.Name, s.ID)
		go h.launch(r)
	}
}

// halt stops a replica. Called with h.mu held.
func (h *hoster) halt(r *hosted) {
	if r.dir != "" {
		active.Delete(codeRoot(r.dir))
	}
	r.halted = true
	r.alive = false
	if r.stop != nil {
		r.stop()
	}
	if r.live != nil {
		fmt.Fprintf(r.live, "[%s] Копия остановлена\n", time.Now().Format("15:04:05"))
		go r.live.Close()
	}
}

func (h *hoster) restartDue() {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for _, r := range h.reps {
		if r.state == "restarting" && !r.halted && now.After(r.next) {
			r.state = "starting"
			go h.launch(r)
		}
	}
}

func (h *hoster) fail(r *hosted, gen int, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.halted || r.gen != gen {
		return
	}
	r.alive, r.ok = false, time.Time{}
	if err != nil {
		r.err = clip(err.Error(), 1024)
		if r.live != nil {
			fmt.Fprintf(r.live, "[%s] Копия завершилась: %v\n", time.Now().Format("15:04:05"), err)
		}
	}
	if r.started.IsZero() { // stopped for work on its disk
		r.state, r.next = "restarting", time.Now()
		h.poke()
		return
	}
	if time.Since(r.started) < 30*time.Second {
		r.quick++
	} else {
		r.quick = 0
	}
	r.restarts++
	if r.quick >= 5 {
		r.state = "failed"
		log.Printf("hosting: %s keeps crashing, Main will move it: %v", r.spec.Name, err)
	} else {
		r.state = "restarting"
		r.next = time.Now().Add(time.Duration(1<<r.quick) * time.Second)
	}
	h.poke()
}

func (h *hoster) launch(r *hosted) {
	h.mu.Lock()
	r.gen++
	gen, spec := r.gen, r.spec
	r.started = time.Now()
	h.mu.Unlock()
	dir, err := h.prepare(spec)
	if err != nil {
		h.fail(r, gen, err)
		return
	}
	release, err := h.takeDisks(r, gen, spec)
	if err != nil {
		h.fail(r, gen, err)
		return
	}
	port, err := freePort()
	if err != nil {
		release()
		h.fail(r, gen, err)
		return
	}
	var stop func()
	var done <-chan error
	var out io.Writer = r.log
	if r.live != nil {
		out = io.MultiWriter(r.log, r.live)
		fmt.Fprintf(r.live, "[%s] Запуск копии на устройстве %s\n", time.Now().Format("15:04:05"), h.node.Name)
	}
	if spec.Kind == "docker" {
		stop, done, err = h.startContainer(spec, dir, port, out)
	} else if spec.Kind == "static" {
		stop, done, err = serveStatic(dir, port, spec.SPA)
	} else {
		stop, done, err = h.startApp(spec, dir, port, out)
	}
	if err != nil {
		release()
		h.fail(r, gen, err)
		return
	}
	h.mu.Lock()
	if r.halted || r.gen != gen {
		h.mu.Unlock()
		stop()
		<-done
		release()
		return
	}
	r.dir, r.port, r.stop, r.alive, r.err = dir, port, stop, true, ""
	active.Store(codeRoot(dir), true)
	h.mu.Unlock()
	h.poke()
	go func() {
		err := <-done
		release() // the next copy may write now
		h.fail(r, gen, err)
	}()
}

// prepare downloads and unpacks the service code once per digest and returns
// the folder to run or serve.
func (h *hoster) prepare(s replicaSpec) (string, error) {
	if s.Module == "" {
		return "", nil // a registry image needs no source
	}
	if !relPath(s.Dir) {
		return "", errors.New("недопустимый путь к папке в развёртывании")
	}
	name := s.Module
	if s.Strip {
		name += "-s"
	}
	dir := filepath.Join(workDir("code"), name)
	target := filepath.Join(dir, filepath.FromSlash(s.Dir))
	unpackMu.Lock()
	defer unpackMu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, ".ready")); err == nil {
		touch(dir)
		return target, nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	req, err := http.NewRequest("GET", h.base+"/hosting/code?replica="+s.ID, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+h.key)
	req.Header.Set("X-Orbita-Name", h.node.Name)
	req.Header.Set("X-Orbita-Session", h.node.Session)
	// Several agents may share this cache (one computer, one user), so each
	// unpacks into its own folder and moves it into place atomically.
	work, err := os.MkdirTemp(filepath.Dir(dir), name+".tmp-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	archive := filepath.Join(work, "code.download")
	if err := fetchToFile(ctx, req, archive, s.Module); err != nil {
		return "", err
	}
	unpacked := filepath.Join(work, "code")
	if err := os.MkdirAll(unpacked, 0o755); err != nil {
		return "", err
	}
	if zr, err := zip.OpenReader(archive); err == nil {
		err = extractFiles(zr.File, unpacked, s.Strip, 0)
		zr.Close()
		if err != nil {
			return "", err
		}
	} else {
		data, err := os.ReadFile(archive)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(unpacked, cleanFile(s.File)), data, 0o755); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(unpacked, ".ready"), nil, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(unpacked, dir); err != nil {
		if _, e := os.Stat(filepath.Join(dir, ".ready")); e != nil {
			os.RemoveAll(dir) // a broken earlier attempt
			if err := os.Rename(unpacked, dir); err != nil {
				return "", err
			}
		}
	}
	return target, nil
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// webRoot serves a single top-level folder when the archive has one.
func webRoot(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err == nil {
		return dir
	}
	entries, _ := os.ReadDir(dir)
	var dirs []os.DirEntry
	for _, e := range entries {
		if e.Name() != ".ready" {
			dirs = append(dirs, e)
		}
	}
	if len(dirs) == 1 && dirs[0].IsDir() {
		return filepath.Join(dir, dirs[0].Name())
	}
	return dir
}

// hashedAsset matches files bundlers name by their contents:
// index-BxK2a9f1.js, main.3f2a91bc.css.
var hashedAsset = regexp.MustCompile(`[.-]([A-Za-z0-9_]*[0-9][A-Za-z0-9_-]{6,})\.(js|mjs|css|woff2?|png|jpe?g|webp|avif|svg|gif|ico|wasm)$`)

func serveStatic(dir string, port int, spa bool) (func(), <-chan error, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, nil, err
	}
	root := webRoot(dir)
	fs := http.FileServer(http.Dir(root))
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/.ready") {
			http.NotFound(w, r)
			return
		}
		// Single-page apps route in the browser: unknown paths get index.html.
		if spa && !strings.Contains(path.Base(r.URL.Path), ".") {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(path.Clean("/"+r.URL.Path)))); err != nil {
				http.ServeFile(w, r, filepath.Join(root, "index.html"))
				return
			}
		}
		name := path.Clean("/" + r.URL.Path)
		file := filepath.Join(root, filepath.FromSlash(name))
		if hashedAsset.MatchString(name) {
			// A changed file gets another name: keep this one for good.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		if _, err := os.Stat(file); err != nil {
			if info, e := os.Stat(file + ".html"); e == nil && info.Mode().IsRegular() {
				http.ServeFile(w, r, file+".html") // /about serves about.html
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			if page, e := os.ReadFile(filepath.Join(root, "404.html")); e == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				w.Write(page)
				return
			}
		}
		fs.ServeHTTP(w, r)
	})}
	done := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = errors.New("остановлено")
		}
		done <- err
	}()
	return func() { srv.Close() }, done, nil
}

func (h *hoster) startApp(s replicaSpec, dir string, port int, out io.Writer) (func(), <-chan error, error) {
	args, err := splitCommand(s.Command)
	if err != nil {
		return nil, nil, err
	}
	if len(args) == 0 {
		args = defaultCommand(s.File)
	}
	if local := filepath.Join(dir, args[0]); !filepath.IsAbs(args[0]) {
		if info, e := os.Stat(local); e == nil && !info.IsDir() {
			args[0] = local
		}
	}
	tmp, err := os.MkdirTemp(workDir("tmp"), "svc-*")
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 3 * time.Second
	env := []string{"PATH=" + os.Getenv("PATH"), "PYTHONUNBUFFERED=1", "PYTHONIOENCODING=utf-8",
		fmt.Sprintf("PORT=%d", port), "HOST=127.0.0.1", "BASE_PATH=" + s.Prefix, "ORBITA_SERVICE=" + s.Name,
		"CLUSTER_CPU=" + fmt.Sprint(s.CPU), "CLUSTER_MEMORY_MIB=" + fmt.Sprint(s.MiB), "TMP=" + tmp, "TEMP=" + tmp, "TMPDIR=" + tmp, "HOME=" + tmp}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"SystemRoot", "SystemDrive", "PATHEXT", "COMSPEC", "NUMBER_OF_PROCESSORS", "ProgramFiles", "ProgramW6432", "ProgramData", "PROCESSOR_ARCHITECTURE"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	env = append(env, diskEnv(s, func(d diskRef) string { return diskDir(d.ID) })...)
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	// $PORT and other variables may appear in the command, e.g. "--port $PORT".
	vars := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	for i := range cmd.Args {
		cmd.Args[i] = os.Expand(cmd.Args[i], func(k string) string { return vars[k] })
	}
	write := []string{dir, tmp}
	for _, d := range s.Disks {
		write = append(write, diskDir(d.ID))
	}
	if err := isolate(cmd, nil, write...); err != nil {
		cancel()
		os.RemoveAll(tmp)
		return nil, nil, err
	}
	leave := confine(cmd, s.Resources)
	kill, err := startTree(cmd)
	if err != nil {
		leave()
		cancel()
		os.RemoveAll(tmp)
		return nil, nil, err
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		kill()
		if why := leave(); why != "" {
			err = errors.New(why)
		}
		os.RemoveAll(tmp)
		if err == nil {
			err = errors.New("процесс завершился")
		}
		done <- err
	}()
	return cancel, done, nil
}

// keepTunnels holds a few idle outgoing connections while replicas exist.
type hostTunnelPool struct {
	idle       atomic.Int32
	taken      chan struct{}
	url, token string
}

func (h *hoster) keepTunnels(ctx context.Context, addr, key string) {
	pool := &hostTunnelPool{url: addr, token: key, taken: make(chan struct{}, 1)}
	for ctx.Err() == nil {
		h.mu.Lock()
		need := len(h.reps) > 0
		h.mu.Unlock()
		if need && pool.idle.Load() < 8 {
			pool.idle.Add(1)
			go h.tunnel(pool)
			continue
		}
		select {
		case <-pool.taken: // a request took a tunnel: open the next one now
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (h *hoster) tunnel(pool *hostTunnelPool) {
	req, err := http.NewRequestWithContext(h.ctx, "GET", pool.url, nil)
	if err != nil {
		pool.idle.Add(-1)
		return
	}
	req.Header.Set("Authorization", "Bearer "+pool.token)
	req.Header.Set("X-Orbita-Name", h.node.Name)
	req.Header.Set("X-Orbita-Session", h.node.Session)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "orbita")
	resp, err := h.tunnelClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		if resp != nil {
			resp.Body.Close()
		}
		time.Sleep(3 * time.Second)
		pool.idle.Add(-1)
		return
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		resp.Body.Close()
		pool.idle.Add(-1)
		return
	}
	// Recycle idle tunnels so proxies on the way never see stale connections.
	timer := time.AfterFunc(50*time.Second, func() { rwc.Close() })
	opened := time.Now()
	br := bufio.NewReaderSize(rwc, 512)
	line, err := br.ReadSlice('\n')
	if err != nil && time.Since(opened) < 5*time.Second {
		time.Sleep(3 * time.Second) // Main hung up at once: do not hammer it
	}
	fresh := timer.Stop()
	pool.idle.Add(-1)
	select {
	case pool.taken <- struct{}{}:
	default:
	}
	if err != nil || !fresh {
		rwc.Close()
		return
	}
	h.serveStream(string(line), br, rwc, false)
}

func (h *hoster) serveDirect(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			c.SetDeadline(time.Now().Add(5 * time.Second))
			br := bufio.NewReaderSize(c, 512)
			line, err := br.ReadSlice('\n')
			if err != nil {
				c.Close()
				return
			}
			c.SetDeadline(time.Time{})
			h.serveStream(string(line), br, c, true)
		}()
	}
}

// serveStream answers a probe or connects a stream to a local replica.
func (h *hoster) serveStream(line string, r io.Reader, conn io.ReadWriteCloser, direct bool) {
	f := strings.Fields(line)
	secretOK := func(s string) bool { return subtle.ConstantTimeCompare([]byte(s), []byte(h.secret)) == 1 }
	if direct && len(f) == 2 && f[0] == "PROBE" {
		if secretOK(f[1]) {
			io.WriteString(conn, "ORBITA "+h.node.Session+"\n")
		}
		conn.Close()
		return
	}
	if len(f) < 2 || f[0] != "OPEN" || direct && (len(f) != 3 || !secretOK(f[2])) || !direct && len(f) != 2 {
		conn.Close()
		return
	}
	h.mu.Lock()
	port := 0
	if rep := h.reps[f[1]]; rep != nil && rep.alive {
		port = rep.port
	}
	h.mu.Unlock()
	if port == 0 {
		io.WriteString(conn, "ERR replica is not running\n")
		conn.Close()
		return
	}
	local, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		io.WriteString(conn, "ERR replica does not accept connections\n")
		conn.Close()
		return
	}
	if _, err := io.WriteString(conn, "OK\n"); err != nil {
		local.Close()
		conn.Close()
		return
	}
	go func() {
		io.Copy(local, r)
		if tc, ok := local.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()
	io.Copy(conn, local)
	local.Close()
	conn.Close()
}

// stopAll ends every replica and the hosting loops.
func (h *hoster) stopAll() {
	h.cancel()
	if h.ln != nil {
		h.ln.Close()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.reps {
		h.halt(r)
	}
}

// codeRoot returns the cache folder that contains dir.
func codeRoot(dir string) string {
	root := filepath.Join(workRoot, "code")
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return dir
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	return filepath.Join(root, first)
}
