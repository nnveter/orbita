package main

// Projects turn hosting into a git-driven workflow similar to Vercel:
// import a GitHub repository (or upload an archive), let Orbita detect the
// framework, build on an agent, and serve the result. Every build is an
// immutable deployment: pushes to the production branch replace production,
// other branches and pull requests get preview URLs, and any earlier
// deployment can be promoted back instantly. Domains map path prefixes to
// projects, so example.com/ and example.com/api may live in different projects.

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	keepDeploys    = 20
	keepPreviews   = 3
	previewMaxAge  = 7 * 24 * time.Hour
	defaultBuildMB = 1536
)

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

type Project struct {
	ID, Name, Owner    string
	Repo, Branch, Root string
	Token              string `json:",omitempty"` // sealed GitHub token
	HookID             int64  `json:",omitempty"`
	HookSecret         string `json:",omitempty"`
	HookError          string `json:",omitempty"`
	LastSHA            string `json:",omitempty"`
	Framework          string
	Install, Build     string
	Output, Start      string
	Kind, Health, OS   string
	SPA, Sleep         bool
	Container
	Env map[string]string `json:",omitempty"`
	Resources
	Replicas, MaxReplicas int
	Scale                 Scale
	BuildMiB              int
	DiskMiB               int    `json:",omitempty"`
	Production            string `json:",omitempty"`
	// PreviewEnv replaces or adds variables in previews.
	PreviewEnv map[string]string `json:",omitempty"`
	Edge       Edge              `json:",omitzero"`
	Crons      []ProjectCron     `json:",omitempty"`
	// NoAutoDeploy and NoPreviews ignore pushes; WatchPaths deploys only
	// pushes that touch these folders or files.
	NoAutoDeploy bool     `json:",omitempty"`
	NoPreviews   bool     `json:",omitempty"`
	WatchPaths   []string `json:",omitempty"`
	// DeployHook is the secret of an address that starts a deployment.
	DeployHook string `json:",omitempty"`
	// Rollout is how new versions are published, Canary the one that gets a
	// share now. Previous and SwitchedAt let a bad version be taken back.
	Rollout    Rollout        `json:",omitzero"`
	Canary     *Canary        `json:",omitempty"`
	RolloutLog []rolloutEvent `json:",omitempty"`
	Previous   string         `json:",omitempty"`
	SwitchedAt int64          `json:",omitempty"`
	// Disks keep data between versions; Secrets are names by variable.
	Disks   []DiskMount       `json:",omitempty"`
	Secrets map[string]string `json:",omitempty"`
	// Stack names the Compose file the project came from.
	Stack string `json:",omitempty"`
	// Notify receives deployments and outages of the project.
	Notify           string `json:",omitempty"`
	Created, Updated int64
}

type Deployment struct {
	ID, Project, Owner, Target string // target: production or preview
	Branch, SHA, Message       string
	Author, Origin             string // origin: github or upload
	PR                         int    `json:",omitempty"`
	Code, Artifact, Dir, OS    string
	State, Job, Error          string // state: queued, building, ready, error, canceled
	Alias                      string
	Created, Ready             int64
}

type Domain struct {
	Name, Owner string
	Verified    bool
	Error       string `json:",omitempty"`
	Checked     int64
	Added       int64 `json:",omitempty"`
	Routes      []Route
	// Redirect sends every request to another domain of the same owner,
	// for example www.example.com to example.com.
	Redirect string `json:",omitempty"`
	// TLS is set once the domain answered over HTTPS through the proxy.
	TLS      bool   `json:",omitempty"`
	TLSError string `json:",omitempty"`
	// Seen is what DNS answered at the last check.
	Seen []string `json:",omitempty"`
}

// keepDomain tells whether a domain still has a purpose.
func keepDomain(d Domain, all []Domain) bool {
	if d.Redirect != "" {
		return slices.ContainsFunc(all, func(o Domain) bool { return o.Name == d.Redirect && len(o.Routes) > 0 })
	}
	return len(d.Routes) > 0
}

// pairDomain returns the www twin of a domain: example.com ↔ www.example.com.
func pairDomain(name string) string {
	if rest, ok := strings.CutPrefix(name, "www."); ok {
		if strings.Contains(rest, ".") {
			return rest
		}
		return ""
	}
	return "www." + name
}

// dnsRecord describes the record that points a domain at Main: an A record
// for an apex domain or a Main given by address, a CNAME for a subdomain.
func dnsRecord(name, mainHost string, mainIPs []string) (kind, host, value string) {
	labels := strings.Split(name, ".")
	if mainHost == "" {
		return "", "", ""
	}
	if net.ParseIP(mainHost) != nil || len(labels) <= 2 {
		host = "@"
		if len(labels) > 2 {
			host = strings.Join(labels[:len(labels)-2], ".")
		}
		value = mainHost
		if net.ParseIP(mainHost) == nil {
			value = strings.Join(mainIPs, ", ")
		}
		if value == "" {
			value = "IP-адрес " + mainHost
		}
		return "A", host, value
	}
	return "CNAME", strings.Join(labels[:len(labels)-2], "."), mainHost
}

type Route struct {
	Prefix, Project string
	Strip           bool
}

// Settings of the cluster made in the panel.
type Settings struct {
	// StaffTwoFactor: roles give rights only to users with two-step login.
	StaffTwoFactor bool   `json:",omitempty"`
	PublicURL      string `json:",omitempty"`
	// Name of the cluster shown in the panel.
	Name string `json:",omitempty"`
	// Copies of stored files unless a folder says otherwise; 0 means 2.
	Copies int `json:",omitempty"`
	// Days deleted files stay in the trash; 0 means 7.
	TrashDays int `json:",omitempty"`
	// SetupDone: the first-run wizard was finished or skipped.
	SetupDone bool `json:",omitempty"`
	// Onboarded: a task has succeeded or the first steps were dismissed.
	Onboarded bool `json:",omitempty"`
	// Domain for project addresses NAME.Domain; empty: ORBITA_HOSTING_DOMAIN.
	Domain string `json:",omitempty"`
	// ChunkMiB: part size of uploads; 0 chooses by file size.
	ChunkMiB int `json:",omitempty"`
	// Versions kept per file: 0 means 10, -1 none.
	Versions int `json:",omitempty"`
	// Integrity checks: every ScrubMinutes (0: 10, -1: off), ScrubCopies at a
	// time (0: 200).
	ScrubMinutes int `json:",omitempty"`
	ScrubCopies  int `json:",omitempty"`
	// SleepMinutes without visitors before a sleeping project stops; 0: 15.
	SleepMinutes int `json:",omitempty"`
	// HistoryDays: finished tasks are deleted after them; 0 keeps them.
	HistoryDays int `json:",omitempty"`
	// LogDays: logs of runs are deleted after them, 0 keeps them with their
	// tasks. LogMiB limits the log of one attempt, 0: 8 MiB.
	LogDays int `json:",omitempty"`
	LogMiB  int `json:",omitempty"`
	// SiteSpread demands that copies lie in so many physical places; 0 only
	// prefers it.
	SiteSpread int `json:",omitempty"`
	// Notify receives failed tasks and trouble with devices and data.
	Notify string `json:",omitempty"`
	// NoAgentUpdates: agents do not update themselves.
	NoAgentUpdates bool `json:",omitempty"`
	// NoBackups turns the daily sealed copy of the state off; BackupBucket is
	// the ID of a bucket that gets it too.
	NoBackups    bool   `json:",omitempty"`
	BackupBucket string `json:",omitempty"`
	// Peer: exchange between devices, "on" for all, "off", or "" as each
	// agent was started.
	Peer string `json:",omitempty"`
	// Limits guard memory and disks (limits.go).
	Limits Limits `json:",omitzero"`
}

func (q *queue) project(id string) *Project {
	for i := range q.Projects {
		if q.Projects[i].ID == id {
			return &q.Projects[i]
		}
	}
	return nil
}
func (q *queue) deployment(id string) *Deployment {
	for i := range q.Deployments {
		if q.Deployments[i].ID == id {
			return &q.Deployments[i]
		}
	}
	return nil
}

// Framework detection.

type preset struct {
	Framework, Install, Build, Output, Start, Kind string
	SPA                                            bool
	MiB                                            int
	Builder                                        string `json:",omitempty"`
	Port                                           int    `json:",omitempty"`
}

var exposePattern = regexp.MustCompile(`(?mi)^\s*EXPOSE\s+(\d+)`)

