package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

func token(role string) string {
	s := os.Getenv("CLUSTER_" + role + "_TOKEN")
	if len(s) < 32 {
		log.Fatalf("Set CLUSTER_%s_TOKEN (at least 32 characters)", role)
	}
	return s
}
func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

var unauthorized = errors.New("доступ запрещён: проверьте ключ и имя устройства")
var client = &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func call(base, path, secret string, in, out any) error {
	return send(context.Background(), client, base, path, secret, in, out)
}
func send(ctx context.Context, c *http.Client, base, path, secret string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	askLang(req.Header)
	req.Header.Set("Content-Type", "application/json")
	r, err := c.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode == 401 && r.Header.Get("X-Orbita-2FA") == "required" {
		msg, _ := io.ReadAll(io.LimitReader(r.Body, 512))
		return errors.New(string(bytes.TrimSpace(msg)))
	}
	if r.StatusCode == 401 {
		return unauthorized
	}
	if r.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(r.Body, 512))
		return fmt.Errorf("%s: %s %s", path, r.Status, bytes.TrimSpace(msg))
	}
	if w, ok := out.(io.Writer); ok {
		_, err = io.Copy(w, io.LimitReader(r.Body, 64<<20))
		return err
	}
	return json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(out)
}
func main() {
	if len(os.Args) < 2 {
		log.Fatal("cluster key | version | main | gateway | worker | run | check | export | templates | logs | redo | plugin | submit | status | download | storage | settings (use -h after command)")
	}
	cmd := os.Args[1]
	if cmd == "isolate" {
		isolateCLI(os.Args[2:]) // becomes the program of a task
		return
	}
	lang := systemLang()
	if cmd == "main" || cmd == "gateway" {
		lang = clusterLang() // servers keep their language until told otherwise
	}
	log.SetOutput(trWriter{os.Stderr, catalogs()[lang]})
	f := flag.NewFlagSet(cmd, flag.ExitOnError)
	switch cmd {
	case "key":
		fmt.Println(rand.Text() + rand.Text())
		return
	case "version":
		fmt.Println("orbita", version, runtime.GOOS+"/"+runtime.GOARCH)
		return
	case "gateway":
		hideKeys()
		runGateway(f)
		return
	case "main":
		public := f.String("url", os.Getenv("ORBITA_CONTROLLER_URL"), "with -ha: origin of this controller for gateways, https://main-a.example.net")
		ha := f.Bool("ha", false, "wait for PostgreSQL leadership, require shared -state storage")
		mirror := f.Bool("state-mirror", os.Getenv("ORBITA_STATE_MIRROR") == "on", "with -ha and -url: every controller has a -state folder of its own, a standby copies the files of the leader")
		addr := f.String("listen", "127.0.0.1:8080", "HTTP address behind TLS proxy")
		state := f.String("state", "jobs.json", "local data path; a jobs.json there is imported into an empty database")
		f.Parse(os.Args[2:])
		hideKeys()
		admin, worker := token("ADMIN"), os.Getenv("CLUSTER_WORKER_TOKEN")
		if worker != "" && len(worker) < 32 {
			log.Fatal("invalid shared key")
		}
		if subtle.ConstantTimeCompare([]byte(admin), []byte(worker)) == 1 {
			log.Fatal("tokens must differ")
		}
		rate, err := strconv.ParseUint(env("ORBITA_REPAIR_MIBPS", "64"), 10, 32)
		if err != nil {
			log.Fatal("ORBITA_REPAIR_MIBPS must be a non-negative integer")
		}
		// Check every setting before the election: a mistake must show at
		// once, not when a standby has to take over.
		gatewayKey := os.Getenv("CLUSTER_GATEWAY_TOKEN")
		if k := gatewayKey; k != "" && (len(k) < 32 || len(k) > 256 || sameKey(k, admin) || sameKey(k, worker)) {
			log.Fatal("use a separate CLUSTER_GATEWAY_TOKEN, 32-256 characters")
		}
		meshPeers, err := meshOrigins(os.Getenv("ORBITA_MESH_PEERS"))
		if err != nil {
			log.Fatal(err)
		}
		peers, err := peerAddresses(os.Getenv("ORBITA_PEERS"))
		if err != nil {
			log.Fatal(err)
		}
		if err := trustProxies(os.Getenv("ORBITA_TRUSTED_PROXIES")); err != nil {
			log.Fatal(err)
		}
		if *ha {
			ln, err := net.Listen("tcp", *addr)
			if err != nil {
				log.Fatal(err)
			}
			ln.Close()
			host, _ := os.Hostname()
			self = member{ID: host + " " + *addr, Host: host, Version: version}
			if *public != "" {
				if self.URL, err = clusterOrigin(*public); err != nil {
					log.Fatal("-url: ", err)
				}
			}
		}
		var copies *stateMirror
		if *mirror {
			if !*ha || self.URL == "" {
				log.Fatal("-state-mirror requires -ha and -url: controllers copy the files from each other")
			}
			copies = newStateMirror(*state, os.Getenv("ORBITA_DATABASE_URL"), admin)
		}
		q, err := openControllerWith(context.Background(), *state, os.Getenv("ORBITA_DATABASE_URL"), admin, worker, *ha, copies)
		if err != nil {
			log.Fatal(err)
		}
		log.Print("Main state: PostgreSQL")
		keep := q.pg.watch
		if *ha {
			keep = q.lead
		}
		go func() { log.Fatal(keep(context.Background())) }()
		q.repair.bytesPerSecond = int64(rate) << 20
		q.gatewayKey, q.meshPeers, q.peers = gatewayKey, meshPeers, peers
		q.envDomain = hostingDomain()
		q.sharedKey = worker != ""
		q.applySettings()
		crash, crashes := lastCrash(*state, time.Now())
		if pause := crashPause(crashes); pause > 0 {
			log.Printf("Main crashed %d times in %v, starting in %v; the last reason is in %s.crash.last", crashes, crashWindow, pause, *state)
			time.Sleep(pause)
		}
		if err := q.openSecrets(admin); err != nil {
			log.Fatal(err)
		}
		if q.mirrorBehind > 0 {
			q.Lock()
			q.tellCluster("mirror-late", fmt.Sprintf("новый управляющий узел работает с копией файлов, отставшей на %d с: последние результаты и журналы могут отсутствовать", int(q.mirrorBehind.Seconds())))
			q.Unlock()
		}
		if crash != "" {
			log.Printf("the previous run crashed: %s", crash)
			q.Lock()
			q.tellCluster("main-crashed", "Main перезапущен после сбоя: "+crash)
			q.Unlock()
		}
		if os.Getenv("ORBITA_ADMIN_2FA") == "off" && q.Security.TOTP != "" {
			// Recovery when the authenticator and the recovery codes are lost:
			// whoever edits the server's environment already owns Main.
			db := q.database
			db.Security.TOTP, db.Security.Recovery, db.Security.LastStep, db.Security.Since = "", nil, 0, 0
			db.Security.Epoch++
			if err := q.save(db); err != nil {
				log.Fatal(err)
			}
			q.refreshAuth()
			log.Print("two-step login of the administrator is turned off by ORBITA_ADMIN_2FA=off; remove the variable")
		}
		q.gh = newGitHub(env("ORBITA_GITHUB_API", "https://api.github.com"))
		if q.domain != "" {
			log.Printf("services are served at NAME.%s", q.domain)
		}
		go func() {
			for now := range time.Tick(5 * time.Second) {
				if !q.leading() {
					continue
				}
				q.Lock()
				q.expire(now)
				q.recordLoad(now)
				q.autoscale(now)
				q.placeServices(now)
				q.reconcileBuilds()
				q.failBrokenDeps(now)
				q.runSchedules(now)
				q.runRules(now)
				q.runCrons(now)
				q.watchSites(now)
				q.watchRollouts(now)
				q.runKept(now)
				q.watchCluster(now)
				q.watchNetwork(now)
				q.failLostMesh(now)
				q.dropMesh()
				q.sendNotifications()
				q.pruneDeployments()
				q.pruneLiveLogs(now)
				if now.Sub(q.lastLogs) > time.Hour {
					q.lastLogs = now
					days := q.Settings.LogDays
					go func() {
						q.pruneRunLogs(days, now)
						q.removeExports(now)
					}()
				}
				q.pruneHistory(now)
				q.Unlock()
			}
		}()
		go func() {
			for now := range time.Tick(time.Minute) {
				if !q.leading() {
					continue
				}
				q.watchBackups(now, backupPassword(admin))
				q.saveFlow() // often: a new leader goes on from here
				q.recheckDomains(now)
				q.pollGitHub()
				q.checkPlugins(now)
				q.tidyPlugins(now)
				q.watchRepos()
				q.runLife(now)
				q.Lock()
				q.moveCursors(now)
				q.pruneHeld(now)
				q.pruneFull(now)
				q.resumeMerges(now)
				q.Unlock()
				if now.Minute()%5 == 0 {
					q.saveStats()
				}
			}
		}()
		go func() {
			for now := range time.Tick(10 * time.Second) {
				q.checkPeers(now, false)
				if q.leading() {
					q.checkGateways(now, "")
				}
			}
		}()
		q.pg.writeBehind()
		go q.pg.endOnSignal()
		go q.watchLock()
		q.loadStats()
		go q.chainLoop(context.Background())
		go q.storageLoop()
		s := &http.Server{Addr: *addr, Handler: q.controllerHandler(q.api(admin, worker)), ReadHeaderTimeout: 20 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute}
		log.Printf("main %s listening on %s", version, *addr)
		log.Fatal(s.ListenAndServe())
	case "release-key", "sign-agents":
		releaseCLI(cmd, os.Args[2:])
		return
	case "backup-open":
		backupCLI(os.Args[2:])
		return
	case "storage":
		storageCLI(os.Args[2:])
		return
	case "settings":
		settingsCLI(os.Args[2:])
		return
	case "run", "check", "export", "templates", "logs", "redo":
		runCLI(cmd, os.Args[2:])
		return
	case "plugin":
		pluginCLI(os.Args[2:])
		return
	case "worker", "submit", "status", "download":
	default:
		log.Fatal("unknown command")
	}
	base := f.String("server", env("CLUSTER_SERVER", "http://127.0.0.1:8080"), "Main HTTPS origin")
	var r Resources
	cpuFlag, memFlag, diskFlag := &amount{v: 1}, &amount{v: 512}, &amount{max: true}
	var diskMiB int
	workFolder := ""
	if cmd == "submit" {
		f.IntVar(&r.CPU, "cpu", 1, "logical CPUs")
		f.IntVar(&r.MiB, "memory-mib", 512, "memory budget in MiB")
	}
	if cmd == "worker" {
		f.Var(cpuFlag, "cpu", "logical CPUs to offer, or max for all of them")
		f.Var(memFlag, "memory-mib", "memory to offer in MiB, or max for all but a small reserve")
		f.Var(diskFlag, "disk-mib", "disk space in the work folder to offer in MiB, or max (default) for all free space but a reserve")
		f.StringVar(&workFolder, "work-dir", "", "folder for runs, builds and the code cache (default: user cache folder)")
	}
	if cmd == "submit" {
		f.IntVar(&diskMiB, "disk-mib", 0, "disk space each run or part needs, in MiB")
	}
	var name, target, profiles, profile, wasm, program, command, input, title string
	var plan Plan
	var gpus, gpuVendor string
	var bench bool
	syncFolders := syncDirs{}
	var gpu, allowCode, allowHosting, allowDocker, storage, autoUpdate, detach bool
	var hostListen, hostPublic, hwid, labels string
	var peerListen string
	var meshListen string
	var peer, peerRelay bool
	var timeout, retries, priority int
	var wait time.Duration
	var id string
	var steps int64
	var dataset, pattern string
	var matches bool
	if cmd == "worker" {
		host, _ := os.Hostname()
		f.StringVar(&profiles, "profiles", "", "local JSON profile file")
		f.BoolVar(&gpu, "gpu", false, "offer the first video card, the same as -gpus 0: NVIDIA, else one with memory of its own")
		f.StringVar(&gpus, "gpus", "", "video cards to offer: numbers or makers (nvidia, amd, intel, apple) separated by commas, discrete, or all")
		f.Var(syncFolders, "sync-dir", "let the panel sync this folder with the storage: name=path, may be repeated")
		f.BoolVar(&bench, "bench", true, "run a short speed test after the first connection")
		f.StringVar(&name, "name", host, "unique worker name; auto = the computer's name with a random tail, kept in the work folder")
		f.DurationVar(&wait, "wait", 5*time.Second, "long-poll wait for new work (0 = poll every second)")
		f.BoolVar(&allowCode, "allow-code", false, "run programs uploaded by the administrator (trusted clusters only)")
		f.BoolVar(&allowHosting, "allow-hosting", false, "run long-lived services (web apps, sites) assigned by Main")
		f.BoolVar(&storage, "storage", true, "keep chunks of files from the cluster storage in the work folder")
		f.BoolVar(&peer, "peer", false, "exchange encrypted chunks with other devices directly; -peer=false forbids it whatever the panel says")
		f.StringVar(&meshListen, "mesh-listen", "", "serve Mesh groups behind a TLS proxy, e.g. 127.0.0.1:8792")
		f.StringVar(&peerListen, "peer-listen", "", "TLS address for direct chunk reads, e.g. :8791 (enables -peer)")
		f.BoolVar(&peerRelay, "peer-relay", false, "relay encrypted chunks via -peer-listen")
		f.BoolVar(&detach, "detach", false, "Windows: keep the agent running in the background, with agent.log next to it")
		f.BoolVar(&autoUpdate, "auto-update", true, "update this agent when Main has a newer one")
		f.StringVar(&labels, "labels", "", "comma-separated labels of this device for task constraints, e.g. ssd,fast-net")
		f.StringVar(&hwid, "hwid", "", "identity of the physical computer (default: detected); agents with the same one never keep the same data twice")
		f.BoolVar(&allowDocker, "allow-docker", false, "build and run container projects with Docker (root-equivalent access)")
		f.StringVar(&hostListen, "host-listen", "", "optional address for direct access from Main, e.g. :8790")
		f.StringVar(&hostPublic, "host-public", "", "address Main should use for direct access, e.g. 203.0.113.5:8790")
	}
	if cmd == "download" {
		f.StringVar(&id, "id", "", "task ID")
	}
	if cmd == "submit" {
		f.StringVar(&plan.Mode, "mode", "auto", "auto, single or distributed")
		f.StringVar(&plan.Merge, "merge", "", "json, lines or sum for distributed text")
		f.IntVar(&plan.PartMiB, "part-mib", 0, "memory per part in MiB")
		f.IntVar(&plan.Parts, "parts", 0, "pi intervals (0 = automatic)")
		f.StringVar(&wasm, "wasm", "", "WASI module file")
		f.StringVar(&program, "program", "", "program, script or zipped project to upload")
		f.StringVar(&command, "command", "", "how to start the uploaded program, e.g. \"python main.py\"")
		f.StringVar(&profile, "profile", "", "preinstalled program")
		f.StringVar(&title, "name", "", "task name")
		f.StringVar(&input, "input", "", "stdin text file")
		f.BoolVar(&gpu, "gpu", false, "require GPU")
		f.StringVar(&gpuVendor, "gpu-vendor", "", "with -gpu: makers of cards that will do, e.g. amd,intel, or any (default nvidia)")
		f.IntVar(&timeout, "timeout", 300, "timeout in seconds")
		f.IntVar(&retries, "retries", 0, "extra attempts after a failure (0-10)")
		f.IntVar(&priority, "priority", 0, "priority from -10 to 10, higher runs first")
		f.StringVar(&target, "target", "", "optional worker name")
		f.Int64Var(&steps, "steps", 10000000, "midpoints for pi integration")
		f.StringVar(&dataset, "dataset", "", "file in storage to process, one part per chunk")
		f.StringVar(&pattern, "pattern", "", "built-in search: count lines containing this text")
		f.BoolVar(&matches, "matches", false, "with -pattern: count every occurrence instead of lines")
	}
	f.Parse(os.Args[2:])
	if f.NArg() != 0 {
		log.Fatal("unexpected arguments")
	}
	u, err := url.Parse(*base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname()))) {
		log.Fatal("use https://host, or http:// only for this computer: 127.0.0.1 or host.docker.internal from a container")
	}
	u.Path = ""
	if cmd == "worker" {
		secret := token("WORKER")
		if detach && os.Getenv(detachedEnv) != "worker" {
			if err := background(); err != nil {
				log.Fatal(err)
			}
			return
		}
		hideKeys()
		startTrial()
		useGroups()
		cap, err := capacity()
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("device capacity: %d CPU, %d MiB", cap.CPU, cap.MiB)
		r = Resources{cpuFlag.resolve(cap.CPU), memFlag.resolve(cap.MiB - min(2048, cap.MiB/10))}
		if !r.valid() || !safeName.MatchString(name) {
			log.Fatal("invalid capacity or name (minimum 1 CPU, 128 MiB)")
		}
		if !r.fits(cap) {
			log.Fatal("requested resources exceed device or container capacity")
		}
		if err := limit(r); err != nil {
			log.Fatal(err)
		}
		runtime.GOMAXPROCS(r.CPU)
		debug.SetMemoryLimit(int64(r.MiB) * 1024 * 1024 * 85 / 100)
		if wait < 0 || wait > maxWait {
			log.Fatal("wait must be between 0 and 20s")
		}
		if workFolder != "" {
			if workRoot, err = filepath.Abs(workFolder); err != nil {
				log.Fatal(err)
			}
		}
		if name == "auto" {
			if name, err = autoName(); err != nil {
				log.Fatal(err)
			}
			log.Printf("device name: %s", name)
		}
		freeDisk, totalDisk := freeDiskMiB(workRoot)
		capDisk := max(0, totalDisk-diskReserve(totalDisk))
		disk := diskOffer(diskFlag, freeDisk, heldMiB(), totalDisk)
		log.Printf("work folder %s: %d GiB free, offering %d GiB", workRoot, freeDisk>>10, disk>>10)
		n := Node{InputStream: true, ReadsBlobs: true, Storage: storage && disk > 0, Resources: r, Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH, Session: rand.Text(), Version: version, Level: agentLevel, Engines: ownEngines(), Code: allowCode,
			DiskMiB: disk, Capacity: cap, CapacityDiskMiB: capDisk, CanCode: allowCode, CanHosting: allowHosting, CanGateway: runtime.GOOS != "android", Container: fileExists("/.dockerenv")}
		if allowCode {
			log.Print("uploaded programs are allowed on this device (-allow-code)")
		}
		clearMounts(workDir("tmp"))
		if allowCode || allowHosting {
			n.Isolation = setIsolation()
		}
		n.HWIDs = hardwareIDs(hwid)
		if peerRelay && peerListen == "" || peerListen != "" && !n.Storage {
			log.Fatal("-peer-relay requires -peer-listen and listening requires storage")
		}
		n.Peer, n.PeerRelay = peer || peerListen != "", peerRelay
		n.MeshHost = meshListen != ""
		switch n.DiskCrypt = diskEncryption(workRoot); n.DiskCrypt {
		case "on":
			log.Print("the disk of the work folder is encrypted")
		case "off":
			log.Print("the disk of the work folder is not encrypted; turn on BitLocker, FileVault or LUKS so code and data are unreadable at rest")
		}
		for _, l := range strings.Split(labels, ",") {
			if l = strings.TrimSpace(l); l != "" {
				n.Labels = append(n.Labels, l)
			}
		}
		if !validLabels(n.Labels) {
			log.Fatal("labels: up to 16 of letters, digits, dots, dashes and underscores")
		}
		if gpu && gpus == "" {
			gpus = "0"
		}
		programs, err := configure(&n, profiles, gpus)
		if err != nil {
			log.Fatal(err)
		}
		n.GPUName = n.GPU
		n.SyncDirs = syncFolders.names()
		if allowDocker {
			if n.Builders = detectBuilders(); len(n.Builders) > 0 {
				cleanupContainers(n.Name)
				log.Printf("docker: container builders %v", n.Builders)
			}
		}
		a := &agent{base: u.String(), key: secret, node: n, programs: programs, wait: wait, launch: r, launchDisk: disk,
			profilesFile: profiles, hostListen: hostListen, hostPublic: hostPublic, autoUpdate: autoUpdate, offered: n.GPUs, benchDue: bench && !fileExists(filepath.Join(workRoot, "bench.done"))}
		if a.benchDue {
			os.WriteFile(filepath.Join(workDir("."), "bench.done"), nil, 0o644)
		}
		n.CanMount, n.NoMount = canMount(allowCode)
		a.node.CanMount, a.node.NoMount = n.CanMount, n.NoMount
		if len(syncFolders) > 0 {
			a.sync = newSyncer(u.String(), secret, n, syncFolders)
		}
		if allowHosting {
			a.keep = newKeeper(u.String(), secret, n, func() *hoster { return a.hosting.Load() })
		}
		a.mesh = &meshWorker{base: u.String(), key: secret, node: n}
		denied := false
		if d := ownDigest(); len(d) >= 12 {
			a.node.Build = d[:12]
		}
		if err := canSelfUpdate(); err != nil {
			a.node.NoUpdate = err.Error()
		} else if !autoUpdate {
			a.node.NoUpdate = "автообновление выключено флагом -auto-update=false"
		}
		if allowHosting {
			if a.hoster, err = startHosting(u.String(), secret, n, hostListen, hostPublic); err != nil {
				log.Fatal(err)
			}
			a.node.Hosting = true
			a.hosting.Store(a.hoster)
			log.Print("hosting of services is enabled on this device (-allow-hosting)")
		}
		if n.Storage {
			blobDir = workDir("blobs")
			n.StoreID = folderID(blobDir)
			a.node.StoreID = n.StoreID
			a.storer = startStorage(u.String(), secret, n, blobDir)
			a.storer.mesh.Store(a.mesh)
			log.Printf("storage: chunks of files are kept in %s", blobDir)
		}
		f.Visit(func(fl *flag.Flag) { denied = denied || fl.Name == "peer" && !peer })
		a.peerLaunch = peerLaunch{peer: peer, relay: peerRelay, listen: peerListen, denied: denied}
		if a.applyPeer(""); peerListen != "" && a.node.PeerPort == 0 && !denied {
			log.Fatal("-peer-listen: the address is not available")
		}
		go a.mesh.keep()
		go func() {
			for {
				pruneCache(a.launchDisk)
				pruneRanges(rangeCacheMiB)
				time.Sleep(10 * time.Minute)
			}
		}()
		if n.MeshHost {
			go func() { log.Fatal(a.mesh.run(meshListen)) }()
		}
		run(a)
		return
	}
	var payload any
	if cmd == "submit" {
		t := Task{Resources: r, Name: title, Steps: steps, Target: target, Kind: "pi", GPU: gpu, Timeout: timeout, Retries: retries, Priority: priority, DiskMiB: diskMiB}
		if gpuVendor != "" {
			t.GPUVendors = strings.Split(gpuVendor, ",")
		}
		var data []byte
		if profile != "" {
			t.Kind = "local"
			t.Profile = profile
		}
		if wasm != "" {
			t.Kind = "wasm"
			data, err = os.ReadFile(wasm)
			if err != nil || len(data) > maxInline {
				log.Fatal("invalid wasm file")
			}
			t.Module = digest(data)
		}
		if program != "" {
			t.Kind = "program"
			data, err = os.ReadFile(program)
			if err != nil || len(data) == 0 || len(data) > maxInline {
				log.Fatal("program must be a readable file up to 32 MiB; send larger ones with cluster run")
			}
			t.File = cleanFile(filepath.Base(program))
			t.Command = command
			t.Module = digest(data)
		}
		if pattern != "" {
			t.Kind, t.Pattern = "grep", pattern
			if matches {
				t.Count = "matches"
			}
		}
		t.Dataset = dataset
		if plan.Mode != "distributed" && dataset == "" && !t.valid() {
			log.Fatal("invalid task parameters")
		}
		payload = request{Task: t, Binary: data, Plan: plan}
	}
	if cmd == "download" {
		if id == "" {
			log.Fatal("set -id")
		}
		if err := send(context.Background(), streamClient, u.String(), "download", token("ADMIN"), request{ID: id}, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	var out json.RawMessage
	if input != "" {
		err = submitFile(u.String(), token("ADMIN"), payload, input, &out)
	} else {
		err = call(u.String(), cmd, token("ADMIN"), payload, &out)
	}
	if err != nil {
		log.Fatal(err)
	}
	var pretty bytes.Buffer
	json.Indent(&pretty, out, "", "  ")
	fmt.Println(pretty.String())
}

// localHost reports addresses that never leave this computer, where a key may
// travel without TLS: loopback, and the host as seen from a Docker container.
func localHost(h string) bool {
	return h == "127.0.0.1" || h == "::1" || h == "localhost" || h == "host.docker.internal"
}
