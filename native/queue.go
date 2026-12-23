package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const version = "1.8"

// agentLevel grows with what agents can do (storage, encryption per chunk,
// disk encryption reports…); the panel asks to update agents below it.
const agentLevel = 12
const leaseTTL = 30 * time.Second

// Main fails a leased task once its own timeout plus this grace has elapsed,
// even when the agent keeps heartbeating.
const deadlineGrace = 30 * time.Second
const maxModule = 8 << 20

// maxCode limits an uploaded program or zipped project.
const maxCode = 32 << 20
const maxOutput = 64 << 10

// Larger outputs live in their own files so that jobs.json stays small.
const inlineOutput = 1 << 10
const maxAssigned = 32
const maxRetries = 10
const maxPriority = 10

var safeName = regexp.MustCompile("^[\\p{L}0-9._-]{1,64}$")

type Resources struct{ CPU, MiB int }

func (r Resources) valid() bool           { return r.CPU >= 1 && r.CPU <= 4096 && r.MiB >= 128 && r.MiB <= 1<<30 }
func (r Resources) fits(c Resources) bool { return r.CPU <= c.CPU && r.MiB <= c.MiB }

type Task struct {
	Stream *source `json:",omitempty"`
	Resources
	Name, Kind, Target, Profile, Input, Module string
	Timeout                                    int
	Steps                                      int64
	GPU                                        bool
	// GPUMiB is video memory the task needs; 0 with GPU takes the whole card.
	GPUMiB   int `json:",omitempty"`
	Retries  int `json:",omitempty"`
	Priority int `json:",omitempty"`
	// Command and File describe uploaded code ("program" tasks).
	Command string `json:",omitempty"`
	File    string `json:",omitempty"`
	// Build tasks of hosting projects: folder to build in, folder to pack,
	// deployment to report to, required OS, environment variables.
	Root        string            `json:",omitempty"`
	ArtifactDir string            `json:",omitempty"`
	Deploy      string            `json:",omitempty"`
	OS          string            `json:",omitempty"`
	Shared      bool              `json:",omitempty"`
	BuildEnv    map[string]string `json:",omitempty"`
	// Attach are stored files placed next to a run; PerFile: the run handles
	// one whole file, named in its input. Packages are for Python.
	Attach   []Attachment `json:",omitempty"`
	PerFile  bool         `json:",omitempty"`
	Packages []string     `json:",omitempty"`
	// DiskMiB is scratch space a run (or each part of a group) needs.
	DiskMiB int `json:",omitempty"`
	// Owner is the invited user who submitted the task; empty for the
	// administrator. Tasks of users run only on devices open to users.
	Owner string `json:",omitempty"`
	// Dataset is a file in storage processed by a distributed task, one
	// part per chunk; Blob is the chunk a part reads as its input.
	Dataset string `json:",omitempty"`
	Blob    string `json:",omitempty"`
	// Pattern and Count describe the built-in text search ("grep"): lines
	// containing the pattern, or all its occurrences.
	Pattern string `json:",omitempty"`
	Count   string `json:",omitempty"`
	// Image runs an OCI container image ("image" tasks) with Args; Files
	// are placed into the container, Workdir is its working folder.
	Image   string     `json:",omitempty"`
	Args    []string   `json:",omitempty"`
	Files   []TaskFile `json:",omitempty"`
	Workdir string     `json:",omitempty"`
	// Env adds environment variables to programs and containers.
	Env map[string]string `json:",omitempty"`
	// After lists tasks that must finish successfully first.
	After []string `json:",omitempty"`
	// Notify receives a CloudEvents notification when the task ends.
	Notify string `json:",omitempty"`
	// Labels: the task runs only on devices with all of them.
	Labels []string `json:",omitempty"`
	// InputFrom feeds the result of a finished task as input (a reduce
	// step after a distributed map).
	InputFrom string `json:",omitempty"`
	// OutPaths are files inside a container to keep as outputs (TES).
	OutPaths []string `json:",omitempty"`
	// OutputDir is the storage folder for output files.
	OutputDir string `json:",omitempty"`
	// BlobKey and BlobIV decrypt the chunk of a part of an encrypted file.
	BlobKey string `json:",omitempty"`
	BlobIV  string `json:",omitempty"`
	// BlobRelay: read the chunk through Main, which decrypts it (chunks of
	// the older scheme, until they are re-encrypted).
	BlobRelay bool `json:",omitempty"`
	// MeshToken and MeshParts let parts of a group talk through Main.
	MeshToken string `json:",omitempty"`
	MeshParts int    `json:",omitempty"`
}

// TaskFile is a file placed into a container: inline content or a URL the
// agent downloads.
type TaskFile struct {
	Path    string
	Content string `json:",omitempty"`
	URL     string `json:",omitempty"`
}

// relPath reports whether p is a safe relative folder inside a project.
func relPath(p string) bool {
	if p == "" || p == "." {
		return true
	}
	if len(p) > 200 || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.Contains(p, ":") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "" && p != "" {
			return false
		}
	}
	return true
}