// detect guesses build settings from the files at the project root.
func detect(files []string, read func(string) []byte) preset {
	has := func(n string) bool { return slices.Contains(files, n) }
	if has("Dockerfile") {
		// An explicit Dockerfile wins: build exactly what the project describes.
		p := preset{Framework: "Dockerfile", Kind: "docker", MiB: 256, Builder: "dockerfile", Port: 3000}
		if m := exposePattern.FindSubmatch(read("Dockerfile")); m != nil {
			fmt.Sscan(string(m[1]), &p.Port)
		}
		return p
	}
	install := "npm install"
	switch {
	case has("pnpm-lock.yaml"):
		install = "npx --yes pnpm install --frozen-lockfile"
	case has("yarn.lock"):
		install = "npx --yes yarn install --frozen-lockfile"
	case has("package-lock.json"):
		install = "npm ci"
	}
	if has("package.json") {
		var pkg struct {
			Scripts                       map[string]string
			Dependencies, DevDependencies map[string]string
		}
		json.Unmarshal(read("package.json"), &pkg)
		dep := func(n string) bool { return pkg.Dependencies[n] != "" || pkg.DevDependencies[n] != "" }
		build := ""
		if pkg.Scripts["build"] != "" {
			build = "npm run build"
		}
		switch {
		case dep("next"):
			return preset{"Next.js", install, "npm run build", "", "npx next start -H 127.0.0.1 -p $PORT", "app", false, 512, "", 0}
		case dep("nuxt"):
			return preset{"Nuxt", install, "npm run build", "", "node .output/server/index.mjs", "app", false, 256, "", 0}
		case dep("astro"):
			return preset{"Astro", install, "npm run build", "dist", "", "static", false, 32, "", 0}
		case dep("react-scripts"):
			return preset{"Create React App", install, "npm run build", "build", "", "static", true, 32, "", 0}
		case dep("vite"):
			return preset{"Vite", install, "npm run build", "dist", "", "static", true, 32, "", 0}
		case pkg.Scripts["start"] != "":
			return preset{"Node.js", install, build, "", "npm start", "app", false, 256, "", 0}
		case build != "":
			return preset{"Static build", install, build, "dist", "", "static", true, 32, "", 0}
		}
		return preset{"Node.js", install, "", "", "node index.js", "app", false, 256, "", 0}
	}
	if has("requirements.txt") || has("pyproject.toml") {
		p := preset{Framework: "Python", Kind: "app", MiB: 128}
		if has("requirements.txt") {
			p.Install = "python -m pip install -r requirements.txt --target .packages"
		}
		req := strings.ToLower(string(read("requirements.txt")))
		entry := "main"
		if has("app.py") && !has("main.py") {
			entry = "app"
		}
		switch {
		case has("manage.py"):
			p.Framework, p.Start = "Django", "python manage.py runserver 127.0.0.1:$PORT --noreload"
		case strings.Contains(req, "fastapi"):
			p.Framework, p.Start = "FastAPI", "python -m uvicorn "+entry+":app --host 127.0.0.1 --port $PORT"
		case strings.Contains(req, "flask"):
			p.Framework, p.Start = "Flask", "python -m flask --app "+entry+" run --host 127.0.0.1 --port $PORT"
		default:
			p.Start = "python " + entry + ".py"
		}
		return p
	}
	if has("go.mod") {
		return preset{"Go", "", "go build -o server.bin .", "", "server.bin", "app", false, 64, "", 0}
	}
	if has("index.html") {
		return preset{"Static HTML", "", "", "", "", "static", false, 16, "", 0}
	}
	if has("public/") {
		return preset{"Static HTML", "", "", "public", "", "static", false, 16, "", 0}
	}
	return preset{"Other", "", "", "", "", "app", false, 128, "", 0}
}

// zipListing reads root names and small files from an uploaded archive,
// looking through a single top-level folder the way agents unpack it.
func zipListing(data []byte, root string) ([]string, func(string) []byte) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, func(string) []byte { return nil }
	}
	return zipNames(r, root)
}

func zipNames(r *zip.Reader, root string) ([]string, func(string) []byte) {
	strip := commonTop(r.File)
	base := strings.Trim(root, "/")
	if base != "" {
		base += "/"
	}
	seen := map[string]bool{}
	files := map[string]*zip.File{}
	for _, f := range r.File {
		name := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), strip)
		rest, ok := strings.CutPrefix(name, base)
		if !ok || rest == "" {
			continue
		}
		first, more, isDir := strings.Cut(rest, "/")
		if isDir {
			seen[first+"/"] = true
		} else {
			seen[first] = true
			files[first] = f
		}
		_ = more
	}
	var out []string
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, func(n string) []byte {
		f := files[n]
		if f == nil || f.UncompressedSize64 > 1<<20 {
			return nil
		}
		rc, err := f.Open()
		if err != nil {
			return nil
		}
		defer rc.Close()
		b, _ := io.ReadAll(io.LimitReader(rc, 1<<20))
		return b
	}
}

// commonTop returns "dir/" when every entry lives in one top-level folder.
func commonTop(files []*zip.File) string {
	top := ""
	for _, f := range files {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		first, _, isDir := strings.Cut(name, "/")
		if !isDir {
			return ""
		}
		if top == "" {
			top = first
		} else if top != first {
			return ""
		}
	}
	if top == "" {
		return ""
	}
	return top + "/"
}

// Requests from the panel.

type projectRequest struct {
	Action, ID, Deployment      string
	Name, Repo, Branch, Root    string
	Token                       string
	Framework, Install, Build   string
	Output, Start, Kind, Health string
	OS                          string
	SPA, Sleep                  bool
	Env                         map[string]string
	Resources
	Replicas, MaxReplicas, BuildMiB int
	DiskMiB                         int
	Scale                           Scale
	Container
	Binary         []byte
	Module         string // an archive uploaded before (code.go)
	File           string
	Domain, Prefix string
	Strip, Force   bool
	WWW            bool // also connect the www twin as a redirect
	Full           bool // the whole build log rather than its end
	PublicURL      string
	Patch          projectPatch
	Rollout        Rollout
	Percent        int
	Disks          *[]DiskMount
	Secrets        *map[string]string
	Stack          string
	Limit          int
}

func (q *queue) quotaOf(owner string) *Quota {
	if owner == "" {
		return nil
	}
	if t := q.tenant(owner); t != nil {
		return &t.Quota
	}
	return &Quota{}
}

// projectUsage counts an owner's projects, raw services and domains.
func (q *queue) projectUsage(projects []Project, services []Service, domains []Domain, owner string) Quota {
	var u Quota
	for _, p := range projects {
		if p.Owner == owner {
			n := max(p.Replicas, p.MaxReplicas)
			u.Services++
			u.Replicas += n
			u.CPU += n * p.CPU
			u.MiB += n * p.MiB
			u.DiskMiB += n * p.DiskMiB
			if c := canaryCopies(p); c > 0 {
				u.Replicas += c
				u.CPU += c * p.CPU
				u.MiB += c * p.MiB
			}
		}
	}
	for _, s := range services {
		if s.Owner == owner && s.Project == "" {
			u.Services++
			u.Replicas += s.Replicas
			u.CPU += s.Replicas * s.CPU
			u.MiB += s.Replicas * s.MiB
			u.DiskMiB += s.Replicas * s.DiskMiB
		}
	}
	for _, d := range domains {
		if d.Owner == owner && d.Redirect == "" {
			u.Domains++
		}
	}
	k := keepUsage(&q.database, owner)
	u.Services, u.Replicas, u.CPU, u.MiB, u.DiskMiB = u.Services+k.Services, u.Replicas+k.Replicas, u.CPU+k.CPU, u.MiB+k.MiB, u.DiskMiB+k.DiskMiB
	return u
}

// buildMinutes sums today's build time of an owner.
func (q *queue) buildMinutes(owner string, now time.Time) int {
	day := now.Add(-24 * time.Hour).Unix()
	ms := int64(0)
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if j.Kind == "build" && j.Finished > day {
			if d := q.deployment(j.Deploy); d != nil && d.Owner == owner {
				ms += j.DurationMS
			}
		}
	}
	return int(ms / 60000)
}

func cleanPrefix(p string) (string, bool) {
	p = "/" + strings.Trim(strings.TrimSpace(p), "/")
	if len(p) > 100 || strings.ContainsAny(p, "?#%\\ ") || strings.Contains(p, "//") || strings.Contains(p, "/..") {
		return "", false
	}
	return p, true
}

// settingsFrom validates and applies editable project settings.
func settingsFrom(p *Project, a projectRequest) error {
	if !relPath(strings.Trim(a.Root, "/")) || !relPath(strings.Trim(a.Output, "/")) {
		return bad("Папки проекта и результата указываются относительно корня репозитория, без ..")
	}
	if a.Kind != "app" && a.Kind != "static" && a.Kind != "docker" {
		return bad("Тип проекта: сайт, приложение или контейнер")
	}
	if err := validContainer(&a.Container, a.Kind, a.Replicas); err != nil {
		return err
	}
	if a.Kind == "docker" {
		// Containers are built on the hosting device from the source.
		a.Install, a.Build, a.Output, a.Start = "", "", "", ""
	}
	for _, c := range []string{a.Install, a.Build, a.Start} {
		if len(c) > 1024 || strings.ContainsAny(c, "\x00\n\r") {
			return bad("Команды должны помещаться в одну строку до 1024 символов")
		}
	}
	if a.Kind == "app" && strings.TrimSpace(a.Start) == "" {
		return bad("Укажите команду запуска приложения, порт приходит в переменной PORT")
	}
	if a.OS != "" && a.OS != "linux" && a.OS != "windows" && a.OS != "darwin" {
		return bad("ОС: linux, windows, darwin или любая")
	}
	if a.Replicas < 1 || a.Replicas > maxCount || a.MaxReplicas < 0 || a.MaxReplicas > maxCount || a.CPU < 0 || a.CPU > 64 || a.MiB < 16 || a.MiB > 1<<20 {
		return bad("Допустимо от 1 копии, от 0 до 64 CPU и не менее 16 МиБ памяти")
	}
	if a.BuildMiB == 0 {
		a.BuildMiB = defaultBuildMB
	}
	if a.BuildMiB < 256 || a.BuildMiB > 1<<20 {
		return bad("Память для сборки должна составлять не менее 256 МиБ")
	}
	if a.DiskMiB < 0 || a.DiskMiB > 1<<30 {
		return bad("Диск на копию не может быть отрицательным")
	}
	health := a.Health
	if health == "" {
		health = "/"
	}
	if !strings.HasPrefix(health, "/") || len(health) > 200 {
		return bad("Путь проверки начинается с /")
	}
	if err := validEnv(a.Env); err != nil {
		return err
	}
	p.Root, p.Output = strings.Trim(a.Root, "/"), strings.Trim(a.Output, "/")
	p.Framework, p.Install, p.Build, p.Start = clip(a.Framework, 40), strings.TrimSpace(a.Install), strings.TrimSpace(a.Build), strings.TrimSpace(a.Start)
	p.Kind, p.Health, p.OS, p.SPA, p.Sleep, p.Env = a.Kind, health, a.OS, a.SPA, a.Sleep, a.Env
	p.Resources, p.Replicas, p.MaxReplicas, p.BuildMiB, p.DiskMiB = a.Resources, a.Replicas, a.MaxReplicas, a.BuildMiB, a.DiskMiB
	p.Container = a.Container
	if err := validScale(&a.Scale); err != nil {
		return err
	}
	p.Scale = a.Scale
	if p.Volume != "" {
		p.MaxReplicas = 1
	}
	if p.MaxReplicas != 0 && p.MaxReplicas < p.Replicas {
		p.MaxReplicas = p.Replicas
	}
	return nil
}

