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

const version = "1.14.0"

// agentLevel grows with what agents can do (storage, encryption per chunk,
// disk encryption reports…); the panel asks to update agents below it.
const agentLevel = 17
const leaseTTL = 30 * time.Second

// Main fails a leased task once its own timeout plus this grace has elapsed,
// even when the agent keeps heartbeating.
const deadlineGrace = 30 * time.Second

// maxInline limits a program that comes inside a JSON request, which Main
// holds in memory. Larger ones are sent in parts (code.go).
const maxInline = 32 << 20
const maxOutput = 64 << 10

// Larger outputs live in their own files so that jobs.json stays small.
const inlineOutput = 1 << 10
const maxPriority = 10

// maxCount is not a limit of the cluster: counts people type (copies, retries)
// stay below it, so that sums and products of them fit into an int.
const maxCount = 1_000_000

var safeName = regexp.MustCompile("^[\\p{L}0-9._-]{1,64}$")

type Resources struct{ CPU, MiB int }

func (r Resources) valid() bool           { return r.CPU >= 1 && r.CPU <= 4096 && r.MiB >= 128 && r.MiB <= 1<<30 }
func (r Resources) fits(c Resources) bool { return r.CPU <= c.CPU && r.MiB <= c.MiB }

type Task struct {
	Stream *source `json:",omitempty"`
	TaskExtra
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
	// Editor is the language of code written in the panel: py, js, sh or
	// ps1.
	Editor string `json:",omitempty"`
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
	// Slice is the range a part reads of a file that is not cut into chunks.
	Slice *FileSlice `json:",omitempty"`
	// Caps are limits of sizes the agent applies, set when a run is given out.
	Caps *taskCaps `json:",omitempty"`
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
	if !t.Resources.valid() || len(t.Name) > 160 || t.Timeout < 0 || t.Timeout > maxTimeout || !validPackages(t.Packages, t.Editor) || t.Target != "" && !safeName.MatchString(t.Target) {
		return false
	}
	if t.Retries < 0 || t.Retries > maxCount || t.Priority < -maxPriority || t.Priority > maxPriority || t.DiskMiB < 0 || t.DiskMiB > 1<<30 || t.GPUMiB < 0 || t.GPUMiB > 1<<21 || t.GPUMiB > 0 && !t.GPU {
		return false
	}
	switch t.Kind {
	case "", "pi":
		return t.Steps >= int64(t.CPU) && t.Steps <= 10_000_000_000 && !t.GPU && t.Module == ""
	case "wasm":
		return len(t.Module) == 64 && safeName.MatchString(t.Module) && !t.GPU && t.CPU == 1
	case "local":
		return safeName.MatchString(t.Profile) && (t.Module == "" || len(t.Variants) > 0 && len(t.Module) == 64)
	case "program":
		if len(t.Variants) > maxVariants {
			return false
		}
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
		return size <= 1<<20 && (t.Module == "" || (t.Plugin != nil || len(t.Variants) > 0) && len(t.Module) == 64)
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
	// Fail sorts the error: failureKinds. Use is what the run took, Place
	// where it ran, Metrics what the program reported last.
	Fail    string             `json:",omitempty"`
	Use     *runUse            `json:",omitempty"`
	Place   map[string]string  `json:",omitempty"`
	Metrics map[string]float64 `json:",omitempty"`
	// Redo are parts a reducer found unusable (parts.go).
	Redo []string `json:",omitempty"`
	// Step is what the program was doing last, by its own words.
	Step string `json:",omitempty"`
	// Cut: Output is only the beginning; Full is the file with the whole.
	// OutBytes is the length of an output Main keeps outside the task.
	Cut      bool   `json:",omitempty"`
	Full     string `json:",omitempty"`
	FullSize int64  `json:",omitempty"`
	OutBytes int64  `json:",omitempty"`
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
	// MovedMiB went over the network for all attempts at the task and its
	// parts, also those that were repeated since.
	MovedMiB float64 `json:",omitempty"`
	// Spec is the part this job copies to outrun a slow device.
	Spec string `json:",omitempty"`
	// Series joins tasks submitted together and kept separate; Variant is
	// the place in it, from 1.
	Series  string `json:",omitempty"`
	Variant int    `json:",omitempty"`
	// SeriesMax tasks of the series run at once, 0: no limit.
	SeriesMax int `json:",omitempty"`
	// Doc is the description the task was made from, Origin the schedule or
	// rule that started it, Lineage all rules that led to it.
	Doc     string   `json:",omitempty"`
	Origin  string   `json:",omitempty"`
	Lineage []string `json:",omitempty"`
	// Held: no new parts are given out; running ones go on.
	Held bool `json:",omitempty"`
	// Tries are the attempts so far, NotBefore delays the next one.
	Tries      []attempt   `json:",omitempty"`
	NotBefore  int64       `json:",omitempty"`
	Checkpoint *checkpoint `json:",omitempty"`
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
	// NoPeer says why the exchange or its port is off, empty when in order.
	NoPeer      string `json:",omitempty"`
	InputStream bool
	// Engines run scripts in WebAssembly (wasmrun.go).
	Engines []string `json:",omitempty"`
	// Storage: the agent keeps chunks of files; ReadsBlobs: its tasks can
	// read chunks as input.
	Storage bool `json:",omitempty"`
	// StoreID is the number of the folder with chunks (storeid.go).
	StoreID string `json:",omitempty"`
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
	// Isolation of programs without a container: "on", "off", "failed", or ""
	// where there is none.
	Isolation string `json:",omitempty"`
	// Code is set when the device owner allows uploaded programs.
	Code bool `json:",omitempty"`
	// Hosting is set when the device accepts long-running services.
	Hosting bool `json:",omitempty"`
	// DiskMiB is the disk space offered for work, FreeDiskMiB what is free now.
	DiskMiB     int `json:",omitempty"`
	FreeDiskMiB int `json:",omitempty"`
	// KeptFiles are attached files already on the device, when TellsFiles.
	KeptFiles  []string `json:",omitempty"`
	TellsFiles bool     `json:",omitempty"`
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
	// GPUs are the offered cards, since 1.9.
	GPUs []gpuCard `json:",omitempty"`
	// SyncDirs are the names of folders the owner opened for sync.
	SyncDirs []string `json:",omitempty"`
	// Tools are programs found on the device with their versions, nil until
	// the first look; ToolsAt is when it was.
	Tools   map[string][]string `json:",omitempty"`
	ToolsAt int64               `json:",omitempty"`
	// ToolNotes tell how the preparation of a plugin's program goes.
	ToolNotes map[string]string `json:",omitempty"`
	// Managers are the package managers the agent may use (packages.go).
	Managers []string `json:",omitempty"`
	// Senses is what the device knows about its owner's use of it.
	Senses *senses `json:",omitempty"`
	// Bench is the last speed test.
	Bench *benchResult `json:",omitempty"`
	// CanMount: folders of the storage can be opened inside a run.
	CanMount bool   `json:",omitempty"`
	NoMount  string `json:",omitempty"` // why not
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
	// Cards of running tasks, for a Main that has restarted.
	Cards map[string][]int `json:",omitempty"`
	// WaitMS lets Main hold the request until the assignment changes.
	WaitMS int `json:",omitempty"`
}
type lease struct {
	Owner          string
	Until, Started time.Time
	Cards          []int  // video cards of the run
	Why            string // the reason this device was chosen
	From           string // the checkpoint it goes on from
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
	// Requests remember recent submissions, so a repeated one after a broken
	// connection returns the first answer.
	Requests []requestMark `json:",omitempty"`
	// Templates, runs of chains, rules, secrets and uploaded programs that
	// nothing uses yet.
	Templates       []Template                 `json:",omitempty"`
	BuiltinApproved map[string]TemplateVersion `json:",omitempty"`
	Chains          []ChainRun                 `json:",omitempty"`
	Rules           []Rule                     `json:",omitempty"`
	Secrets         []Secret                   `json:",omitempty"`
	Held            []heldModule               `json:",omitempty"`
	// Plugins with their versions, the programs prepared for them on devices,
	// and accounts of GitHub their packages come from.
	Plugins    []Plugin    `json:",omitempty"`
	ToolOrders []ToolOrder `json:",omitempty"`
	// PluginNumbers are the last versions of plugins whose records are gone.
	PluginNumbers map[string]int  `json:",omitempty"`
	GitHubs       []GitConnection `json:",omitempty"`
	GitUsers      []GitUser       `json:",omitempty"`
	// LifeRules move, archive or delete old files.
	LifeRules []LifeRule `json:",omitempty"`
	// SyncRules pair folders of devices with folders of the storage.
	SyncRules []SyncRule `json:",omitempty"`
	// Disks and databases of projects.
	Disks []Disk      `json:",omitempty"`
	DBs   []ManagedDB `json:",omitempty"`
	// Benches are speed tests by device.
	Benches map[string]benchResult `json:",omitempty"`
	// Storage: chunks by digest and the files made of them, folders,
	// resumable uploads, shared folders, public links and the key that
	// encrypts chunks on devices.
	Folders []Folder        `json:",omitempty"`
	Uploads []UploadSession `json:",omitempty"`
	// TrialFiles are results of trial runs: rules do not start for them.
	TrialFiles []string `json:",omitempty"`
	// StoreIDs are the numbers of folders with chunks by device name.
	StoreIDs   map[string]string `json:",omitempty"`
	Grants     []Grant           `json:",omitempty"`
	Shares     []Share           `json:",omitempty"`
	StorageKey string            `json:",omitempty"`
	// DataKey seals secrets; it is sealed itself (sealkeys.go).
	DataKey string `json:",omitempty"`
	// S3 API: access keys and multipart uploads in progress.
	S3Keys    []S3Key    `json:",omitempty"`
	S3Uploads []S3Upload `json:",omitempty"`
	// Sealed maps code, archives and build results (by the SHA-256 of
	// their plain bytes) to the encrypted chunk that keeps them.
	Sealed map[string]string `json:",omitempty"`
	// S3Targets are external buckets that keep copies of chunks.
	S3Targets []S3Target `json:",omitempty"`
	// S3Ops are copies into buckets and deletions there still to be done.
	S3Ops []s3Op `json:",omitempty"`
	// Security: the administrator's second factor and access tokens.
	Security AdminSecurity   `json:",omitzero"`
	Blobs    map[string]Blob `json:",omitempty"`
	Files    []StoredFile    `json:",omitempty"`
	// Pending writes are published only after the transaction succeeds.
	blobWrites map[string]*Blob
	newFile    *StoredFile
	edit       *jobEdit // tasks change in place
	listing    bool     // files change because the list of a bucket did
}
type counters struct {
	DirectBytes, RelayBytes                                                         uint64
	Polls, Results, Failed, Retried, Timeouts, Submitted, Saves, Speculated, Direct uint64
	SaveMax, LockWait                                                               float64 // the longest write and wait for the queue, seconds
	SaveSeconds                                                                     float64
	SavedBytes                                                                      int
	Chains                                                                          uint64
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
	chainWake   chan struct{}
	stageWork   map[string]bool          // stages being started
	firing      map[string]bool          // events being handled
	live        map[string]liveRun       // reports of running programs
	listingNow  map[string]bool          // buckets being listed
	s3Working   map[string]bool          // changes of buckets being made
	directs     map[string]*directUpload // objects devices are sending
	s3AddOnly   map[string]bool          // connections proved to replace nothing
	s3Claims    map[string]bool          // names of objects on their way
	s3Taken     map[string]time.Time     // names services have refused
	merging     map[string]*mergeState   // long results being merged
	storeStat   *storeStats              // totals of files (storelist.go)
	folderMu    sync.Mutex
	folderLists map[string]*folderList // lists devices read page by page
	placed      map[string]placedName  // names results are on their way to
	lifeMu      sync.Mutex
	spread      *spreadReport
	syncStates  map[string]syncReport
	keepStates  map[string]keepState
	versions    map[string]*versionWindow // statistics of deployments
	lastNames   map[string]string         // devices by session, also gone ones
	restUntil   map[string]restNote
	pace        map[paceKey]paceNote
	pacedAt     time.Time
	benchMean   float64
	logLimit    atomic.Int64 // bytes of one log, 0: usual
	lastLogs    time.Time
	firstSeen   map[string]time.Time // events, by rule
	eagerRules  bool                 // tests do not wait
	gitCache    map[string]string    // repository@commit to its program
	// Packages of plugins shown but not installed yet, open pages, and
	// sign-ins at GitHub under way.
	staged          sync.Map // token -> *stagedPlugin
	checkingPlugins atomic.Bool
	pages           uiSessions
	toolsLive       liveTools
	chainStages     map[string][]Stage // chainprogress.go
	gitTokens       sync.Map           // connection and installation -> gitToken
	gitFlows        sync.Map           // state -> gitFlow
	edgeOnly        bool
	hits            []siteHit // with edgeOnly: requests to report to Main
	gatewayKey      string
	gateways        map[string]*gatewayInfo
	edgeChecks      map[string]gatewayCheck
	certLeases      map[string]certificateLease
	gateSecret      []byte // with edgeOnly: signs the password cookies of projects
	peerLinks       map[string]peerLink
	storeClash      map[string]time.Time // devices with a folder number in use, since
	netWatch        netWatch
	flow            []flowHour
	mainBytes       atomic.Uint64
	members         []member // controllers, with -ha
	tookFrom        string   // the controller this one replaced
	meshPeers       map[string]string
	meshLost        map[string]time.Time // running groups without their coordinator, since
	claims          map[string]claim
	unconfirmed     map[string]bool // claims of the previous controller, until their agents report
	recoverUntil    time.Time
	peers           map[string]string // administrator-defined listener addresses, immutable
	jobs            jobIndex
	history         []loadPoint
	sync.Mutex
	file string
	database
	pg      *postgresStore
	catalog *storageCatalog
	// savedCore is the state PostgreSQL has, without its tables.
	savedCore    []byte
	backups      backupState
	mirroring    bool // standbys copy the files of this controller
	mirrorBehind time.Duration
	waves        map[string]*updateWave // agent updates by platform
	telling      map[string]bool        // tasks whose notification is on its way
	repair       repairState
	storageWake  chan struct{}
	bufferDirty  atomic.Bool
	// pendingSeal holds code sealed into Main's buffer but not yet registered
	// by the repair pass: plain digest -> sealMeta with the chunk name in Of.
	pendingSeal sync.Map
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
	q := &queue{file: file, storageWake: make(chan struct{}, 1), chainWake: make(chan struct{}, 1), database: database{Jobs: []Job{}, Keys: map[string]string{}, Paused: map[string]bool{}, Shared: map[string]bool{}},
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
	if q.pg != nil && startBehind {
		q.pg.writeBehind()
	}
	if q.Shared == nil {
		q.Shared = map[string]bool{}
	}
	migrateQuotas(&q.database)
	if slices.ContainsFunc(q.Jobs, func(j Job) bool { return j.State == "done" }) || len(q.Projects) > 0 {
		q.Settings.Onboarded = true // clusters of earlier versions
	}
	q.storageKey()
	for i := range q.Schedules { // no start outlives Main
		q.Schedules[i].Live = slices.DeleteFunc(q.Schedules[i].Live, func(id string) bool { return strings.HasPrefix(id, "firing:") })
	}
	for i := range q.Rules {
		q.Rules[i].Live = slices.DeleteFunc(q.Rules[i].Live, func(id string) bool { return strings.HasPrefix(id, "firing:") })
	}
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
	j.OutBytes = int64(len(j.Output))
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
	var lost []string
	for id, l := range q.leases {
		if !l.Until.After(now) {
			lost = append(lost, id)
		}
	}
	if len(lost) > 0 {
		slices.Sort(lost)
		q.loseLeases(lost, now)
		for _, id := range lost {
			delete(q.leases, id)
			delete(q.live, id)
		}
		changed = true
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

// seriesBusy counts running tasks of limited series on all devices. After a
// restart of Main a task may run though its device has not said so yet.
// Called with q locked.
func (q *queue) seriesBusy() map[string]int {
	out := map[string]int{}
	count := func(id string) {
		if i := q.position(id); i >= 0 {
			if j := &q.Jobs[i]; j.SeriesMax > 0 && j.State == "pending" {
				out[j.Series]++
			}
		}
	}
	for id, l := range q.leases {
		if l.Owner != "" {
			count(id)
		}
	}
	for id := range q.unconfirmed {
		if q.unconfirmed[id] && q.leases[id].Owner == "" {
			count(id)
		}
	}
	return out
}

// deadlines fails or retries leased tasks that outlived their timeout.
func (q *queue) deadlines(now time.Time) {
	if len(q.leases) == 0 {
		return
	}
	db := q.edit()
	changed := false
	for _, i := range q.leased("") {
		j := q.Jobs[i]
		l := q.leases[j.ID]
		if now.Before(l.Started.Add(j.timeout() + deadlineGrace)) {
			continue
		}
		changed = true
		q.stats.Timeouts++
		q.settle(&db, i, Result{Error: "Main: превышен тайм-аут выполнения", DurationMS: now.Sub(l.Started).Milliseconds()}, q.nodes[l.Owner].Name, now)
		delete(q.leases, j.ID)
	}
	if changed {
		q.finishGroups(&db, now)
		if err := q.save(db); err != nil {
			log.Print(err)
		}
	}
}

// settle records a result in db.Jobs[i]. Failed tasks with retries left go
// back to the queue and prefer another device next time.
func (q *queue) settleOne(db *database, i int, r Result, worker string, now time.Time) {
	j := *db.touch(i)
	if j.Kind == "pi" && r.Error == "" && (r.Pi < 3 || r.Pi > 4) {
		r.Error = "invalid pi"
	}
	if r.Error != "" {
		r.Fail = guessKind(r)
	}
	if x, ok := q.live[j.ID]; ok {
		if r.Metrics == nil {
			r.Metrics = x.Metrics
		}
		if r.Use == nil && x.Use != (runUse{}) {
			u := x.Use
			r.Use = &u
		}
		if r.Step == "" {
			r.Step = x.Step
		}
		delete(q.live, j.ID)
	}
	r.Step = clipName(r.Step, 200)
	if r.Use != nil {
		q.addMoved(db, &j, *r.Use)
	}
	if l, ok := q.leases[j.ID]; ok || worker != "" {
		try := attempt{Worker: worker, Started: l.Started.Unix(), Finished: now.Unix(), MS: r.DurationMS, Kind: r.Fail, Error: clipName(r.Error, 1000), Why: l.Why, Use: r.Use}
		if !ok {
			try.Started = now.Unix() - r.DurationMS/1000
		}
		try.From = l.From
		j.Tries = append(slices.Clone(j.Tries), try)
		j.trimTries()
	}
	// A device without room for the files says nothing about the task: another
	// one takes it, and the attempt does not count.
	elsewhere := strings.Contains(r.Error, noRoomText) && worker != "" && j.Target == "" && len(j.Avoid) < 16 && q.fitsElsewhere(j, worker)
	if r.Error != "" && len(r.Redo) == 0 && (elsewhere || j.Attempts < j.Retries && j.retryable(r.Fail)) {
		if !elsewhere {
			j.Attempts++
		}
		j.NotBefore = j.retryAt(j.Attempts, now)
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
	if r.Error != "" && r.Fail != "program" {
		// The last try may have failed for want of memory or of a network. What
		// the program itself said before tells more.
		for _, t := range j.Tries {
			if t.Kind == "program" && t.Error != "" && !strings.Contains(r.Error, t.Error) {
				r.Error = clipName(r.Error, 1000) + "\nПредыдущая попытка: " + t.Error
				break
			}
		}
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

// fitsElsewhere: another device in the network could take the task. Called
// with q locked.
func (q *queue) fitsElsewhere(j Job, worker string) bool {
	for _, n := range q.nodes {
		if n.Name != worker && !slices.Contains(j.Avoid, n.Name) && q.eligible(j, n.Node) {
			return true
		}
	}
	return false
}

// eligible reports whether node n could ever run j, ignoring current load.
func (q *queue) eligible(j Job, n Node) bool { return q.refusal(j, n) == refused{} }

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
	if known && (old.Peer != p.Peer || old.PeerPin != p.PeerPin) {
		delete(q.peerLinks, p.Name) // found out about a listener that is gone
	}
	if known && p.PeerReceived >= old.PeerReceived && p.RelayReceived >= old.RelayReceived && p.MeshBytes >= old.MeshBytes {
		q.addFlow(now, flowHour{Direct: p.PeerReceived - old.PeerReceived, Relay: p.RelayReceived - old.RelayReceived, Mesh: p.MeshBytes - old.MeshBytes})
	}
	if !known || old.Storage != p.Storage || !slices.Equal(old.HWIDs, p.HWIDs) {
		if old.Storage && !p.Storage {
			q.dropStoreLocked(p.Session)
		}
		q.syncTopologyLocked(now)
	}
	q.adoptStore(p.Session, now)
	q.stats.Polls++
	if q.lastNames == nil || len(q.lastNames) > 10000 {
		q.lastNames = map[string]string{}
	}
	q.lastNames[p.Session] = p.Name
	if p.Bench != nil && p.Bench.At > q.Benches[p.Name].At {
		db := q.database
		db.Benches = map[string]benchResult{}
		for k, v := range q.Benches {
			db.Benches[k] = v
		}
		db.Benches[p.Name] = *p.Bench
		q.logErr(q.save(db))
	}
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
			q.leases[id] = lease{Owner: p.Session, Until: now.Add(leaseTTL), Started: start, Cards: p.Cards[id]}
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
			if len(r.Output) > maxOutput*2 || len(r.Error) > 8192 || r.DurationMS < 0 || !validRedo(r.Redo) {
				return nil, bad("некорректный результат")
			}
		}
		db := q.edit()
		changed := false
		for id, r := range p.Results {
			i := q.position(id)
			if i < 0 || q.leases[id].Owner != p.Session || q.Jobs[i].State != "pending" {
				continue
			}
			changed = true
			q.stats.Results++
			q.checkFull(&r, q.Jobs[i])
			r.Cut = isCut(r.Output)
			q.settle(&db, i, r, p.Name, now)
			if db.Jobs[i].Chain != "" {
				q.kickChains() // the next stage need not wait for the clock
			}
			delete(q.leases, id)
		}
		if changed {
			q.finishGroups(&db, now)
			if err := q.save(db); err != nil {
				return nil, err
			}
			q.reconcileBuilds()
		}
	}
	rest := q.taskRest(p.Node, now)
	if rest.Code != "" && q.Agents[p.Name].Rules.Stop {
		q.interrupt(p.Session, rest, now)
	}
	q.learnPace(now)
	// Group budgets span all machines. Outstanding leases survive heartbeats.
	type limit struct {
		left    int
		started bool
		busy    map[string]bool
	}
	sizes := limits()
	leased := q.leased("")
	free := p.Resources
	if held := q.reserved(p.Session); held != (Resources{}) {
		free.CPU -= held.CPU
		free.MiB -= held.MiB
	}
	// Disk: the offered budget minus what runs here, never more than is free now.
	disk := p.DiskMiB - q.reservedDisk(p.Session)
	measured := p.FreeDiskMiB
	gpu := newGPURoom(p.Node, q.Agents[p.Name].GPUMiB)
	assigned := []Job{}
	take := func(j Job) {
		l := q.leases[j.ID]
		if l.Owner == "" {
			l.Started, l.Why = now, q.whyHere(j, p.Node)
			if c := j.Checkpoint; c != nil && c.Key == q.checkpointKey(j) {
				l.From = c.Name
			}
		}
		l.Owner = p.Session
		l.Until = now.Add(leaseTTL)
		free.CPU -= j.CPU
		free.MiB -= j.MiB
		disk -= j.DiskMiB
		if l.Started.Equal(now) {
			measured -= j.DiskMiB // new work will fill the volume
		}
		if j.GPU {
			j.GPUCards = l.Cards
			l.Cards = gpu.take(j, l.Started.Equal(now))
			j.GPUCards = l.Cards
		}
		q.leases[j.ID] = l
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
	idx, slots := q.index(), q.taskSlots(p.Name)
	// Most polls come from devices at work: those without room for one more
	// task need no choice. Every task takes a CPU and 128 MiB at least.
	room := len(assigned) < slots && (free.CPU > 0 && free.MiB >= 128 || idx.specs > 0)
	if room && !q.Paused[p.Name] && rest.Code == "" {
		limits := make(map[string]*limit, len(idx.groups))
		for _, i := range idx.groups {
			j := &q.Jobs[i]
			limits[j.ID] = &limit{left: min(j.CPU/max(1, j.Plan.PartCPU), j.MiB/j.Plan.PartMiB), started: idx.begun(j.ID), busy: map[string]bool{}}
		}
		for _, i := range leased {
			part := &q.Jobs[i]
			if g := limits[part.Parent]; g != nil {
				g.left--
				g.busy[q.leases[part.ID].Owner] = true
			}
		}
		gang := map[string]bool{}
		series := q.seriesBusy()
		allowed := func(j Job) bool {
			if j.SeriesMax > 0 && series[j.Series] >= j.SeriesMax {
				return false
			}
			if j.Parent != "" {
				g := limits[j.Parent]
				if g == nil || g.left <= 0 {
					return false
				}
				if j.MeshToken != "" {
					ok, seen := gang[j.Parent]
					if !seen {
						root, _ := q.find(j.Parent)
						waiting, started := 0, idx.begun(j.Parent)
						for _, i := range idx.parts[j.Parent].at {
							if x := &q.Jobs[i]; x.State == "pending" {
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
			if j.Target == "" && j.MeshToken == "" && q.fasterIdle(j, p.Session, now) != "" {
				return false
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
		var candidates []int
		// Parts of a group are alike: of those that wait, a few more than the
		// device may take are enough to choose from.
		type need struct {
			class int32
			files int
		}
		needs := map[need]*int{}
		seen, enough := make([]int, len(idx.classes)), 2*min(p.CPU, slots)+16
		for _, i := range idx.pending {
			class := idx.class[i]
			if class > 0 && seen[class] >= enough {
				continue
			}
			j := &q.Jobs[i]
			count := &seen[class]
			if class > 0 && p.TellsFiles && idx.classes[class].needs.attached {
				// The device may keep the files of some parts and not of others.
				k := need{class, q.filesNeed(*j, p.Node)}
				if count = needs[k]; count == nil {
					count = new(int)
					needs[k] = count
				}
				if *count >= enough {
					continue
				}
			}
			if j.Plan != nil || j.NotBefore > now.Unix() || q.leases[j.ID].Owner != "" || q.heldForRecovery(j.ID, now) {
				continue
			}
			ok := !q.isHeld(*j) && q.eligible(*j, p.Node) && q.depsState(*j) == "done"
			if ok {
				candidates = append(candidates, i)
			}
			if class > 0 {
				if *count++; !ok {
					*count = enough // nor are the others
				}
			}
		}
		picked := map[int]bool{}
		// What one answer carries is bounded by its size: the agent reads
		// 32 MiB. The rest goes with the next poll, a second later.
		carried, full := 0, false
		// Highest priority first, then the task tree with the fewest running
		// parts (fair share between groups), then submission order.
		// Data locality: a part whose chunk lies here comes first; a part
		// whose chunk lies on another device that is online waits a little
		// for that device before it is read over the network.
		local := func(j *Job) bool {
			return j.Blob != "" && slices.Contains(q.Blobs[j.Blob].Holders, p.Name) ||
				slices.ContainsFunc(j.Near, func(d string) bool { return slices.Contains(q.Blobs[d].Holders, p.Name) })
		}
		better := func(a, b *Job) bool {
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
		remote := func(j *Job) bool {
			if j.Blob == "" || local(j) || now.Unix()-j.Created > 20 {
				return false
			}
			return slices.ContainsFunc(q.Blobs[j.Blob].Holders, func(h string) bool { return holderOnline[h] })
		}
		// Tasks of users stay within their pool and CPU-hours.
		var budgets map[string]*budget
		fitsBudget := func(j *Job) bool {
			if j.Owner == "" {
				return true
			}
			if budgets == nil {
				budgets = q.taskBudgets(now)
			}
			b := budgets[j.Owner]
			return b != nil && j.CPU <= b.cpu && j.MiB <= b.mib && j.DiskMiB <= b.disk && b.hours > 0
		}
		for len(assigned) < slots {
			best := -1
			for _, i := range candidates {
				j := &q.Jobs[i]
				if picked[i] || full || !j.Resources.fits(free) {
					continue
				}
				// Among plain parts of one group the first is as good as any.
				if best >= 0 && j.Parent != "" && j.Parent == q.Jobs[best].Parent && j.Priority == q.Jobs[best].Priority && j.Blob == "" && len(j.Near) == 0 {
					continue
				}
				if !gpu.fits(*j) || j.DiskMiB > 0 && (j.DiskMiB > disk || j.DiskMiB > measured) || !fitsBudget(j) || remote(j) {
					continue
				}
				if best >= 0 && !better(j, &q.Jobs[best]) {
					continue
				}
				if allowed(*j) {
					best = i
				}
			}
			if best < 0 {
				break
			}
			picked[best] = true
			j := q.Jobs[best]
			carried += q.weightOf(j)
			full = carried > 8<<20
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
			if j.SeriesMax > 0 {
				series[j.Series]++
			}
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
		assigned[i].Doc, assigned[i].Params, assigned[i].Tries, assigned[i].Lineage = "", nil, nil, nil
		if c := assigned[i].Checkpoint; c != nil && c.Key != q.checkpointKey(assigned[i]) {
			assigned[i].Checkpoint = nil // another program, parameters or data
		}
		if !slices.Contains(p.Active, assigned[i].ID) {
			assigned[i].Attach = q.allAttached(assigned[i])
			l := sizes
			assigned[i].Caps = &taskCaps{l.UnpackMiB, l.CheckpointMiB, l.BuildMiB, l.RepoMiB, q.outputsDirect(assigned[i]), slices.Contains([]string{"program", "image", "local", "wasm"}, assigned[i].Kind)}
			q.deliverSecrets(&assigned[i])
		}
		if len(assigned[i].Variants) > 0 {
			assigned[i], _ = q.fit(assigned[i], p.Node)
		}
	}
	// The agent already has the input of tasks it is running.
	if len(p.Active) > 0 {
		for i := range assigned {
			if slices.Contains(p.Active, assigned[i].ID) {
				assigned[i].Input = ""
				assigned[i].Attach = nil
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

// weightOf is about how many bytes a task takes in an answer to an agent.
// Called with q locked.
func (q *queue) weightOf(j Job) int {
	n := 2048 + len(j.Input) + len(j.Command) + len(j.Doc)
	for _, f := range j.Files {
		n += len(f.Content)
	}
	for k, v := range j.Env {
		n += len(k) + len(v)
	}
	files := j.Attach
	if j.Parent != "" {
		if root, ok := q.find(j.Parent); ok {
			for _, a := range root.Attach {
				n += len(a.Name) + 80
			}
		}
	}
	for _, a := range files {
		n += len(a.Name) + 80
	}
	return n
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
	NoPeer                       string `json:",omitempty"`
	Tasks                        []nodeTask
	Name, OS, GPU, Version       string
	Level                        int
	Build, NoUpdate              string
	Isolation                    string `json:",omitempty"`
	Profiles                     []string
	Total, Free                  Resources
	UsedCPU, UsedMiB             float64
	Seen                         int64
	Running                      int
	Paused, GPUFree, InputStream bool
	Scripts                      []string `json:",omitempty"` // languages it runs in WebAssembly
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
	GPULimitMiB, StorageLimitMiB, MaxTasks int                 `json:",omitempty"`
	CanGateway, Container                  bool                `json:",omitempty"`
	Edge                                   *gatewayStatus      `json:",omitempty"`
	Cards                                  []cardView          `json:",omitempty"`
	Tools                                  map[string][]string `json:",omitempty"`
	ToolsAt                                int64               `json:",omitempty"`
	Senses                                 *senses             `json:",omitempty"`
	Bench                                  *benchResult        `json:",omitempty"`
	CanMount                               bool                `json:",omitempty"`
	NoMount                                string              `json:",omitempty"`
	Trusted                                bool                `json:",omitempty"`
	SyncDirs                               []string            `json:",omitempty"`
	Site                                   string              `json:",omitempty"`
	// Rest is why the device takes no new tasks now by its owner's rules.
	Rest string `json:",omitempty"`
}
type summary struct {
	Progress
	Job
	Started int64
	Live    *liveView `json:",omitempty"`
}

// runningJob is a task in detail with what is known while it runs.
type runningJob struct {
	Job
	Started int64     `json:",omitempty"`
	Running int       `json:",omitempty"`
	Live    *liveView `json:",omitempty"`
}

// liveView is what a running task says about itself.
type liveView struct {
	Progress *float64           `json:",omitempty"`
	Step     string             `json:",omitempty"`
	Message  string             `json:",omitempty"`
	Metrics  map[string]float64 `json:",omitempty"`
}

// groupLive is the share of work done by running parts, on top of finished
// ones.
func (q *queue) groupLive(parts []*Job) *liveView {
	sum, n := 0.0, 0
	for _, p := range parts {
		if p.State != "pending" {
			continue
		}
		if x, ok := q.live[p.ID]; ok && x.Progress != nil {
			sum += *x.Progress
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return &liveView{Progress: &sum}
}

// statusNeed tells which costly parts of the state somebody will see.
type statusNeed struct {
	owner                    *string // only tasks of this user
	hosting, storage, chains bool
}

func (q *queue) status() any {
	return q.statusFor(statusNeed{hosting: true, storage: true, chains: true})
}

// statusFor leaves the parts nobody needs empty. Called with q locked.
func (q *queue) statusFor(need statusNeed) map[string]any {
	nodes := map[string]*nodeStatus{}
	list := []*nodeStatus{}
	for session, p := range q.nodes {
		n := &nodeStatus{Name: p.Name, OS: p.OS, GPU: p.GPU, Version: p.Version, Level: p.Level, Build: p.Build, NoUpdate: p.NoUpdate, Isolation: p.Isolation, Profiles: p.Profiles, Total: p.Resources, Free: p.Resources,
			UsedCPU: p.UsedCPU, UsedMiB: p.UsedMiB, Seen: p.Seen.Unix(), Paused: q.Paused[p.Name], GPUFree: p.GPU != "", InputStream: p.InputStream, Code: p.Code, Hosting: p.Hosting,
			DiskMiB: p.DiskMiB, FreeDiskMiB: p.FreeDiskMiB, DiskHeld: q.reservedDisk(session),
			Capacity: p.Capacity, CapacityDiskMiB: p.CapacityDiskMiB, ConfigRev: p.ConfigRev, CanCode: p.CanCode, CanHosting: p.CanHosting, GPUName: p.GPUName, Builders: p.Builders, Shared: q.Shared[p.Name], Machine: q.machineOf(p.Name), Labels: q.labelsOf(p.Node), DiskCrypt: p.DiskCrypt,
			Arch: p.Arch, GPUFound: p.GPUFound, GPUMiB: p.GPUMiB, GPUUsedMiB: p.GPUUsedMiB}
		set := q.Agents[p.Name]
		n.CanGateway, n.Container, n.Edge = p.CanGateway, p.Container, p.Edge
		n.GPULimitMiB, n.StorageLimitMiB, n.MaxTasks = set.GPUMiB, set.StorageMiB, set.MaxTasks
		n.Peer = p.Peer && q.peerOn()
		n.PeerPort = p.PeerPort
		n.NoPeer = q.peerOff(p.Node)
		n.MeshHost = q.leadsMesh(p) != nil
		n.PeerRelay = n.Peer && p.PeerRelay && len(q.peerAddrs(p)) > 0
		n.PeerReceived, n.RelayReceived, n.PeerForwarded = p.PeerReceived, p.RelayReceived, p.PeerForwarded
		nodes[session] = n
		list = append(list, n)
	}
	for session, n := range nodes {
		p := q.nodes[session].Node
		room := q.roomOf(session)
		n.Cards = room.gpu.views()
		n.GPUFree = false
		for _, c := range n.Cards {
			n.GPUHeldMiB += c.Held
			n.GPUFree = n.GPUFree || !c.Whole && (c.Offered == 0 || c.Held < c.Offered)
		}
		n.Tools, n.ToolsAt, n.Senses, n.Bench = p.Tools, p.ToolsAt, p.Senses, p.Bench
		n.Scripts = scriptsIn(p.Engines)
		if n.Bench == nil {
			if b, ok := q.Benches[n.Name]; ok {
				n.Bench = &b
			}
		}
		n.CanMount, n.NoMount, n.Trusted = p.CanMount, p.NoMount, q.Agents[n.Name].Trusted
		n.Site, n.SyncDirs = q.Agents[n.Name].Site, p.SyncDirs
		if r := q.taskRest(p, time.Now()); r.Code != "" {
			n.Rest = r.Text
		}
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
	// Of parts only those at work are looked at.
	idx := q.index()
	jobs, shown := make([]summary, 0, len(idx.tops)), slices.Clone(idx.tops)
	for _, i := range q.leased("") {
		if q.Jobs[i].Parent != "" {
			shown = append(shown, i)
		}
	}
	slices.Sort(shown)
	busy := q.busyParts()
	for _, i := range shown {
		if x := &q.Jobs[i]; x.State == stateTemplate || x.Parent != "" && q.leases[x.ID].Owner == "" {
			continue
		}
		j := q.Jobs[i]
		j.Input = ""
		j.Output = ""
		j.Avoid = nil
		j.Doc = ""
		j.MeshToken = ""
		var start int64
		var liveNow *liveView
		j.Tries = nil
		if l, ok := q.leases[j.ID]; ok {
			if n := nodes[l.Owner]; n != nil {
				start = l.Started.Unix()
				if x, ok := q.live[j.ID]; ok {
					liveNow = &liveView{x.Progress, x.Step, x.Message, x.Metrics}
				}
				j.State = "running"
				j.Worker = n.Name
				n.Free.CPU -= j.CPU
				n.Free.MiB -= j.MiB
				n.Running++
				if j.GPU {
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
		if j.Parent != "" || need.owner != nil && j.Owner != *need.owner {
			continue
		}
		var progress Progress
		if j.Plan != nil {
			v := q.groupSummary(j, busy[j.ID])
			j = v.Job
			progress = v.Progress
			start = j.Created
			liveNow = q.groupLive(busy[j.ID])
		}
		jobs = append(jobs, summary{progress, j, start, liveNow})
	}
	keys := []string{}
	for k := range q.Keys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	hosting, storage, chains := hostingView{}, map[string]any{}, []chainView{}
	if need.hosting {
		hosting = q.hostingView(nil)
	}
	if need.storage {
		storage = q.storageView(nil)
	}
	if need.chains {
		chains = q.chainViews(nil)
	}
	return map[string]any{"Nodes": list, "Jobs": jobs, "Keys": keys, "JoinTokens": q.joinTokens(), "Version": version, "AgentLevel": agentLevel, "AgentBuilds": q.agentBuilds(), "Now": time.Now().UnixMilli(), "Since": q.started.Unix(), "History": q.history, "Hosting": hosting,
		"Agents": q.Agents, "MainDisk": mainDisk(q.file), "InDocker": inDocker, "Storage": storage, "Schedules": q.Schedules, "Chains": chains, "RequireDiskCrypt": q.RequireDiskCrypt,
		"Plugins": q.pluginLinks(""), "ProgramMiB": limits().ProgramMiB, "Settings": q.settingsView(), "Me": q.me(nil), "Roles": q.Roles, "Control": q.controlView(time.Now())}
}

// inDocker tells the panel whether Main itself runs in a container, which
// decides how a local Docker agent reaches it.
var inDocker = fileExists("/.dockerenv")

// mainDisk reports free and total space where Main keeps its queue.
func mainDisk(file string) map[string]int {
	free, total := freeDiskMiB(filepath.Dir(file))
	return map[string]int{"Free": free, "Total": total}
}