func (t Task) valid() bool {
	if !t.Resources.valid() || len(t.Name) > 160 || t.Timeout < 0 || t.Timeout > maxTimeout || !validPackages(t.Packages) || len(t.Attach) > maxAttached || t.Target != "" && !safeName.MatchString(t.Target) {
		return false
	}
	if t.Retries < 0 || t.Retries > maxRetries || t.Priority < -maxPriority || t.Priority > maxPriority || t.DiskMiB < 0 || t.DiskMiB > 1<<30 || t.GPUMiB < 0 || t.GPUMiB > 1<<21 || t.GPUMiB > 0 && !t.GPU {
		return false
	}
	switch t.Kind {
	case "", "pi":
		return t.Steps >= int64(t.CPU) && t.Steps <= 10_000_000_000 && !t.GPU && t.Module == ""
	case "wasm":
		return len(t.Module) == 64 && safeName.MatchString(t.Module) && !t.GPU && t.CPU == 1
	case "local":
		return safeName.MatchString(t.Profile) && t.Module == ""
	case "program":
		return len(t.Module) == 64 && safeName.MatchString(t.Module) && safeName.MatchString(t.File) && len(t.Command) <= 1024 && !strings.ContainsAny(t.Command, "\x00\n\r")
	case "build":
		return len(t.Module) == 64 && safeName.MatchString(t.Module) && len(t.Command) <= 4096 && !strings.ContainsRune(t.Command, 0) &&
			relPath(t.Root) && relPath(t.ArtifactDir) && len(t.Deploy) <= 64 && len(t.BuildEnv) <= 64
	case "image":
		if !imageRef.MatchString(t.Image) || len(t.Args) > 256 || len(t.Files) > 32 || len(t.Workdir) > 256 || t.Workdir != "" && !strings.HasPrefix(t.Workdir, "/") {
			return false
		}
		size := 0
		for _, a := range t.Args {
			size += len(a)
		}
		for _, f := range t.Files {
			size += len(f.Content)
			if !strings.HasPrefix(f.Path, "/") || len(f.Path) > 256 || strings.Contains(f.Path, "..") || strings.ContainsAny(f.Path, ":,\x00") ||
				(f.Content == "") == (f.URL == "") || f.URL != "" && !strings.HasPrefix(f.URL, "https://") && !strings.HasPrefix(f.URL, "http://") {
				return false
			}
		}
		return size <= 1<<20 && t.Module == ""
	case "fetch":
		return strings.HasPrefix(t.Input, "http") && len(t.Input) <= 2000 && t.Root != "" && !t.GPU
	case "grep":
		return len(t.Pattern) >= 1 && len(t.Pattern) <= 1024 && !strings.ContainsAny(t.Pattern, "\n\r") && (t.Count == "" || t.Count == "lines" || t.Count == "matches") && !t.GPU && t.Module == "" &&
			(t.Blob == "" || blobName.MatchString(t.Blob))
	}
	return false
}

func (t Task) timeout() time.Duration {
	if t.Timeout <= 0 {
		return 300 * time.Second
	}
	return time.Duration(t.Timeout) * time.Second
}

type Result struct {
	Pi            float64
	Output, Error string
	DurationMS    int64
}
type Job struct {
	MeshSite   *meshSite `json:",omitempty"`
	InputBytes int64     `json:",omitempty"`
	Plan       *Plan     `json:",omitempty"`
	Parent     string    `json:",omitempty"`
	Index      int       `json:",omitempty"`
	Task
	ID, Worker, State string
	Created, Finished int64
	Result
	Attempts  int      `json:",omitempty"`
	Avoid     []string `json:",omitempty"`
	LastError string   `json:",omitempty"`
	Stored    bool     `json:",omitempty"`
	// Notified: the CloudEvents notification was sent.
	Notified bool `json:",omitempty"`
	// Outputs are files the task (or its parts) left in storage.
	Outputs []OutputFile `json:",omitempty"`
	// FailedParts of a group that keeps going past errors.
	FailedParts int `json:",omitempty"`
	// Spec is the part this job copies to outrun a slow device.
	Spec string `json:",omitempty"`
}

// root groups the parts of one distributed task for fair sharing.
func (j Job) root() string {
	if j.Parent != "" {
		return j.Parent
	}
	return j.ID
}