// projectAPI serves /hosting/project. GitHub calls run without holding the lock.
func (q *queue) projectAPI(w http.ResponseWriter, r *http.Request, who role) {
	var a projectRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 48<<20)).Decode(&a); err != nil {
		writeReply(w, nil, bad("Некорректный запрос"))
		return
	}
	owner := ""
	if who.tenant != nil {
		owner = who.tenant.ID
	}
	quiet := []string{"detect", "branches", "stats", "requests", "runtime-logs", "logs"}
	if who.tenant != nil && a.Action != "settings" {
		// Projects of others need a permission, own ones hosting access.
		q.Lock()
		p := q.project(a.ID)
		foreign := p != nil && p.Owner != owner
		q.Unlock()
		if foreign && (who.may(permHostingManage) || who.may(permHostingView) && slices.Contains(quiet, a.Action)) {
			who, owner = who.elevated(), ""
		} else if !who.tenant.can(accessHosting) {
			writeReply(w, nil, errNoPerm)
			return
		}
	}
	var out any
	var err error
	switch a.Action {
	case "detect":
		out, err = q.detectProject(a)
	case "create":
		out, err = q.createProject(r, who, owner, a)
	case "settings":
		if !who.may(permSettings) {
			err = errNoPerm
			break
		}
		u, e := url.Parse(strings.TrimRight(a.PublicURL, "/"))
		if a.PublicURL != "" && (e != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.Path != "") {
			err = bad("Публичный адрес вида https://cluster.example.com")
			break
		}
		q.Lock()
		db := q.database
		db.Settings.PublicURL = strings.TrimRight(a.PublicURL, "/")
		err = q.save(db)
		q.Unlock()
		out = true
	default:
		out, err = q.changeProject(r, who, owner, a)
	}
	if err == nil && !slices.Contains(quiet, a.Action) {
		q.record(r, "project-"+a.Action, a.ID, a.Name+a.Domain, a.Deployment)
	}
	writeReply(w, out, err)
}

func (q *queue) detectProject(a projectRequest) (any, error) {
	root := strings.Trim(a.Root, "/")
	if !relPath(root) {
		return nil, bad("Некорректная папка проекта")
	}
	if len(a.Binary) > 0 || a.Module != "" {
		var files []string
		var read func(string) []byte
		if a.Module != "" {
			if z, drop, err := q.openZip(a.Module); err == nil {
				defer drop()
				files, read = zipNames(z, root)
			}
		} else {
			files, read = zipListing(a.Binary, root)
		}
		if files == nil {
			return detect([]string{cleanFile(a.File)}, func(string) []byte { return nil }), nil
		}
		return detect(files, read), nil
	}
	repo, err := parseRepo(a.Repo)
	if err != nil {
		return nil, bad(err.Error())
	}
	info, err := q.gh.repo(repo, a.Token)
	if err != nil {
		return nil, bad(err.Error())
	}
	branch := a.Branch
	if branch == "" {
		branch = info.DefaultBranch
	}
	files, err := q.gh.listing(repo, branch, root, a.Token)
	if err != nil {
		return nil, bad(err.Error())
	}
	p := detect(files, func(n string) []byte { return q.gh.file(repo, branch, path.Join(root, n), a.Token) })
	return map[string]any{"Preset": p, "Branch": branch, "Private": info.Private, "Repo": repo}, nil
}

func (q *queue) createProject(r *http.Request, who role, owner string, a projectRequest) (any, error) {
	if !serviceName.MatchString(a.Name) || len(a.Name) > 32 {
		return nil, bad("Имя проекта: до 32 латинских букв в нижнем регистре, цифр и дефисов")
	}
	p := Project{ID: rand.Text(), Name: a.Name, Owner: owner, Created: time.Now().Unix()}
	if err := settingsFrom(&p, a); err != nil {
		return nil, err
	}
	var commit commitInfo
	if a.Repo != "" {
		repo, err := parseRepo(a.Repo)
		if err != nil {
			return nil, bad(err.Error())
		}
		info, err := q.gh.repo(repo, a.Token)
		if err != nil {
			return nil, bad(err.Error())
		}
		p.Repo, p.Branch = repo, a.Branch
		if p.Branch == "" {
			p.Branch = info.DefaultBranch
		}
		if commit, err = q.gh.commit(repo, p.Branch, a.Token); err != nil {
			return nil, bad(err.Error())
		}
		p.Token = q.seal.seal(a.Token)
		p.LastSHA = commit.SHA
		p.HookSecret = rand.Text() + rand.Text()
	} else if len(a.Binary) == 0 && a.Module == "" && !(a.Kind == "docker" && a.Builder == "image") {
		return nil, bad("Укажите репозиторий GitHub, загрузите архив проекта или выберите готовый образ")
	}
	q.Lock()
	if q.projectByName(a.Name) != nil || q.serviceByName(a.Name) != nil {
		q.Unlock()
		return nil, bad("Проект или сервис с таким именем уже существует")
	}
	err := q.attachTo(&p, a, time.Now())
	if err == nil {
		err = q.checkQuota(owner, append(slices.Clone(q.Projects), p), q.Domains)
	}
	if err != nil {
		q.Unlock()
		return nil, err
	}
	p.Stack = a.Stack
	public := q.Settings.PublicURL
	db := q.database
	db.Projects = append(slices.Clone(q.Projects), p)
	err = q.save(db)
	q.Unlock()
	if err != nil {
		return nil, err
	}
	// Webhooks need Main to be reachable from GitHub; otherwise Main polls.
	if p.Repo != "" {
		hookErr := "Main не опубликован по HTTPS, поэтому новые коммиты проверяются раз в минуту"
		if strings.HasPrefix(public, "https://") {
			id, err := q.gh.createHook(p.Repo, a.Token, public+"/hosting/github/"+p.ID, p.HookSecret)
			if err == nil {
				hookErr = ""
				q.updateProject(p.ID, func(x *Project) { x.HookID = id })
			} else {
				hookErr = "Webhook не создан (" + err.Error() + "). Новые коммиты проверяются раз в минуту"
			}
		}
		q.updateProject(p.ID, func(x *Project) { x.HookError = hookErr })
		d, err := q.newDeployment(p.ID, "production", p.Branch, commit, 0, "github", "")
		if err != nil {
			return nil, err
		}
		return map[string]string{"ID": p.ID, "Deployment": d.ID}, nil
	}
	origin, code := "image", ""
	if len(a.Binary) > 0 || a.Module != "" {
		if origin, code, err = "upload", "", nil; true {
			code, err = q.takeCode(a.Binary, a.Module, owner)
		}
		if err != nil {
			return nil, err
		}
	}
	d, err := q.newDeployment(p.ID, "production", "", commitInfo{}, 0, origin, code)
	if err != nil {
		return nil, err
	}
	return map[string]string{"ID": p.ID, "Deployment": d.ID}, nil
}

// attachTo changes the disks and secrets of a project. Called with q locked.
func (q *queue) attachTo(p *Project, a projectRequest, now time.Time) error {
	if a.Disks != nil {
		p.Disks = *a.Disks
		for i := range p.Disks {
			p.Disks[i].Path = strings.TrimSpace(p.Disks[i].Path)
		}
	}
	if a.Secrets != nil {
		p.Secrets = map[string]string{}
		if len(*a.Secrets) > 100 {
			return badAt("Secrets", "Секретов — до 100")
		}
		for name, ref := range *a.Secrets {
			s := q.secretFor(ref, p.Owner)
			if !envName.MatchString(name) || s == nil {
				return badAt("Secrets", "Секрет для переменной "+clipName(name, 60)+" не найден или недоступен")
			}
			p.Secrets[name] = s.ID
		}
	}
	return q.checkDisks(p)
}

func (q *queue) projectByName(name string) *Project {
	for i := range q.Projects {
		if q.Projects[i].Name == name {
			return &q.Projects[i]
		}
	}
	return nil
}

func (q *queue) checkQuota(owner string, projects []Project, domains []Domain) error {
	limit := q.quotaOf(owner)
	if limit == nil {
		return nil
	}
	if t := q.tenant(owner); t == nil || t.Suspended {
		return bad("Учётная запись приостановлена администратором")
	}
	u := q.projectUsage(projects, q.Services, domains, owner)
	if !u.fits(*limit) {
		return bad(fmt.Sprintf("Превышен лимит: проектов %d из %s, копий %d из %s, CPU %d из %s, памяти %d из %s МиБ, диска %d из %s МиБ, доменов %d из %s",
			u.Services, quotaText(limit.Services), u.Replicas, quotaText(limit.Replicas), u.CPU, quotaText(limit.CPU), u.MiB, quotaText(limit.MiB),
			u.DiskMiB, quotaText(limit.DiskMiB), u.Domains, quotaText(limit.Domains)))
	}
	return nil
}

// updateProject changes a project under the lock and saves it.
func (q *queue) updateProject(id string, f func(*Project)) {
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Projects = slices.Clone(q.Projects)
	for i := range db.Projects {
		if db.Projects[i].ID == id {
			f(&db.Projects[i])
		}
	}
	if err := q.save(db); err != nil {
		log.Print(err)
	}
}