type Node struct {
	MeshHost      bool     `json:",omitempty"`
	MeshAuto      bool     `json:",omitempty"` // may lead groups over the exchange port
	MeshBytes     uint64   `json:",omitempty"`
	PeerPort      int      `json:",omitempty"`
	PeerAddrs     []string `json:",omitempty"`
	PeerPin       string   `json:",omitempty"`
	PeerReceived  uint64   `json:",omitempty"`
	RelayReceived uint64   `json:",omitempty"`
	PeerForwarded uint64   `json:",omitempty"`
	Peer          bool     `json:",omitempty"`
	PeerRelay     bool     `json:",omitempty"`
	InputStream   bool
	// Storage: the agent keeps chunks of files; ReadsBlobs: its tasks can
	// read chunks as input.
	Storage bool `json:",omitempty"`
	// DiskCrypt: whether the disk of the work folder is encrypted by the
	// operating system (BitLocker, FileVault, dm-crypt): "on", "off" or "".
	DiskCrypt  string `json:",omitempty"`
	ReadsBlobs bool   `json:",omitempty"`
	// HWIDs are hashes of the computer's identifiers: copies of data never
	// share one physical computer.
	HWIDs []string `json:",omitempty"`
	// Labels describe the device for task constraints, e.g. ssd or fast-net.
	Labels []string `json:",omitempty"`
	Resources
	Name, OS, Session string
	Profiles          []string
	GPU               string
	UsedCPU, UsedMiB  float64
	Version           string `json:",omitempty"`
	Level             int    `json:",omitempty"`
	// Build is the start of the SHA-256 of the agent's file; NoUpdate says
	// why it cannot update itself, empty when it can.
	Build    string `json:",omitempty"`
	NoUpdate string `json:",omitempty"`
	// Code is set when the device owner allows uploaded programs.
	Code bool `json:",omitempty"`
	// Hosting is set when the device accepts long-running services.
	Hosting bool `json:",omitempty"`
	// DiskMiB is the disk space offered for work, FreeDiskMiB what is free now.
	DiskMiB     int `json:",omitempty"`
	FreeDiskMiB int `json:",omitempty"`
	// What the device allows at most: the panel may change settings within it.
	Capacity        Resources `json:",omitzero"`
	CapacityDiskMiB int       `json:",omitempty"`
	CanCode         bool      `json:",omitempty"`
	CanHosting      bool      `json:",omitempty"`
	GPUName         string    `json:",omitempty"`
	// GPUFound is the card in the device even when the owner did not offer
	// it; GPUMiB is its memory, GPUUsedMiB what is in use now.
	GPUFound           string `json:",omitempty"`
	GPUMiB, GPUUsedMiB int    `json:",omitempty"`
	// Arch of the agent: amd64 or arm64; empty before 1.6.
	Arch      string `json:",omitempty"`
	ConfigRev int    `json:",omitempty"`
	// CanGateway: the device may serve visitors; Edge is how that goes.
	CanGateway bool           `json:",omitempty"`
	Edge       *gatewayStatus `json:",omitempty"`
	Container  bool           `json:",omitempty"`
	// Builders lists container builders available with -allow-docker.
	Builders []string `json:",omitempty"`
}
type Poll struct {
	Node
	Results map[string]Result
	// Active lists the tasks the agent is running right now. Main uses it to
	// re-adopt work after a restart and to skip resending known inputs.
	Active []string `json:",omitempty"`
	// WaitMS lets Main hold the request until the assignment changes.
	WaitMS int `json:",omitempty"`
}
type lease struct {
	Owner          string
	Until, Started time.Time
}
type presence struct {
	Node
	Seen time.Time
	Key  string
	IP   string // where Main sees the device
}
type database struct {
	Jobs   []Job
	Keys   map[string]string
	Paused map[string]bool
	// JoinTokens each connect any number of devices (jointoken.go).
	JoinTokens []JoinToken `json:",omitempty"`
	// GatewayKeys let gateways in (control.go).
	GatewayKeys []GatewayKey `json:",omitempty"`
	// Hosting: services, invited users and devices open to their services.
	Services []Service `json:",omitempty"`
	Tenants  []Tenant  `json:",omitempty"`
	Invites  []Invite  `json:",omitempty"`
	// Roles of users, the highest first.
	Roles  []Role          `json:",omitempty"`
	Shared map[string]bool `json:",omitempty"`
	// RequireDiskCrypt: code runs only on devices with an encrypted disk.
	RequireDiskCrypt bool `json:",omitempty"`
	// Agents holds settings changed in the panel, applied without a restart.
	Agents map[string]AgentSettings `json:",omitempty"`
	// Projects: git or upload driven apps with deployments and domains.
	Projects    []Project    `json:",omitempty"`
	Deployments []Deployment `json:",omitempty"`
	Domains     []Domain     `json:",omitempty"`
	Settings    Settings     `json:",omitzero"`
	// Schedules repeat tasks by cron expressions.
	Schedules []Schedule `json:",omitempty"`
	// Storage: chunks by digest and the files made of them, folders,
	// resumable uploads, shared folders, public links and the key that
	// encrypts chunks on devices.
	Folders    []Folder        `json:",omitempty"`
	Uploads    []UploadSession `json:",omitempty"`
	Grants     []Grant         `json:",omitempty"`
	Shares     []Share         `json:",omitempty"`
	StorageKey string          `json:",omitempty"`
	// S3 API: access keys and multipart uploads in progress.
	S3Keys    []S3Key    `json:",omitempty"`
	S3Uploads []S3Upload `json:",omitempty"`
	// Sealed maps code, archives and build results (by the SHA-256 of
	// their plain bytes) to the encrypted chunk that keeps them.
	Sealed map[string]string `json:",omitempty"`
	// S3Targets are external buckets that keep copies of chunks.
	S3Targets []S3Target `json:",omitempty"`
	// Security: the administrator's second factor and access tokens.
	Security AdminSecurity   `json:",omitzero"`
	Blobs    map[string]Blob `json:",omitempty"`
	Files    []StoredFile    `json:",omitempty"`
	// Pending writes are published only after the transaction succeeds.
	blobWrites map[string]*Blob
	newFile    *StoredFile
}
type counters struct {
	DirectBytes, RelayBytes                                                 uint64
	Polls, Results, Failed, Retried, Timeouts, Submitted, Saves, Speculated uint64
	SaveSeconds                                                             float64
	SavedBytes                                                              int
}

// loadPoint is one point of the cluster load history shown on the overview.
type loadPoint struct {
	T                int64
	CPU, MiB         int
	UsedCPU, UsedMiB float64
	Running, Pending int
	// Disk offered to the cluster and taken by tasks, copies and stored data.
	DiskMiB, UsedDiskMiB int `json:",omitempty"`
	GPUMiB, UsedGPUMiB   int `json:",omitempty"`
}

const historySize = 240 // 20 minutes at one sample per 5 seconds