// newDeployment registers a deployment and starts its pipeline.
func (q *queue) newDeployment(projectID, target, branch string, c commitInfo, pr int, origin, code string) (Deployment, error) {
	q.Lock()
	p := q.project(projectID)
	if p == nil {
		q.Unlock()
		return Deployment{}, bad("Проект не найден")
	}
	d := Deployment{ID: rand.Text(), Project: p.ID, Owner: p.Owner, Target: target, Branch: branch, SHA: c.SHA,
		Message: clip(strings.SplitN(c.Commit.Message, "\n", 2)[0], 200), Author: clip(c.Commit.Author.Name, 80), Origin: origin, PR: pr,
		State: "queued", Created: time.Now().Unix()}
	d.Alias = p.Name + "-" + strings.ToLower(d.ID[:6])
	if origin == "upload" {
		if d.Code = code; code == "" {
			q.Unlock()
			return Deployment{}, bad("Загрузите архив проекта")
		}
		d.Message = "Загружен архив"
	}
	if origin == "image" {
		d.Message = "Образ " + p.Image
	}
	db := q.database
	db.Deployments = append(slices.Clone(q.Deployments), d)
	err := q.save(db)
	q.Unlock()
	if err != nil {
		return Deployment{}, err
	}
	go q.runDeployment(d.ID)
	return d, nil
}

// runDeployment fetches the source and either builds it on an agent or
// publishes it as is.
func (q *queue) runDeployment(id string) {
	q.Lock()
	d, p := q.deployment(id), (*Project)(nil)
	if d != nil {
		p = q.project(d.Project)
	}
	if d == nil || p == nil {
		q.Unlock()
		return
	}
	dep, proj := *d, *p
	token := q.seal.open(proj.Token)
	q.Unlock()
	if dep.Code == "" && dep.Origin == "github" {
		q.ghStatus(proj, dep, "pending", "Загрузка исходников")
		code, err := q.repoArchive(proj.Repo, dep.SHA, token, dep.Owner, false)
		if err != nil {
			q.failDeployment(id, "Не удалось скачать репозиторий: "+err.Error())
			return
		}
		dep.Code = code
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Deployments = slices.Clone(q.Deployments)
	i := slices.IndexFunc(db.Deployments, func(x Deployment) bool { return x.ID == id })
	if i < 0 || db.Deployments[i].State != "queued" {
		return
	}
	d = &db.Deployments[i]
	d.Code = dep.Code
	script := strings.Join(slices.DeleteFunc([]string{proj.Install, proj.Build}, func(s string) bool { return s == "" }), " && ")
	if script == "" {
		// Nothing to build: the source itself is the deployment.
		d.Artifact, d.Dir, d.State, d.Ready = d.Code, path.Join(proj.Root, proj.Output), "ready", time.Now().Unix()
		if proj.Kind == "docker" {
			d.Dir = proj.Root
		}
		if d.Dir == "." {
			d.Dir = ""
		}
		q.publish(&db, d)
		if err := q.save(db); err != nil {
			log.Print(err)
		}
		go q.ghStatus(proj, *d, "success", "Опубликовано")
		q.tellDeployment(proj, *d)
		return
	}
	if proj.Owner != "" {
		if t := q.tenant(proj.Owner); t != nil && t.BuildMinutes != Unlimited && q.buildMinutes(proj.Owner, time.Now()) >= t.BuildMinutes {
			d.State, d.Error = "error", "Исчерпан суточный лимит времени сборки"
			if t.BuildMinutes == 0 {
				d.Error = "Квота пользователя не предусматривает сборку проектов"
			}
			q.save(db)
			return
		}
	}
	env := map[string]string{"CI": "1", "ORBITA": "1", "NODE_ENV": "production"}
	for k, v := range proj.Env {
		env[k] = v
	}
	if d.Target == "preview" {
		for k, v := range proj.PreviewEnv {
			env[k] = v
		}
	}
	art := path.Join(proj.Root, proj.Output)
	if art == "" {
		art = "."
	}
	t := Task{Kind: "build", Name: own("Сборка " + proj.Name), Module: d.Code, File: "source.zip", Command: script, Root: proj.Root,
		ArtifactDir: art, Deploy: d.ID, OS: proj.OS, Shared: proj.Owner != "", BuildEnv: env,
		Resources: Resources{CPU: 1, MiB: proj.BuildMiB}, Timeout: 1800, Retries: 1, DiskMiB: 2048}
	if q.roomFor(1) != nil {
		d.State, d.Error = "error", "Очередь задач заполнена: дождитесь выполнения или отмените часть задач."
		q.save(db)
		return
	}
	job := Job{Task: t, ID: rand.Text(), Created: time.Now().Unix(), State: "pending"}
	db.Jobs = append(slices.Clone(q.Jobs), job)
	d.State, d.Job = "building", job.ID
	if err := q.save(db); err != nil {
		log.Print(err)
		return
	}
	go q.ghStatus(proj, *d, "pending", "Сборка")
}

// tellDeployment sends the outcome of a deployment to the project's address.
// Called with q locked.
func (q *queue) tellDeployment(p Project, d Deployment) {
	what := "новая версия"
	if d.Target == "preview" {
		what = "предпросмотр ветки " + d.Branch
	}
	if d.Message != "" {
		what += " «" + d.Message + "»"
	}
	switch d.State {
	case "ready":
		q.tell(p, "deployed", "опубликовано: "+what, absoluteURL(q, q.labelURL(d.Alias)))
	case "error":
		q.tell(p, "deploy-failed", "не удалось развернуть: "+what+". "+strings.SplitN(d.Error, "\n", 2)[0], "")
	}
}

func (q *queue) failDeployment(id, msg string) {
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Deployments = slices.Clone(q.Deployments)
	for i := range db.Deployments {
		if db.Deployments[i].ID == id {
			db.Deployments[i].State, db.Deployments[i].Error = "error", clip(msg, 2000)
			if p := q.project(db.Deployments[i].Project); p != nil {
				go q.ghStatus(*p, db.Deployments[i], "failure", "Ошибка")
				q.tellDeployment(*p, db.Deployments[i])
			}
		}
	}
	q.save(db)
}

// reconcileBuilds finishes deployments whose build tasks ended.
// Called with q locked.
func (q *queue) reconcileBuilds() {
	var db *database
	for i, d := range q.Deployments {
		if d.State != "building" {
			continue
		}
		j, ok := q.find(d.Job)
		if !ok || j.State == "pending" {
			if !ok {
				j.State = "cancelled"
			} else {
				continue
			}
		}
		if db == nil {
			c := q.database
			c.Deployments = slices.Clone(q.Deployments)
			db = &c
		}
		nd := &db.Deployments[i]
		art, osName := q.artifactOf(j)
		switch {
		case j.State == "done" && art != "":
			nd.Artifact, nd.OS, nd.State, nd.Ready = art, osName, "ready", time.Now().Unix()
			q.publish(db, nd)
		case j.State == "done":
			nd.State, nd.Error = "error", "Сборка завершилась без результата"
		case j.State == "cancelled":
			nd.State = "canceled"
		default:
			nd.State, nd.Error = "error", clip(j.Error, 2000)
			if hint := buildHint(q.output(j)); hint != "" {
				nd.Error += ". " + hint
			}
		}
		if p := q.project(nd.Project); p != nil {
			state, text := "success", "Готово"
			if nd.State != "ready" {
				state, text = "failure", "Ошибка сборки"
			}
			go q.ghStatus(*p, *nd, state, text)
			q.tellDeployment(*p, *nd)
		}
	}
	if db != nil {
		if err := q.save(*db); err != nil {
			log.Print(err)
		}
	}
}

// artifactOf finds the artifact a build uploaded.
func (q *queue) artifactOf(j Job) (string, string) {
	if a := q.artifacts[j.ID]; a.digest != "" {
		return a.digest, a.os
	}
	out := q.output(j)
	if i := strings.LastIndex(out, "ORBITA_ARTIFACT "); i >= 0 {
		f := strings.Fields(out[i:])
		if len(f) >= 3 && len(f[1]) == 64 && q.hasModule(f[1]) {
			return f[1], f[2]
		}
	}
	return "", ""
}

type artifactRef struct{ digest, os string }

// publish promotes a ready production deployment and refreshes services.
func (q *queue) publish(db *database, d *Deployment) {
	if d.Target == "production" {
		db.Projects = slices.Clone(db.Projects)
		for i := range db.Projects {
			p := &db.Projects[i]
			if p.ID != d.Project {
				continue
			}
			cur := (*Deployment)(nil)
			for k := range db.Deployments {
				if db.Deployments[k].ID == p.Production {
					cur = &db.Deployments[k]
				}
			}
			if cur == nil || cur.Created <= d.Created {
				now := time.Now()
				if r := p.Rollout; r.On && cur != nil && cur.State == "ready" && !p.singleWriter() {
					steps := r
					steps.check()
					p.startCanary(d.ID, steps.Steps[0], r.StepMinutes > 0, now, "")
					if q.checkQuota(p.Owner, db.Projects, db.Domains) == nil {
						continue
					}
					p.logRollout(rolloutEvent{At: now.Unix(), What: "finish", Deployment: d.ID, Percent: 100, Reason: "для второй версии не хватает лимита, опубликована сразу"})
				}
				p.switchTo(d.ID, now)
			}
		}
	}
	q.syncServices(db, time.Now())
}

// syncServices derives the running services from projects: production of each
// project plus a few recent previews that sleep when nobody visits them.
func (q *queue) syncServices(db *database, now time.Time) {
	old := map[string]Service{}
	var keep []Service
	for _, s := range db.Services {
		if s.Project == "" {
			keep = append(keep, s)
		} else {
			old[s.ID] = s
		}
	}
	deps := map[string]Deployment{}
	for _, d := range db.Deployments {
		deps[d.ID] = d
	}
	add := func(s Service) {
		if o, ok := old[s.ID]; ok {
			s.Created, s.Revision, s.Stopped = o.Created, o.Revision, o.Stopped
			if o.Module != s.Module || o.Command != s.Command || o.Dir != s.Dir || o.Kind != s.Kind || o.SPA != s.SPA || o.Health != s.Health ||
				fmt.Sprint(o.Env) != fmt.Sprint(s.Env) || o.Container != s.Container || o.Deployment != s.Deployment || !slices.Equal(o.Disks, s.Disks) || o.SecretRev != s.SecretRev {
				s.Revision++
				s.Updated = now.Unix()
			}
		} else {
			s.Created, s.Updated = now.Unix(), now.Unix()
			q.lastHit[s.ID] = now // start right away, sleep later
		}
		keep = append(keep, s)
	}
	for _, p := range db.Projects {
		refs, device := q.diskRefs(db, p)
		if len(refs) > 0 {
			p.Device = device
		}
		secrets, secretRev := q.projectSecrets(db, p)
		base := Service{Disks: refs, Secrets: secrets, SecretRev: secretRev, Owner: p.Owner, Kind: p.Kind, Command: p.Start, Health: p.Health, Env: p.Env, Resources: p.Resources,
			SPA: p.SPA, Project: p.ID, File: "source.zip", DiskMiB: p.DiskMiB, Container: p.Container}
		if d, ok := deps[p.Production]; ok && d.State == "ready" {
			s := base
			s.ID, s.Name, s.Deployment, s.Module, s.Dir = "p-"+p.ID, p.Name, d.ID, d.Artifact, d.Dir
			s.Replicas, s.MaxReplicas, s.Sleep, s.OS, s.Scale = p.Replicas, p.MaxReplicas, p.Sleep, d.OS, p.Scale
			if p.Kind != "app" {
				s.OS = ""
			}
			add(s)
		}
		if d, ok := deps[canaryOf(p)]; ok && d.State == "ready" {
			s := base
			s.ID, s.Name, s.Deployment, s.Module, s.Dir, s.OS = "c-"+p.ID, d.Alias, d.ID, d.Artifact, d.Dir, d.OS
			s.Replicas = canaryCopies(p)
			if p.Kind != "app" {
				s.OS = ""
			}
			add(s)
		}
		var previews []Deployment
		for _, d := range db.Deployments {
			if d.Project == p.ID && d.Target == "preview" && d.State == "ready" && now.Sub(time.Unix(d.Created, 0)) < previewMaxAge {
				previews = append(previews, d)
			}
		}
		sort.Slice(previews, func(i, j int) bool { return previews[i].Created > previews[j].Created })
		for _, d := range previews[:min(keepPreviews, len(previews))] {
			s := base
			s.ID, s.Name, s.Deployment, s.Module, s.Dir, s.OS = "d-"+d.ID, d.Alias, d.ID, d.Artifact, d.Dir, d.OS
			s.Replicas, s.MaxReplicas, s.Sleep, s.Preview = 1, 1, true, true
			s.Resources.CPU = 0
			s.Volume, s.Device, s.Disks = "", "", nil // previews never touch production data
			if len(p.PreviewEnv) > 0 {
				s.Env = maps.Clone(p.Env)
				if s.Env == nil {
					s.Env = map[string]string{}
				}
				maps.Copy(s.Env, p.PreviewEnv)
			}
			if p.Kind != "app" {
				s.OS = ""
			}
			add(s)
		}
	}
	db.Services = keep
}

// changeProject handles every action on an existing project.
func (q *queue) changeProject(r *http.Request, who role, owner string, a projectRequest) (any, error) {
	q.Lock()
	p := q.project(a.ID)
	if p == nil || owner != "" && p.Owner != owner {
		q.Unlock()
		return nil, bad("Проект не найден")
	}
	proj := *p
	token := q.seal.open(proj.Token)
	q.Unlock()
	switch a.Action {
	case "deploy":
		if len(a.Binary) > 0 || a.Module != "" {
			code, err := q.takeCode(a.Binary, a.Module, owner)
			if err != nil {
				return nil, err
			}
			return q.newDeployment(proj.ID, "production", "", commitInfo{}, 0, "upload", code)
		}
		return q.deployLatest(proj, a.Branch)
	case "branches":
		if proj.Repo == "" {
			return []string{}, nil
		}
		list, err := q.gh.branches(proj.Repo, token)
		if err != nil {
			return nil, bad(err.Error())
		}
		return list, nil
	case "patch":
		if a.Patch.Notify != nil {
			if err := validNotify(strings.TrimSpace(*a.Patch.Notify), who.admin); err != nil {
				return nil, err
			}
		}
	case "notify-test":
		if proj.Notify == "" {
			return nil, bad("Сначала укажите и сохраните адрес")
		}
		q.tell(proj, "test", "проверка уведомлений", "")
		return true, nil
	case "redeploy":
		q.Lock()
		d := q.deployment(a.Deployment)
		if d == nil || d.Project != proj.ID {
			q.Unlock()
			return nil, bad("Развёртывание не найдено")
		}
		old := *d
		q.Unlock()
		c := commitInfo{SHA: old.SHA}
		c.Commit.Message, c.Commit.Author.Name = old.Message, old.Author
		if old.Origin == "upload" {
			nd, err := q.newDeploymentFromCode(proj.ID, old)
			return nd, err
		}
		if old.Origin == "image" {
			return q.newDeployment(proj.ID, old.Target, "", c, 0, "image", "")
		}
		return q.newDeployment(proj.ID, old.Target, old.Branch, c, old.PR, "github", "")
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	now := time.Now()
	switch a.Action {
	case "update":
		db.Projects = slices.Clone(q.Projects)
		i := slices.IndexFunc(db.Projects, func(x Project) bool { return x.ID == proj.ID })
		np := db.Projects[i]
		if err := settingsFrom(&np, a); err != nil {
			return nil, err
		}
		if a.Branch != "" {
			np.Branch = a.Branch
		}
		if a.Token != "" {
			np.Token = q.seal.seal(a.Token)
		}
		np.Updated = now.Unix()
		if err := q.checkDisks(&np); err != nil {
			return nil, err
		}
		db.Projects[i] = np
		if err := q.checkQuota(owner, db.Projects, q.Domains); err != nil {
			return nil, err
		}
		q.syncServices(&db, now)
	case "attach": // disks and secrets
		db.Projects = slices.Clone(q.Projects)
		i := slices.IndexFunc(db.Projects, func(x Project) bool { return x.ID == proj.ID })
		np := db.Projects[i]
		if err := q.attachTo(&np, a, now); err != nil {
			return nil, err
		}
		np.Updated = now.Unix()
		db.Projects[i] = np
		q.syncServices(&db, now)
	case "rollout", "canary-start", "canary-set", "canary-finish", "canary-abort":
		db.Projects = slices.Clone(q.Projects)
		i := slices.IndexFunc(db.Projects, func(x Project) bool { return x.ID == proj.ID })
		if err := q.rolloutAction(&db, i, a, actorOf(r), now); err != nil {
			return nil, err
		}
		q.syncServices(&db, now)
	case "patch", "hook-create", "hook-delete":
		db.Projects = slices.Clone(q.Projects)
		i := slices.IndexFunc(db.Projects, func(x Project) bool { return x.ID == proj.ID })
		np := db.Projects[i]
		switch a.Action {
		case "hook-create":
			np.DeployHook = newDeployHook()
		case "hook-delete":
			np.DeployHook = ""
		default:
			if err := a.Patch.apply(&np, who.admin, q.seal.seal); err != nil {
				return nil, err
			}
		}
		np.Updated = now.Unix()
		db.Projects[i] = np
		q.syncServices(&db, now)
	case "restart":
		db.Services = slices.Clone(q.Services)
		for i := range db.Services {
			if db.Services[i].ID == "p-"+proj.ID {
				db.Services[i].Revision++
			}
		}
	case "stats", "requests", "runtime-logs":
		id := "p-" + proj.ID
		if a.Deployment != "" {
			d := q.deployment(a.Deployment)
			if d == nil || d.Project != proj.ID {
				return nil, bad("Развёртывание не найдено")
			}
			if d.ID == canaryOf(proj) {
				id = "c-" + proj.ID
			} else if d.ID != proj.Production {
				id = "d-" + d.ID
			}
		}
		switch a.Action {
		case "stats":
			return q.statsView(id, now), nil
		case "requests":
			return slices.Clone(q.site(id).log), nil
		}
		out := []map[string]any{}
		for _, rep := range q.replicas {
			if rep.Service != id {
				continue
			}
			text, size := q.liveLog("rep-" + rep.ID)
			if text == "" {
				text, size = rep.Log, len(rep.Log)
			}
			out = append(out, map[string]any{"Replica": rep.ID, "Device": q.nodes[rep.Session].Name, "State": rep.State, "Log": text, "Size": size, "Since": rep.Since.Unix()})
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["Replica"].(string) < out[j]["Replica"].(string) })
		return out, nil
	case "promote":
		d := q.deployment(a.Deployment)
		if d == nil || d.Project != proj.ID || d.State != "ready" {
			return nil, bad("Основной версией может быть назначено только успешное развёртывание данного проекта")
		}
		db.Projects = slices.Clone(q.Projects)
		for i := range db.Projects {
			if db.Projects[i].ID == proj.ID {
				db.Projects[i].switchTo(d.ID, now)
				db.Projects[i].logRollout(rolloutEvent{At: now.Unix(), What: "finish", Deployment: d.ID, Percent: 100, By: actorOf(r)})
			}
		}
		q.syncServices(&db, now)
	case "cancel":
		d := q.deployment(a.Deployment)
		if d == nil || d.Project != proj.ID {
			return nil, bad("Развёртывание не найдено")
		}
		db.Deployments = slices.Clone(q.Deployments)
		db.Jobs = slices.Clone(q.Jobs)
		for i := range db.Jobs {
			if db.Jobs[i].ID == d.Job && db.Jobs[i].State == "pending" {
				db.Jobs[i].State, db.Jobs[i].Finished = "cancelled", now.Unix()
				delete(q.leases, d.Job)
			}
		}
		for i := range db.Deployments {
			if db.Deployments[i].ID == d.ID && (d.State == "queued" || d.State == "building") {
				db.Deployments[i].State = "canceled"
			}
		}
	case "stop", "start":
		db.Services = slices.Clone(q.Services)
		for i := range db.Services {
			if db.Services[i].ID == "p-"+proj.ID {
				db.Services[i].Stopped = a.Action == "stop"
			}
		}
	case "delete":
		db.Projects = slices.DeleteFunc(slices.Clone(q.Projects), func(x Project) bool { return x.ID == proj.ID })
		var modules []string
		db.Deployments = slices.DeleteFunc(slices.Clone(q.Deployments), func(d Deployment) bool {
			if d.Project == proj.ID {
				modules = append(modules, d.Code, d.Artifact)
				q.removeLogs(d.ID)
				return true
			}
			return false
		})
		db.Domains = slices.Clone(q.Domains)
		for i := range db.Domains {
			db.Domains[i].Routes = slices.DeleteFunc(slices.Clone(db.Domains[i].Routes), func(r Route) bool { return r.Project == proj.ID })
		}
		all := db.Domains
		db.Domains = slices.DeleteFunc(slices.Clone(all), func(d Domain) bool { return !keepDomain(d, all) })
		q.syncServices(&db, now)
		if err := q.save(db); err != nil {
			return nil, err
		}
		for _, m := range modules {
			q.removeUnusedModule(m)
		}
		if proj.HookID != 0 {
			go q.gh.deleteHook(proj.Repo, token, proj.HookID)
		}
		q.placeServices(now)
		return true, nil
	case "domain-add":
		name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(a.Domain), "."))
		prefix, ok := cleanPrefix(a.Prefix)
		if !domainPattern.MatchString(name) || !ok {
			return nil, bad("Домен вида example.com и путь вида / или /api")
		}
		if q.reservedDomain(name) {
			return nil, bad("Этот домен занят самим Main или адресами проектов")
		}
		db.Domains = slices.Clone(q.Domains)
		i := slices.IndexFunc(db.Domains, func(d Domain) bool { return d.Name == name })
		if i >= 0 && db.Domains[i].Owner != owner && !who.admin {
			return nil, bad("Домен уже подключён другим пользователем")
		}
		if i < 0 {
			db.Domains = append(db.Domains, Domain{Name: name, Owner: owner})
			i = len(db.Domains) - 1
		}
		routes := slices.DeleteFunc(slices.Clone(db.Domains[i].Routes), func(r Route) bool { return r.Prefix == prefix })
		db.Domains[i].Routes = append(routes, Route{Prefix: prefix, Project: proj.ID, Strip: a.Strip})
		sort.Slice(db.Domains[i].Routes, func(x, y int) bool { return len(db.Domains[i].Routes[x].Prefix) > len(db.Domains[i].Routes[y].Prefix) })
		if db.Domains[i].Added == 0 {
			db.Domains[i].Added = now.Unix()
		}
		check := []string{}
		if !db.Domains[i].Verified {
			check = append(check, name)
		}
		if twin := pairDomain(name); a.WWW && twin != "" && prefix == "/" && !q.reservedDomain(twin) {
			if j := slices.IndexFunc(db.Domains, func(d Domain) bool { return d.Name == twin }); j < 0 {
				db.Domains = append(db.Domains, Domain{Name: twin, Owner: db.Domains[i].Owner, Redirect: name, Added: now.Unix()})
				check = append(check, twin)
			} else if db.Domains[j].Owner != db.Domains[i].Owner && !who.admin {
				return nil, bad("Домен " + twin + " уже подключён другим пользователем")
			}
		}
		if err := q.checkQuota(owner, q.Projects, db.Domains); err != nil {
			return nil, err
		}
		for _, n := range check {
			go q.verifyDomain(n)
		}
	case "domain-remove":
		prefix, _ := cleanPrefix(a.Prefix)
		db.Domains = slices.Clone(q.Domains)
		for i := range db.Domains {
			if db.Domains[i].Name != a.Domain {
				continue
			}
			if r := db.Domains[i].Redirect; r != "" && slices.ContainsFunc(db.Domains, func(o Domain) bool {
				return o.Name == r && slices.ContainsFunc(o.Routes, func(x Route) bool { return x.Project == proj.ID })
			}) {
				db.Domains[i].Redirect = "" // dropped below
			}
			db.Domains[i].Routes = slices.DeleteFunc(slices.Clone(db.Domains[i].Routes), func(r Route) bool {
				return r.Prefix == prefix && r.Project == proj.ID
			})
		}
		all := db.Domains
		db.Domains = slices.DeleteFunc(slices.Clone(all), func(d Domain) bool { return !keepDomain(d, all) })
	case "domain-verify":
		d := slices.IndexFunc(q.Domains, func(d Domain) bool { return d.Name == a.Domain })
		if d < 0 {
			return nil, bad("Домен не найден")
		}
		if a.Force {
			if !who.admin {
				return nil, bad("Подтвердить домен вручную может только администратор")
			}
			db.Domains = slices.Clone(q.Domains)
			db.Domains[d].Verified, db.Domains[d].Error = true, ""
			break
		}
		go q.verifyDomain(a.Domain)
		return true, nil
	case "logs":
		d := q.deployment(a.Deployment)
		if d == nil || d.Project != proj.ID {
			return nil, bad("Развёртывание не найдено")
		}
		job, jobFound := q.find(d.Job)
		q.Unlock()
		limit := 256 << 10
		if a.Full {
			limit = 0
		}
		text, size, ok := q.readLog(d.ID, limit)
		q.Lock()
		if !ok {
			// Builds by older agents only leave the tail in the task result.
			text = d.Error
			if jobFound {
				text = q.output(job)
				if job.Error != "" {
					text += "\n" + job.Error
				}
			}
			size = len(text)
		} else if d.Error != "" && !strings.Contains(text, d.Error) {
			text += "\n" + d.Error
		}
		return map[string]any{"Log": text, "Size": size, "State": d.State}, nil
	default:
		return nil, bad("Неизвестное действие")
	}
	if err := q.save(db); err != nil {
		return nil, err
	}
	q.placeServices(now)
	return true, nil
}