type queue struct {
	edgeOnly     bool
	hits         []siteHit // with edgeOnly: requests to report to Main
	gatewayKey   string
	gateways     map[string]*gatewayInfo
	edgeChecks   map[string]gatewayCheck
	certLeases   map[string]certificateLease
	gateSecret   []byte // with edgeOnly: signs the password cookies of projects
	peerLinks    map[string]peerLink
	netWatch     netWatch
	flow         []flowHour
	mainBytes    atomic.Uint64
	members      []member // controllers, with -ha
	tookFrom     string   // the controller this one replaced
	meshPeers    map[string]string
	meshLost     map[string]time.Time // running groups without their coordinator, since
	claims       map[string]claim
	unconfirmed  map[string]bool // claims of the previous controller, until their agents report
	recoverUntil time.Time
	peers        map[string]string // administrator-defined listener addresses, immutable
	jobs         jobIndex
	history      []loadPoint
	sync.Mutex
	file string
	database
	pg      *postgresStore
	catalog *storageCatalog
	// savedCore is the state PostgreSQL has, without its tables.
	savedCore   []byte
	repair      repairState
	storageWake chan struct{}
	bufferDirty atomic.Bool
	checking    map[string]bool
	leases      map[string]lease
	nodes       map[string]presence
	changed     chan struct{}
	stats       counters
	started     time.Time
	auditMu     sync.Mutex
	denied      time.Time
	// Hosting state that is rebuilt from agents after a restart.
	replicas   map[string]*replica
	hosts      map[string]*hostInfo
	avoid      map[string]time.Time // service/device pairs to skip after a failure
	traffic    map[string]*serviceTraffic
	stores     map[string]chan net.Conn // idle storage connections per agent
	uploading  map[string]int           // chunks of uploads in progress
	scrubState scrubInfo
	// lastMachine remembers the computer of devices seen since Main started.
	lastMachine map[string]string
	// unknown are chunks on devices Main has no record of; surveyed is when
	// each device was last compared with the catalogue.
	unknown  map[string]map[string]unknownChunk
	surveyed map[string]time.Time
	views    map[string]*panelView
	watch    watchState
	davLocks map[string]*davLockInfo
	cronRuns map[string]*cronRun
	sites    map[string]*siteStats
	// down: projects without a working copy since; zero once reported.
	down       map[string]time.Time
	lastExpire time.Time
	surveying  atomic.Bool
	mainIPs    []string             // IPv4 addresses of the public host of Main
	lastHit    map[string]time.Time // last request per service, for sleeping
	artifacts  map[string]artifactRef
	gh         *github
	seal       *sealer
	domain     string // optional wildcard domain for services
	// chunkMaster is the storage key, set when the queue opens and never
	// changed, so it is read without the lock.
	chunkMaster []byte
	// envDomain is ORBITA_HOSTING_DOMAIN; the settings may replace it.
	envDomain string
	lastPrune time.Time
	// sharedKey: agents may join with the shared CLUSTER_WORKER_TOKEN.
	sharedKey bool
	// Two-step login: the published state, a secret being set up and
	// recent wrong codes.
	authState atomic.Pointer[authSnap]
	// Two-step login by user, "" is the owner.
	pendingTOTP map[string]pendingFactor
	codeFails   map[string][]time.Time
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func openQueue(file string) (*queue, error) {
	return openQueueWithDatabase(file, "")
}

func openQueueWithDatabase(file, url string) (*queue, error) {
	q := &queue{file: file, storageWake: make(chan struct{}, 1), database: database{Jobs: []Job{}, Keys: map[string]string{}, Paused: map[string]bool{}, Shared: map[string]bool{}},
		leases: map[string]lease{}, nodes: map[string]presence{}, changed: make(chan struct{}), started: time.Now(),
		replicas: map[string]*replica{}, hosts: map[string]*hostInfo{}, avoid: map[string]time.Time{}, traffic: map[string]*serviceTraffic{}, lastHit: map[string]time.Time{}, artifacts: map[string]artifactRef{},
		gh: newGitHub("https://api.github.com"), seal: newSealer("")}
	marker := file + ".postgres"
	writeSeed := false
	seed := func() (database, error) {
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			return database{}, fmt.Errorf("refusing to import potentially stale JSON after PostgreSQL migration, check database and %s", marker)
		}
		db := q.database
		b, e := os.ReadFile(file)
		switch {
		case errors.Is(e, os.ErrNotExist):
			writeSeed = true
			db.Settings.HistoryDays = newHistoryDays
		case e != nil:
			return database{}, e
		case strings.HasPrefix(strings.TrimSpace(string(b)), "["):
			if e = json.Unmarshal(b, &db.Jobs); e != nil {
				return database{}, e
			}
			for i := range db.Jobs {
				j := &db.Jobs[i]
				j.Kind = "pi"
				j.Timeout = 300
				j.Name = "π"
				j.State = "pending"
				if j.Pi != 0 {
					j.State = "done"
				}
			}

		default:
			db = database{}
			if e = json.Unmarshal(b, &db); e != nil {
				return database{}, e
			}
		}
		if db.StorageKey == "" {
			for _, b := range db.Blobs {
				if b.IV != "" {
					return database{}, errors.New("encrypted chunks without a storage key, restore a complete backup")
				}
			}
			key := make([]byte, 32)
			rand.Read(key)
			db.StorageKey = hex.EncodeToString(key)
			writeSeed = true
		}
		migrateQuotas(&db)
		return db, validateState(db)
	}
	var err error
	if url != "" {
		q.pg, q.database, err = openPostgres(url, seed)
	} else {
		q.database, err = seed()
	}
	if err != nil {
		return nil, err
	}
	if err = validateState(q.database); err != nil {
		if q.pg != nil {
			q.pg.close()
		}
		return nil, err
	}
	if q.pg != nil {
		if err = atomicWrite(marker, []byte("PostgreSQL is authoritative. The JSON file is not updated.\n")); err != nil {
			q.pg.close()
			return nil, err
		}
	}
	if q.Shared == nil {
		q.Shared = map[string]bool{}
	}
	migrateQuotas(&q.database)
	if slices.ContainsFunc(q.Jobs, func(j Job) bool { return j.State == "done" }) || len(q.Projects) > 0 {
		q.Settings.Onboarded = true // clusters of earlier versions
	}
	q.storageKey()
	q.refreshAuth()
	q.initStorage()
	if writeSeed && q.pg == nil {
		if err := q.save(q.database); err != nil {
			return q, err
		}
	}
	return q, q.repairNames()
}

func validateState(db database) error {
	key, err := hex.DecodeString(db.StorageKey)
	if db.Keys == nil || db.Paused == nil || err != nil || len(key) != 32 {
		return errors.New("invalid queue state or storage key")
	}
	return nil
}

func atomicWrite(file string, data []byte) error {
	f, e := os.CreateTemp(filepath.Dir(file), ".queue-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e == nil {
		e = os.Rename(f.Name(), file)
	}
	return e
}

// notify wakes long polls and live panels. Called with q locked.
func (q *queue) notify() {
	close(q.changed)
	q.changed = make(chan struct{})
}
func (q *queue) outputPath(id string) string { return q.file + ".out." + id }

// output returns the full text result, wherever it is stored.
func (q *queue) output(j Job) string {
	if !j.Stored {
		return j.Output
	}
	b, err := os.ReadFile(q.outputPath(j.ID))
	if err != nil {
		log.Print(err)
		return "[результат недоступен: " + err.Error() + "]"
	}
	return string(b)
}
func (q *queue) storeOutput(j *Job) {
	if len(j.Output) <= inlineOutput {
		return
	}
	if err := atomicWrite(q.outputPath(j.ID), []byte(j.Output)); err != nil {
		log.Print(err) // keep it inline rather than lose it
		return
	}
	j.Output, j.Stored = "", true
}
func (q *queue) removeOutput(j Job) {
	if j.Stored {
		os.Remove(q.outputPath(j.ID))
	}
}