// newDeploymentFromCode rebuilds an uploaded deployment from its stored code.
func (q *queue) newDeploymentFromCode(projectID string, old Deployment) (Deployment, error) {
	q.Lock()
	if !q.hasModule(old.Code) {
		q.Unlock()
		return Deployment{}, bad("Исходный архив больше не хранится. Загрузите проект заново.")
	}
	d := Deployment{ID: rand.Text(), Project: projectID, Owner: old.Owner, Target: old.Target, Origin: "upload", Code: old.Code,
		Message: "Повторная сборка", State: "queued", Created: time.Now().Unix()}
	if p := q.project(projectID); p != nil {
		d.Alias = p.Name + "-" + strings.ToLower(d.ID[:6])
	}
	db := q.database
	db.Deployments = append(slices.Clone(q.Deployments), d)
	err := q.save(db)
	q.Unlock()
	if err == nil {
		go q.runDeployment(d.ID)
	}
	return d, err
}

// reservedDomain refuses names that belong to Main or project addresses.
func (q *queue) reservedDomain(name string) bool {
	if q.domain != "" && (name == q.domain || strings.HasSuffix(name, "."+q.domain)) {
		return true
	}
	if u, err := url.Parse(q.Settings.PublicURL); err == nil && u.Hostname() == name {
		return true
	}
	return false
}

// verifyDomain checks that the domain points at Main, by address or CNAME.
func (q *queue) verifyDomain(name string) {
	q.Lock()
	public := q.Settings.PublicURL
	already, haveTLS, seen := false, false, []string(nil)
	for _, d := range q.Domains {
		if d.Name == name {
			already, haveTLS = d.Verified, d.TLS
		}
	}
	q.Unlock()
	verified, msg := false, ""
	u, err := url.Parse(public)
	if public == "" || err != nil || u.Hostname() == "" {
		msg = "Укажите публичный адрес Main в разделе «Настройки → Общие», чтобы проверить DNS"
	} else {
		mainHost := u.Hostname()
		want, _ := net.LookupHost(mainHost)
		mainIPs := ipv4(want)
		// A project may be reached through a gateway as well.
		q.Lock()
		gates := q.gatewayURLs()
		q.Unlock()
		for _, g := range gates {
			ips, _ := net.LookupHost(originHost(g))
			want = append(want, ips...)
		}
		got, _ := net.LookupHost(name)
		seen = ipv4(got)
		for _, a := range got {
			if slices.Contains(want, a) {
				verified = true
			}
		}
		if cname, err := net.LookupCNAME(name); err == nil && strings.TrimSuffix(cname, ".") == mainHost {
			verified = true
		}
		if !verified {
			q.Lock()
			q.mainIPs = mainIPs
			q.Unlock()
			switch {
			case len(got) == 0:
				msg = "DNS-запись домена не найдена. Обновление DNS может занять до нескольких часов"
			default:
				msg = "Домен указывает на " + strings.Join(got, ", ") + ". Замените прежнюю запись указанной выше"
			}
		}
	}
	// With HTTPS in front of Main, a request through the proxy shows whether
	// the certificate was issued.
	tlsOK, tlsErr := haveTLS, ""
	if (verified || already) && !haveTLS && u != nil && u.Scheme == "https" {
		tlsOK, tlsErr = probeHTTPS(name)
	}
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Domains = slices.Clone(q.Domains)
	for i := range db.Domains {
		if db.Domains[i].Name == name {
			db.Domains[i].Verified = db.Domains[i].Verified || verified
			db.Domains[i].Error, db.Domains[i].Checked, db.Domains[i].Seen = msg, time.Now().Unix(), seen
			if db.Domains[i].Verified {
				db.Domains[i].Error = ""
				db.Domains[i].TLS, db.Domains[i].TLSError = tlsOK, tlsErr
			}
		}
	}
	q.save(db)
	if verified && !already && !tlsOK && u != nil && u.Scheme == "https" {
		// Gateways learn of the domain only now and need a moment for its
		// certificate: look again soon.
		time.AfterFunc(10*time.Second, func() { q.verifyDomain(name) })
	}
}