func (q *queue) expire(now time.Time) {
	// When Main itself stood still (an overloaded or suspended server),
	// agents could not report in: that time does not count against them.
	real := time.Now()
	if gap := real.Sub(q.lastExpire); !q.lastExpire.IsZero() && gap > 12*time.Second {
		log.Printf("main was stalled for %v; devices get that time back", gap.Round(time.Second))
		for id, l := range q.leases {
			l.Until = l.Until.Add(gap)
			q.leases[id] = l
		}
		for id, p := range q.nodes {
			p.Seen = p.Seen.Add(gap)
			q.nodes[id] = p
		}
	}
	q.lastExpire = real
	changed := false
	for id, l := range q.leases {
		if !l.Until.After(now) {
			delete(q.leases, id)
			changed = true
		}
	}
	for id, p := range q.nodes {
		if !p.Seen.Add(leaseTTL).After(now) {
			q.disconnectNodeLocked(id, now)
			q.dropHost(id)
			changed = true
		}
	}
	if changed {
		q.notify()
	}
}

// deadlines fails or retries leased tasks that outlived their timeout.
func (q *queue) deadlines(now time.Time) {
	if len(q.leases) == 0 {
		return
	}
	db := q.database
	db.Jobs = nil
	for _, i := range q.leased("") {
		j := q.Jobs[i]
		l := q.leases[j.ID]
		if now.Before(l.Started.Add(j.timeout() + deadlineGrace)) {
			continue
		}
		if db.Jobs == nil {
			db.Jobs = slices.Clone(q.Jobs)
		}
		q.stats.Timeouts++
		q.settle(&db, i, Result{Error: "Main: превышен тайм-аут выполнения", DurationMS: now.Sub(l.Started).Milliseconds()}, q.nodes[l.Owner].Name, now)
		delete(q.leases, j.ID)
	}
	if db.Jobs != nil {
		q.finishGroups(&db, now)
		if err := q.save(db); err != nil {
			log.Print(err)
		}
	}
}

// settle records a result in db.Jobs[i]. Failed tasks with retries left go
// back to the queue and prefer another device next time.
func (q *queue) settleOne(db *database, i int, r Result, worker string, now time.Time) {
	j := db.Jobs[i]
	if j.Kind == "pi" && r.Error == "" && (r.Pi < 3 || r.Pi > 4) {
		r.Error = "invalid pi"
	}
	if r.Error != "" && j.Attempts < j.Retries {
		j.Attempts++
		j.LastError = worker + ": " + r.Error
		if len(j.LastError) > 2048 {
			j.LastError = j.LastError[:2048]
		}
		if worker != "" && !slices.Contains(j.Avoid, worker) && len(j.Avoid) < 16 {
			j.Avoid = append(slices.Clone(j.Avoid), worker)
		}
		db.Jobs[i] = j
		q.stats.Retried++
		return
	}
	j.State = "done"
	if r.Error == "" && !db.Settings.Onboarded {
		db.Settings.Onboarded = true // the first steps are behind
	}
	if r.Error != "" {
		j.State = "failed"
		q.stats.Failed++
	}
	j.Result = r
	j.Worker = worker
	j.Finished = now.Unix()
	q.tellFailed(j)
	q.storeOutput(&j)
	db.Jobs[i] = j
}

// eligible reports whether node n could ever run j, ignoring current load.
func (q *queue) eligible(j Job, n Node) bool {
	return !q.Paused[n.Name] && (j.Stream == nil || n.InputStream) && (j.Blob == "" || n.ReadsBlobs) && (j.Target == "" || j.Target == n.Name) &&
		(j.Kind != "image" || n.Code && slices.Contains(n.Builders, "image")) && (j.Kind != "fetch" || n.Storage && !q.Agents[n.Name].Drain) && (j.InputFrom == "" || n.ReadsBlobs) && q.hasLabels(j, n) &&
		j.Resources.fits(n.Resources) && (n.Level >= attachLevel || len(j.Attach) == 0 && len(j.Packages) == 0 && !j.PerFile && j.Timeout <= 86400) && j.DiskMiB <= n.DiskMiB && q.videoFits(j, n) && (j.Kind != "local" || slices.Contains(n.Profiles, j.Profile)) && (j.Kind != "program" && j.Kind != "build" || n.Code) &&
		(j.OS == "" || j.OS == n.OS) && (!j.Shared || q.Shared[n.Name]) && q.cryptOK(j, n)
}

// cryptOK applies the rule that code runs only on encrypted disks. Fetches
// write ciphertext and text search reads in memory, so they run anywhere.
func (q *queue) cryptOK(j Job, n Node) bool {
	return !q.RequireDiskCrypt || n.DiskCrypt == "on" || j.Kind == "fetch" || j.Kind == "grep"
}

func (q *queue) poll(p Poll, now time.Time, key string) ([]Job, error) {
	for session, old := range q.nodes {
		if (old.Name == p.Name && session != p.Session) || (session == p.Session && (old.Key != key || old.Name != p.Name)) {
			return nil, bad("Имя устройства уже занято. После отключения устройства повторное подключение возможно через 30 секунд.")
		}
	}
	old, known := q.nodes[p.Session]
	if !known {
		if err := q.bindDevice(p.Name, key); err != nil {
			return nil, err
		}
		defer q.notify()
	}
	q.nodes[p.Session] = presence{p.Node, now, key, old.IP}
	if known && p.PeerReceived >= old.PeerReceived && p.RelayReceived >= old.RelayReceived && p.MeshBytes >= old.MeshBytes {
		q.addFlow(now, flowHour{Direct: p.PeerReceived - old.PeerReceived, Relay: p.RelayReceived - old.RelayReceived, Mesh: p.MeshBytes - old.MeshBytes})
	}
	if !known || old.Storage != p.Storage || !slices.Equal(old.HWIDs, p.HWIDs) {
		if old.Storage && !p.Storage {
			q.dropStoreLocked(p.Session)
		}
		q.syncTopologyLocked(now)
	}
	q.stats.Polls++
	if len(p.Active)+len(p.Results) > 0 {
		// After a restart of Main the agent keeps working. Re-adopt its tasks.
		adopt := func(id string) {
			i := q.position(id)
			if i < 0 {
				return
			}
			j := q.Jobs[i]
			if j.State != "pending" || j.Plan != nil || q.leases[id].Owner != "" || j.Target != "" && j.Target != p.Name || j.Kind == "local" && !slices.Contains(p.Profiles, j.Profile) || (j.Kind == "program" || j.Kind == "build") && !p.Code {
				return
			}
			start := now
			if q.claims != nil {
				c, ok := q.claims[id]
				if !ok || c.session != p.Session || c.name != p.Name || c.key != key {
					return
				}
				start = c.started
				delete(q.unconfirmed, id)
			}
			q.leases[id] = lease{Owner: p.Session, Until: now.Add(leaseTTL), Started: start}
		}
		for _, id := range p.Active {
			adopt(id)
		}
		for id := range p.Results {
			adopt(id)
		}
	}
	if len(p.Results) > 0 {
		for _, r := range p.Results {
			if len(r.Output) > maxOutput*2 || len(r.Error) > 8192 || r.DurationMS < 0 {
				return nil, bad("некорректный результат")
			}
		}
		db := q.database
		db.Jobs = nil
		for id, r := range p.Results {
			i := q.position(id)
			if i < 0 || q.leases[id].Owner != p.Session || q.Jobs[i].State != "pending" {
				continue
			}
			if db.Jobs == nil {
				db.Jobs = slices.Clone(q.Jobs)
			}
			q.stats.Results++
			q.settle(&db, i, r, p.Name, now)
			delete(q.leases, id)
		}
		if db.Jobs != nil {
			q.finishGroups(&db, now)
			if err := q.save(db); err != nil {
				return nil, err
			}
			q.reconcileBuilds()
		}
	}
	// Group budgets span all machines. Outstanding leases survive heartbeats.
	type limit struct {
		left    int
		started bool
		busy    map[string]bool
	}
	limits := map[string]*limit{}
	idx := q.index()
	if idx.groups {
		for _, i := range idx.pending {
			if j := &q.Jobs[i]; j.Plan != nil {
				limits[j.ID] = &limit{left: min(j.CPU/max(1, j.Plan.PartCPU), j.MiB/j.Plan.PartMiB), started: idx.begun[j.ID], busy: map[string]bool{}}
			}
		}
	}
	leased := q.leased("")
	for _, i := range leased {
		part := &q.Jobs[i]
		if g := limits[part.Parent]; g != nil {
			g.left--
			g.busy[q.leases[part.ID].Owner] = true
		}
	}
	free := p.Resources
	if held := q.reserved(p.Session); held != (Resources{}) {
		free.CPU -= held.CPU
		free.MiB -= held.MiB
	}
	// Disk: the offered budget minus what runs here, never more than is free now.
	disk := p.DiskMiB - q.reservedDisk(p.Session)
	measured := p.FreeDiskMiB
	gpu := newGPURoom(p.Node, q.videoMiB(p.Node))
	assigned := []Job{}
	take := func(j Job) {
		l := q.leases[j.ID]
		if l.Owner == "" {
			l.Started = now
		}
		l.Owner = p.Session
		l.Until = now.Add(leaseTTL)
		q.leases[j.ID] = l
		free.CPU -= j.CPU
		free.MiB -= j.MiB
		disk -= j.DiskMiB
		if l.Started.Equal(now) {
			measured -= j.DiskMiB // new work will fill the volume
		}
		gpu.take(j, l.Started.Equal(now))
		assigned = append(assigned, j)
	}
	running := map[string]int{}
	for id := range q.leases {
		if i := q.position(id); i >= 0 && q.Jobs[i].State != "pending" {
			delete(q.leases, id)
		}
	}
	for _, i := range leased {
		j := q.Jobs[i]
		running[j.root()]++
		if q.leases[j.ID].Owner == p.Session {
			take(j)
		}
	}
	gang := map[string]bool{}
	allowed := func(j Job) bool {
		if j.Parent != "" {
			g := limits[j.Parent]
			if g == nil || g.left <= 0 {
				return false
			}
			if j.MeshToken != "" {
				ok, seen := gang[j.Parent]
				if !seen {
					root, _ := q.find(j.Parent)
					waiting, started := 0, idx.begun[j.Parent]
					for _, i := range idx.pending {
						if x := &q.Jobs[i]; x.Parent == j.Parent && x.Spec == "" {
							if q.leases[x.ID].Owner == "" && !q.unconfirmed[x.ID] {
								waiting++
							} else {
								started = true
							}
						}
					}
					ok = started || q.gangReady(root, waiting) && q.meshReady(root, j.Task, now)
					gang[j.Parent] = ok
				}
				if !ok {
					return false
				}
			}
			// Leave room in the first wave for other eligible machines to poll.
			if !g.started && g.busy[p.Session] && now.Unix()-j.Created < 3 && j.MeshToken == "" {
				reserve := 0
				for id, n := range q.nodes {
					if !g.busy[id] && q.eligible(j, n.Node) {
						reserve++
					}
				}
				if g.left <= reserve {
					return false
				}
			}
		}
		// A failed attempt prefers another device while one is online.
		if slices.Contains(j.Avoid, p.Name) {
			for id, n := range q.nodes {
				if id != p.Session && !slices.Contains(j.Avoid, n.Name) && q.eligible(j, n.Node) {
					return false
				}
			}
		}
		return true
	}
	if !q.Paused[p.Name] {
		var candidates []int
		for _, i := range idx.pending {
			if j := q.Jobs[i]; j.Plan == nil && q.leases[j.ID].Owner == "" && !q.heldForRecovery(j.ID, now) && q.eligible(j, p.Node) && q.depsState(j) == "done" {
				candidates = append(candidates, i)
			}
		}
		picked := map[int]bool{}
		// Highest priority first, then the task tree with the fewest running
		// parts (fair share between groups), then submission order.
		// Data locality: a part whose chunk lies here comes first; a part
		// whose chunk lies on another device that is online waits a little
		// for that device before it is read over the network.
		local := func(j Job) bool { return j.Blob != "" && slices.Contains(q.Blobs[j.Blob].Holders, p.Name) }
		better := func(a, b Job) bool {
			if a.Priority != b.Priority {
				return a.Priority > b.Priority
			}
			if la, lb := local(a), local(b); la != lb {
				return la
			}
			return running[a.root()] < running[b.root()]
		}
		holderOnline := map[string]bool{}
		for _, n := range q.nodes {
			if n.Storage && !q.Paused[n.Name] {
				holderOnline[n.Name] = true
			}
		}
		remote := func(j Job) bool {
			if j.Blob == "" || local(j) || now.Unix()-j.Created > 20 {
				return false
			}
			return slices.ContainsFunc(q.Blobs[j.Blob].Holders, func(h string) bool { return holderOnline[h] })
		}
		// Tasks of users stay within their pool and CPU-hours.
		var budgets map[string]*budget
		fitsBudget := func(j Job) bool {
			if j.Owner == "" {
				return true
			}
			if budgets == nil {
				budgets = q.taskBudgets(now)
			}
			b := budgets[j.Owner]
			return b != nil && j.CPU <= b.cpu && j.MiB <= b.mib && j.DiskMiB <= b.disk && b.hours > 0
		}
		slots := q.taskSlots(p.Name)
		for len(assigned) < slots {
			best := -1
			for _, i := range candidates {
				j := q.Jobs[i]
				if picked[i] || !j.Resources.fits(free) || !gpu.fits(j) || j.DiskMiB > 0 && (j.DiskMiB > disk || j.DiskMiB > measured) || !fitsBudget(j) || remote(j) {
					continue
				}
				if best >= 0 && !better(j, q.Jobs[best]) {
					continue
				}
				if allowed(j) {
					best = i
				}
			}
			if best < 0 {
				break
			}
			picked[best] = true
			j := q.Jobs[best]
			if b := budgets[j.Owner]; b != nil {
				b.cpu -= j.CPU
				b.mib -= j.MiB
				b.disk -= j.DiskMiB
			}
			if g := limits[j.Parent]; g != nil {
				g.left--
				g.busy[p.Session] = true
			}
			running[j.root()]++
			take(j)
		}
		// Spare room may outrun a slow part of a nearly finished group.
		if len(assigned) < slots && q.pendingGroups() {
			if c, ok := q.straggler(p.Node, free, &gpu, now); ok {
				take(c)
			}
		}
	}
	for i := range assigned {
		if assigned[i].MeshToken != "" {
			root, _ := q.find(assigned[i].Parent)
			assigned[i].MeshSite = root.MeshSite
		}
		if !slices.Contains(p.Active, assigned[i].ID) {
			assigned[i].Attach = q.allAttached(assigned[i])
		}
	}
	// The agent already has the input of tasks it is running.
	if len(p.Active) > 0 {
		for i := range assigned {
			if slices.Contains(p.Active, assigned[i].ID) {
				assigned[i].Input = ""
				assigned[i].Avoid = nil
				assigned[i].LastError = ""
			}
		}
	}
	if err := q.recordClaims(assigned, p, key); err != nil {
		return nil, err
	}
	return assigned, nil
}