func ipv4(addrs []string) []string {
	var out []string
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil {
			out = append(out, a)
		}
	}
	return out
}

var probeClient = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// probeHTTPS requests the domain over HTTPS; any HTTP answer means the
// certificate works.
func probeHTTPS(name string) (bool, string) {
	resp, err := probeClient.Get("https://" + name + "/")
	if err != nil {
		var cert *tls.CertificateVerificationError
		if errors.As(err, &cert) {
			return false, "Сертификат ещё не выпущен или недействителен. Он выпускается автоматически при первом обращении к домену"
		}
		return false, "HTTPS пока не отвечает: сертификат оформляется, либо порт 443 сервера закрыт"
	}
	resp.Body.Close()
	return true, ""
}

// recheckDomains verifies pending domains in the background: every minute
// during the first hour, then every 15 minutes. Domains with DNS in place
// are checked until HTTPS answers.
func (q *queue) recheckDomains(now time.Time) {
	q.Lock()
	var names []string
	for _, d := range q.Domains {
		// A domain that works may still lack the record of a second gateway.
		lacks := slices.ContainsFunc(q.siteRecords(d.Name, d.Seen), func(r siteRecord) bool { return r.Gateway != "" && !r.Found })
		if d.Verified && !lacks && (d.TLS || !strings.HasPrefix(q.Settings.PublicURL, "https://")) {
			continue
		}
		every := time.Minute
		if now.Sub(time.Unix(max(d.Added, d.Checked-3600), 0)) > time.Hour {
			every = 15 * time.Minute
		}
		if now.Sub(time.Unix(d.Checked, 0)) >= every-5*time.Second && len(names) < 50 {
			names = append(names, d.Name)
		}
	}
	public := q.Settings.PublicURL
	q.Unlock()
	if u, err := url.Parse(public); err == nil && u.Hostname() != "" {
		addrs, _ := net.LookupHost(u.Hostname())
		q.Lock()
		q.mainIPs = ipv4(addrs)
		q.Unlock()
	}
	for _, n := range names {
		q.verifyDomain(n)
	}
}

// resolve maps a request to a service: custom domains with path routes,
// project and deployment addresses under the hosting domain, and /s/NAME/.
func (q *queue) resolve(r *http.Request) (id, prefix string, found bool) {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	q.Lock()
	defer q.Unlock()
	for _, d := range q.Domains {
		if !d.Verified || d.Name != host {
			continue
		}
		if d.Redirect != "" {
			return "redirect:" + d.Redirect, "", true
		}
		for _, rt := range d.Routes { // longest prefix first
			if rt.Prefix == "/" || r.URL.Path == rt.Prefix || strings.HasPrefix(r.URL.Path, rt.Prefix+"/") {
				pre := ""
				if rt.Strip && rt.Prefix != "/" {
					pre = rt.Prefix
				}
				return "p-" + rt.Project, pre, true
			}
		}
		return "", "", true
	}
	if q.domain != "" {
		if label, ok := strings.CutSuffix(host, "."+q.domain); ok {
			id, ok := q.label(label)
			return id, "", ok || serviceName.MatchString(label)
		}
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/s/"); ok {
		label, _, _ := strings.Cut(rest, "/")
		if serviceName.MatchString(label) {
			id, _ := q.label(label)
			return id, "/s/" + label, true
		}
	}
	return "", "", false
}

// label resolves a project name, a deployment alias or a raw service name.
func (q *queue) label(label string) (string, bool) {
	if p := q.projectByName(label); p != nil {
		return "p-" + p.ID, true
	}
	for _, d := range q.Deployments {
		if d.Alias == label {
			if p := q.project(d.Project); p != nil && canaryOf(*p) == d.ID {
				return "c-" + p.ID, true
			}
			if p := q.project(d.Project); p != nil && p.Production == d.ID {
				return "p-" + p.ID, true
			}
			return "d-" + d.ID, true
		}
	}
	if s := q.serviceByName(label); s != nil {
		return s.ID, true
	}
	return "", false
}

// githubHook receives push and pull request events.
func (q *queue) githubHook(w http.ResponseWriter, r *http.Request, id string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
	if err != nil {
		return
	}
	q.Lock()
	p := q.project(id)
	var proj Project
	if p != nil {
		proj = *p
	}
	q.Unlock()
	if p == nil || !validSignature(proj.HookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	var ev struct {
		Ref, After, Action string
		Deleted            bool
		Number             int
		Commits            []struct{ Added, Modified, Removed []string }
		HeadCommit         struct {
			Message string
			Author  struct{ Name string }
		} `json:"head_commit"`
		PullRequest struct {
			Title string
			Head  struct{ Ref, SHA string }
			User  struct{ Login string }
		} `json:"pull_request"`
	}
	if json.Unmarshal(body, &ev) != nil {
		http.Error(w, "bad payload", 400)
		return
	}
	var c commitInfo
	target, branch, pr := "preview", "", 0
	var files []string
	for _, x := range ev.Commits {
		files = append(append(append(files, x.Added...), x.Modified...), x.Removed...)
	}
	switch event {
	case "ping":
		w.WriteHeader(http.StatusNoContent)
		return
	case "push":
		b, ok := strings.CutPrefix(ev.Ref, "refs/heads/")
		if !ok || ev.Deleted || len(ev.After) != 40 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		branch, c.SHA = b, ev.After
		c.Commit.Message, c.Commit.Author.Name = ev.HeadCommit.Message, ev.HeadCommit.Author.Name
		if b == proj.Branch {
			target = "production"
			q.updateProject(id, func(x *Project) { x.LastSHA = ev.After })
		}
	case "pull_request":
		if ev.Action != "opened" && ev.Action != "synchronize" && ev.Action != "reopened" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		branch, c.SHA, pr = ev.PullRequest.Head.Ref, ev.PullRequest.Head.SHA, ev.Number
		c.Commit.Message, c.Commit.Author.Name = ev.PullRequest.Title, ev.PullRequest.User.Login
	default:
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if target == "production" && proj.NoAutoDeploy || target == "preview" && proj.NoPreviews || event == "push" && !watched(proj.WatchPaths, files) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	q.Lock()
	dup := slices.ContainsFunc(q.Deployments, func(d Deployment) bool { return d.Project == id && d.SHA == c.SHA && d.Target == target })
	q.Unlock()
	if !dup {
		if _, err := q.newDeployment(id, target, branch, c, pr, "github", ""); err != nil {
			log.Print(err)
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

// pollGitHub deploys new commits for projects without a working webhook.
func (q *queue) pollGitHub() {
	q.Lock()
	var list []Project
	for _, p := range q.Projects {
		if p.Repo != "" && p.HookID == 0 && !p.NoAutoDeploy {
			list = append(list, p)
		}
	}
	q.Unlock()
	for _, p := range list {
		c, err := q.gh.commit(p.Repo, p.Branch, q.seal.open(p.Token))
		if err != nil || c.SHA == p.LastSHA {
			continue
		}
		q.updateProject(p.ID, func(x *Project) { x.LastSHA = c.SHA })
		q.newDeployment(p.ID, "production", p.Branch, c, 0, "github", "")
	}
}

func (q *queue) ghStatus(p Project, d Deployment, state, text string) {
	if p.Repo == "" || d.SHA == "" {
		return
	}
	q.Lock()
	domain, public := q.domain, q.Settings.PublicURL
	q.Unlock()
	target := ""
	if domain != "" {
		target = "https://" + d.Alias + "." + domain + "/"
	} else if strings.HasPrefix(public, "https://") {
		target = public + "/s/" + d.Alias + "/"
	}
	q.gh.status(p.Repo, q.seal.open(p.Token), d.SHA, state, target, text)
}

// pruneDeployments keeps the newest deployments of each project.
// Called with q locked.
func (q *queue) pruneDeployments() {
	byProject := map[string][]Deployment{}
	for _, d := range q.Deployments {
		byProject[d.Project] = append(byProject[d.Project], d)
	}
	var drop []Deployment
	for pid, list := range byProject {
		if len(list) <= keepDeploys {
			continue
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Created > list[j].Created })
		var keep []string
		if p := q.project(pid); p != nil {
			keep = []string{p.Production, p.Previous, canaryOf(*p)}
		}
		for _, d := range list[keepDeploys:] {
			if !slices.Contains(keep, d.ID) && d.State != "building" && d.State != "queued" {
				drop = append(drop, d)
			}
		}
	}
	if len(drop) == 0 {
		return
	}
	db := q.database
	db.Deployments = slices.DeleteFunc(slices.Clone(q.Deployments), func(d Deployment) bool {
		return slices.ContainsFunc(drop, func(x Deployment) bool { return x.ID == d.ID })
	})
	if q.save(db) == nil {
		for _, d := range drop {
			q.removeLogs(d.ID)
			q.removeUnusedModule(d.Code)
			q.removeUnusedModule(d.Artifact)
		}
	}
}

// receiveArtifact stores a build result streamed by the agent.
func (q *queue) receiveArtifact(w http.ResponseWriter, r *http.Request, p Poll, key string) {
	id := r.URL.Query().Get("job")
	ok := false
	if n := q.nodes[p.Session]; n.Name == p.Name && n.Key == key && q.leases[id].Owner == p.Session {
		if j, found := q.find(id); found && j.Kind == "build" {
			ok = true
		}
	}
	osName := q.nodes[p.Session].OS
	q.Unlock()
	if !ok {
		http.Error(w, "Нет такой сборки", http.StatusForbidden)
		return
	}
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Minute))
	// The result goes straight to devices that keep data, not to Main.
	q.Lock()
	owner := ""
	if j, ok := q.find(id); ok {
		if d := q.deployment(j.Deploy); d != nil {
			owner = d.Owner
		}
	}
	q.Unlock()
	limit := bytesOf(limits().BuildMiB)
	sum, size, err := q.putBlob(r.Body, owner, limit)
	if err != nil || size > limit {
		http.Error(w, fmt.Sprintf("Результат сборки больше %d МиБ или получен не полностью", limit>>20), 400)
		return
	}
	q.Lock()
	q.artifacts[id] = artifactRef{sum, osName}
	q.Unlock()
	writeReply(w, map[string]string{"Digest": sum}, nil)
}

var errNotZip = errors.New("not a zip")

// Project views for the panel. Secrets never leave Main.

type deploymentView struct {
	Deployment
	URL        string
	Production bool
	Running    bool
	// Waiting explains why a build has not started on any device.
	Waiting string `json:",omitempty"`
}

// buildWaiting explains why a queued build job has no device yet. Called
// with q locked; returns "" once a device has taken the job.
func (q *queue) buildWaiting(id string) string {
	j, ok := q.find(id)
	if !ok || j.State != "pending" || q.leases[id].Owner != "" {
		return ""
	}
	var code, shared, sized, fits int
	for session, p := range q.nodes {
		n := p.Node
		if q.Paused[n.Name] || !n.Code {
			continue
		}
		code++
		if j.Shared && !q.Shared[n.Name] {
			continue
		}
		shared++
		if !j.Resources.fits(n.Resources) || j.DiskMiB > n.DiskMiB || j.OS != "" && j.OS != n.OS {
			continue
		}
		sized++
		if j.Resources.fits(q.free(session)) {
			fits++
		}
	}
	switch {
	case code == 0:
		return "Нет подключённых устройств, допускающих выполнение кода (флаг -allow-code или параметр «Собственный код» в настройках устройства)"
	case shared == 0:
		return "Проекты пользователей собираются только на устройствах, открытых для пользователей. Доступ включается в разделе «Хостинг», вкладка «Устройства»"
	case sized == 0:
		return fmt.Sprintf("Ни одно устройство не располагает ресурсами для сборки: требуется %d МиБ памяти и %d МиБ диска", j.MiB, j.DiskMiB)
	case fits == 0:
		return "Подходящие устройства заняты. Сборка начнётся после освобождения ресурсов"
	}
	return "Сборка будет передана устройству при следующем обращении к Main"
}

type domainView struct {
	Domain, Prefix, Error, URL string
	Strip, Verified            bool
	// Redirect is the domain this one forwards to.
	Redirect string `json:",omitempty"`
	// The DNS record to create: type, host and value.
	RecordType, RecordHost, RecordValue string
	// Records are all of them: one for every gateway.
	Records  []siteRecord `json:",omitempty"`
	TLS      bool
	TLSError string `json:",omitempty"`
	Checked  int64
}
type projectView struct {
	Project
	HasToken    bool
	URL, State  string
	OwnerName   string
	Service     *serviceView `json:",omitempty"`
	Deployments []deploymentView
	Domains     []domainView
	CronRuns    []cronRun        `json:",omitempty"`
	Versions    []versionTraffic `json:",omitempty"`
}

func (q *queue) labelURL(label string) string {
	if q.domain != "" {
		return "https://" + label + "." + q.domain + "/"
	}
	return "/s/" + label + "/"
}

func canaryOf(p Project) string {
	if p.Canary == nil {
		return ""
	}
	return p.Canary.Deployment
}

// projectIndex sorts what belongs to projects in one walk: a view of
// hundreds of them must not go through everything for each.
type projectIndex struct {
	deployments map[string][]*Deployment
	services    map[string][]*Service
	replicas    map[string]bool // services with a running copy
	domains     map[string][]*Domain
	redirects   map[string][]*Domain // by the domain they lead to
}

func (q *queue) projectIndex() *projectIndex {
	x := &projectIndex{map[string][]*Deployment{}, map[string][]*Service{}, map[string]bool{}, map[string][]*Domain{}, map[string][]*Domain{}}
	for i := range q.Deployments {
		d := &q.Deployments[i]
		x.deployments[d.Project] = append(x.deployments[d.Project], d)
	}
	for i := range q.Services {
		if s := &q.Services[i]; s.Project != "" {
			x.services[s.Project] = append(x.services[s.Project], s)
		}
	}
	for _, r := range q.replicas {
		if r.State == "running" {
			x.replicas[r.Service] = true
		}
	}
	for i := range q.Domains {
		d := &q.Domains[i]
		if d.Redirect != "" {
			x.redirects[d.Redirect] = append(x.redirects[d.Redirect], d)
		}
		for _, r := range d.Routes {
			if list := x.domains[r.Project]; len(list) == 0 || list[len(list)-1] != d {
				x.domains[r.Project] = append(list, d)
			}
		}
	}
	return x
}

func (q *queue) projectView(p Project) projectView { return q.projectViewIn(p, q.projectIndex()) }

func (q *queue) projectViewIn(p Project, idx *projectIndex) projectView {
	v := projectView{Project: p, HasToken: p.Token != "", URL: q.labelURL(p.Name), State: "empty"}
	v.Token, v.HookSecret = "", ""
	if v.Edge.Password != "" {
		v.Edge.Password = "set"
	}
	for _, c := range p.Crons {
		run := cronRun{}
		if r := q.cronRuns[cronID(p.ID, c)]; r != nil {
			run = *r
		}
		v.CronRuns = append(v.CronRuns, run)
	}
	if t := q.tenant(p.Owner); t != nil {
		v.OwnerName = t.Name
	}
	v.Versions = q.versionViews(p, time.Now())
	running := map[string]bool{}
	for _, s := range idx.services[p.ID] {
		if s.ID == "p-"+p.ID {
			sv := q.serviceView(*s)
			v.Service = &sv
		}
		if idx.replicas[s.ID] {
			running[s.Deployment] = true
		}
	}
	v.Deployments = slices.Grow(v.Deployments, len(idx.deployments[p.ID]))
	for _, d := range idx.deployments[p.ID] {
		dv := deploymentView{Deployment: *d, URL: q.labelURL(d.Alias), Production: d.ID == p.Production, Running: running[d.ID]}
		if d.State == "building" && d.Job != "" {
			if dv.Waiting = q.buildWaiting(d.Job); dv.Waiting != "" {
				dv.State = "queued"
			}
		}
		v.Deployments = append(v.Deployments, dv)
	}
	sort.Slice(v.Deployments, func(i, j int) bool { return v.Deployments[i].Created > v.Deployments[j].Created })
	if len(v.Deployments) > 0 {
		v.State = v.Deployments[0].State
		if v.State == "ready" || p.Production != "" && v.State != "building" && v.State != "queued" {
			v.State = "ready"
			if p.Production == "" {
				v.State = v.Deployments[0].State
			}
		}
	}
	mainHost := ""
	if u, err := url.Parse(q.Settings.PublicURL); err == nil {
		mainHost = u.Hostname()
	}
	view := func(d Domain, prefix string, strip bool) domainView {
		kind, host, value := dnsRecord(d.Name, mainHost, q.mainIPs)
		return domainView{Domain: d.Name, Prefix: prefix, Strip: strip, Verified: d.Verified, Error: d.Error, URL: "https://" + d.Name + prefix,
			Redirect: d.Redirect, RecordType: kind, RecordHost: host, RecordValue: value, Records: q.siteRecords(d.Name, d.Seen), TLS: d.TLS, TLSError: d.TLSError, Checked: d.Checked}
	}
	for _, d := range idx.domains[p.ID] {
		for _, r := range d.Routes {
			if r.Project == p.ID {
				v.Domains = append(v.Domains, view(*d, r.Prefix, r.Strip))
				if r.Prefix == "/" {
					for _, o := range idx.redirects[d.Name] {
						v.Domains = append(v.Domains, view(*o, "/", false))
					}
				}
			}
		}
	}
	return v
}

// quotaText prints a quota value, with ∞ for no limit.
func quotaText(v int) string {
	if v == Unlimited {
		return "∞"
	}
	return fmt.Sprint(v)
}

// buildHint recognises common build failures and suggests a fix.
func buildHint(log string) string {
	switch {
	case strings.Contains(log, "Treating warnings as errors because process.env.CI = true"):
		return "Create React App прерывает сборку из-за предупреждений ESLint при CI=true. Устраните предупреждения или добавьте в переменные окружения проекта CI=false"
	case strings.Contains(log, "JavaScript heap out of memory"):
		return "Сборке не хватило памяти. Увеличьте параметр «Память для сборки» в настройках проекта"
	case strings.Contains(log, "command not found") || strings.Contains(log, "is not recognized as an internal or external command"):
		return "На устройстве сборки отсутствует необходимая программа. Установите её или выберите устройство, на котором она есть"
	}
	return ""
}