// recordLoad appends a load point. Called with q locked.
func (q *queue) recordLoad(now time.Time) {
	var s loadPoint
	s.T = now.Unix()
	for session, p := range q.nodes {
		s.CPU += p.CPU
		s.MiB += p.MiB
		s.UsedCPU += p.UsedCPU
		s.UsedMiB += p.UsedMiB
		s.DiskMiB += p.DiskMiB
		s.UsedDiskMiB += q.reservedDisk(session)
		if p.GPU != "" {
			s.GPUMiB += p.GPUMiB
			s.UsedGPUMiB += p.GPUUsedMiB
		}
	}
	for _, i := range q.index().pending {
		j := &q.Jobs[i]
		if j.Plan != nil {
			continue
		}
		if _, ok := q.leases[j.ID]; ok {
			s.Running++
		} else {
			s.Pending++
		}
	}
	q.history = append(q.history, s)
	if len(q.history) > historySize {
		q.history = slices.Clone(q.history[len(q.history)-historySize:])
	}
}

// sameAssignment tells a long poll that nothing new happened for the agent.
func sameAssignment(jobs []Job, active []string) bool {
	if len(jobs) != len(active) {
		return false
	}
	for _, j := range jobs {
		if !slices.Contains(active, j.ID) {
			return false
		}
	}
	return true
}

// nodeTask is one task tree holding resources on a device.
type nodeTask struct {
	ID, Name string
	CPU, MiB int
	Parts    int
	GPU      bool
	GPUMiB   int  `json:",omitempty"`
	Service  bool `json:",omitempty"`
}
type nodeStatus struct {
	MeshHost                     bool   `json:",omitempty"`
	Peer                         bool   `json:",omitempty"`
	PeerRelay                    bool   `json:",omitempty"`
	PeerReceived                 uint64 `json:",omitempty"`
	RelayReceived                uint64 `json:",omitempty"`
	PeerForwarded                uint64 `json:",omitempty"`
	PeerPort                     int    `json:",omitempty"`
	Tasks                        []nodeTask
	Name, OS, GPU, Version       string
	Level                        int
	Build, NoUpdate              string
	Profiles                     []string
	Total, Free                  Resources
	UsedCPU, UsedMiB             float64
	Seen                         int64
	Running                      int
	Paused, GPUFree, InputStream bool
	Code, Hosting                bool
	Replicas                     int
	DiskMiB, FreeDiskMiB         int
	DiskHeld                     int
	Capacity                     Resources
	CapacityDiskMiB, ConfigRev   int
	CanCode, CanHosting          bool
	GPUName                      string
	Builders                     []string
	// Shared devices run tasks and projects of invited users.
	Shared bool `json:",omitempty"`
	// Machine is the physical computer the device belongs to.
	Machine string   `json:",omitempty"`
	Labels  []string `json:",omitempty"`
	// DiskCrypt: whether the operating system encrypts the work disk.
	DiskCrypt string `json:",omitempty"`
	Arch      string `json:",omitempty"`
	// Video memory: of the card, in use now, and reserved by tasks.
	GPUFound                       string `json:",omitempty"`
	GPUMiB, GPUUsedMiB, GPUHeldMiB int
	// Limits set in the panel, 0 without one.
	GPULimitMiB, StorageLimitMiB, MaxTasks int            `json:",omitempty"`
	CanGateway, Container                  bool           `json:",omitempty"`
	Edge                                   *gatewayStatus `json:",omitempty"`
}
type summary struct {
	Progress
	Job
	Started int64
}

func (q *queue) status() any {
	nodes := map[string]*nodeStatus{}
	list := []*nodeStatus{}
	for session, p := range q.nodes {
		n := &nodeStatus{Name: p.Name, OS: p.OS, GPU: p.GPU, Version: p.Version, Level: p.Level, Build: p.Build, NoUpdate: p.NoUpdate, Profiles: p.Profiles, Total: p.Resources, Free: p.Resources,
			UsedCPU: p.UsedCPU, UsedMiB: p.UsedMiB, Seen: p.Seen.Unix(), Paused: q.Paused[p.Name], GPUFree: p.GPU != "", InputStream: p.InputStream, Code: p.Code, Hosting: p.Hosting,
			DiskMiB: p.DiskMiB, FreeDiskMiB: p.FreeDiskMiB, DiskHeld: q.reservedDisk(session),
			Capacity: p.Capacity, CapacityDiskMiB: p.CapacityDiskMiB, ConfigRev: p.ConfigRev, CanCode: p.CanCode, CanHosting: p.CanHosting, GPUName: p.GPUName, Builders: p.Builders, Shared: q.Shared[p.Name], Machine: q.machineOf(p.Name), Labels: q.labelsOf(p.Node), DiskCrypt: p.DiskCrypt,
			Arch: p.Arch, GPUFound: p.GPUFound, GPUMiB: p.GPUMiB, GPUUsedMiB: p.GPUUsedMiB}
		set := q.Agents[p.Name]
		n.CanGateway, n.Container, n.Edge = p.CanGateway, p.Container, p.Edge
		n.GPULimitMiB, n.StorageLimitMiB, n.MaxTasks = set.GPUMiB, set.StorageMiB, set.MaxTasks
		n.Peer = p.Peer && q.peerOn()
		n.PeerPort = p.PeerPort
		n.MeshHost = q.leadsMesh(p) != nil
		n.PeerRelay = n.Peer && p.PeerRelay && len(q.peerAddrs(p)) > 0
		n.PeerReceived, n.RelayReceived, n.PeerForwarded = p.PeerReceived, p.RelayReceived, p.PeerForwarded
		nodes[session] = n
		list = append(list, n)
	}
	for _, r := range q.replicas {
		n, s := nodes[r.Session], q.service(r.Service)
		if n == nil || s == nil {
			continue
		}
		n.Free.CPU -= s.CPU
		n.Free.MiB -= s.MiB
		n.Replicas++
		n.Tasks = append(n.Tasks, nodeTask{ID: s.ID, Name: s.Name, CPU: s.CPU, MiB: s.MiB, Parts: 1, Service: true})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	jobs := []summary{}
	groups := byGroup(q.Jobs)
	for _, j := range q.Jobs {
		j.Input = ""
		j.Output = ""
		j.Avoid = nil
		j.MeshToken = ""
		var start int64
		if l, ok := q.leases[j.ID]; ok {
			if n := nodes[l.Owner]; n != nil {
				start = l.Started.Unix()
				j.State = "running"
				j.Worker = n.Name
				n.Free.CPU -= j.CPU
				n.Free.MiB -= j.MiB
				n.Running++
				if j.GPU {
					if j.GPUMiB == 0 || n.GPUMiB == 0 {
						n.GPUHeldMiB = n.GPUMiB
					} else {
						n.GPUHeldMiB = min(n.GPUMiB, n.GPUHeldMiB+j.GPUMiB)
					}
					n.GPUFree = n.GPUHeldMiB < n.GPUMiB
				}
				k := slices.IndexFunc(n.Tasks, func(t nodeTask) bool { return t.ID == j.root() })
				if k < 0 {
					name := j.Name
					if j.Parent != "" {
						if r, ok := q.find(j.Parent); ok {
							name = r.Name
						}
					}
					n.Tasks = append(n.Tasks, nodeTask{ID: j.root(), Name: name})
					k = len(n.Tasks) - 1
				}
				n.Tasks[k].CPU += j.CPU
				n.Tasks[k].MiB += j.MiB
				n.Tasks[k].Parts++
				n.Tasks[k].GPU = n.Tasks[k].GPU || j.GPU
				n.Tasks[k].GPUMiB += j.GPUMiB
			}
		}
		if j.Parent != "" {
			continue
		}
		var progress Progress
		if j.Plan != nil {
			v := q.groupView(j, groups[j.ID], false)
			j = v.Job
			progress = v.Progress
			start = j.Created
		}
		jobs = append(jobs, summary{progress, j, start})
	}
	keys := []string{}
	for k := range q.Keys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return map[string]any{"Nodes": list, "Jobs": jobs, "Keys": keys, "JoinTokens": q.joinTokens(), "Version": version, "AgentLevel": agentLevel, "AgentBuilds": q.agentBuilds(), "Now": time.Now().UnixMilli(), "Since": q.started.Unix(), "History": q.history, "Hosting": q.hostingView(nil),
		"Agents": q.Agents, "MainDisk": mainDisk(q.file), "InDocker": inDocker, "Storage": q.storageView(nil), "Schedules": q.Schedules, "RequireDiskCrypt": q.RequireDiskCrypt,
		"Settings": q.settingsView(), "Me": q.me(nil), "Roles": q.Roles, "Control": q.controlView(time.Now())}
}

// inDocker tells the panel whether Main itself runs in a container, which
// decides how a local Docker agent reaches it.
var inDocker = fileExists("/.dockerenv")

// mainDisk reports free and total space where Main keeps its queue.
func mainDisk(file string) map[string]int {
	free, total := freeDiskMiB(filepath.Dir(file))
	return map[string]int{"Free": free, "Total": total}
}
