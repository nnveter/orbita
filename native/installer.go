package main

// Installing an agent with one command. Main hands out a script made for the
// device: the command on the screen stays short, needs no files to carry
// around and is the same for every system with that shell:
//
//	curl -fsSL -H 'Authorization: Bearer KEY' 'https://MAIN/agent/install.sh?o=…' | sh
//	powershell -Command "irm 'https://MAIN/agent/install.ps1?o=…' -Headers @{…} | iex"
//
// "o" is what was chosen in the panel (installOptions as base64url JSON). The
// key travels only in the header and in the script itself.

import (
	"archive/tar"
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

//go:embed installers examples/stats.py examples/docker.json
var installerFiles embed.FS

// agentImage is what the Docker scripts build. It is not the image of the
// bundle: a Main on the same computer may be running from that one.
const agentImage = "orbita-agent:" + version

type installOptions struct {
	Server, Name string
	// Shared: the key is a shared token and the agent names itself.
	Shared bool `json:",omitempty"`
	// CPU and MiB: 0 is all the device has.
	CPU, MiB                   int    `json:",omitempty"`
	GPU, Code, Hosting, Docker bool   `json:",omitempty"`
	Port                       int    `json:",omitempty"` // direct access to hosted projects
	Work                       string `json:",omitempty"`
	// Local tells a container how to reach a Main on the same computer:
	// "main" shares the network of its container, "host" goes to the host.
	Local string `json:",omitempty"`
	Peer  int    `json:",omitempty"` // port of that Main, for Local
	// Container always starts with orbita-agent-: the script replaces a
	// container of that name, and orbita-main must never be it.
	// It is the name the panel shows in the command that removes it.
	Container string `json:",omitempty"`
	// Lang is the language of the panel the command was copied from.
	Lang string `json:",omitempty"`
}

var containerPattern = regexp.MustCompile(`^orbita-agent-[a-z0-9_.-]{1,80}$`)

func (o installOptions) check() error {
	u, err := url.Parse(o.Server)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) || o.Server != u.Scheme+"://"+u.Host {
		return bad("Некорректный адрес Main")
	}
	if !safeName.MatchString(o.Name) || o.CPU < 0 || o.CPU > 4096 || o.MiB < 0 || o.MiB > 0 && o.MiB < 128 || o.MiB > 1<<30 || o.Port < 0 || o.Port > 65535 || o.Peer < 0 || o.Peer > 65535 ||
		!slices.Contains([]string{"", "main", "host"}, o.Local) {
		return bad("Некорректные параметры установки")
	}
	if o.Container != "" && !containerPattern.MatchString(o.Container) {
		return bad("Некорректное имя контейнера")
	}
	if len(o.Work) > 240 || strings.ContainsFunc(o.Work, func(r rune) bool { return unicode.IsControl(r) || strings.ContainsRune("\"`$", r) }) {
		return bad("Папка для данных: до 240 символов, без кавычек и знака $")
	}
	return nil
}

// args is the command line of the agent, before quoting.
func (o installOptions) args(server string) []string {
	or := func(n int) string {
		if n == 0 {
			return "max"
		}
		return fmt.Sprint(n)
	}
	name := o.Name
	if o.Shared {
		name = "auto"
	}
	a := []string{"worker", "-server", server, "-name", name, "-cpu", or(o.CPU), "-memory-mib", or(o.MiB)}
	for _, f := range []struct {
		on   bool
		flag string
	}{{o.GPU, "-gpu"}, {o.Code, "-allow-code"}, {o.Hosting, "-allow-hosting"}, {o.Docker, "-allow-docker"}} {
		if f.on {
			a = append(a, f.flag)
		}
	}
	if o.Port > 0 {
		a = append(a, "-host-listen", fmt.Sprintf(":%d", o.Port))
	}
	return a
}

func shQuote(s string) string  { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
func psQuote(s string) string  { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
func cmdQuote(s string) string { return `"` + strings.ReplaceAll(s, "%", "%%") + `"` }

func quoted(list []string, quote func(string) string, sep string) string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = quote(s)
	}
	return strings.Join(out, sep)
}

// installScript fills in one of the scripts.
func installScript(kind, key, lang string, o installOptions) (string, error) {
	file := map[string]string{"install.sh": "install.sh", "install.ps1": "install.ps1", "install-docker.sh": "docker.sh", "install-docker.ps1": "docker.ps1"}[kind]
	b, err := installerFiles.ReadFile("installers/" + file)
	if err != nil {
		return "", err
	}
	text := string(scriptIn(lang, file, []byte(strings.ReplaceAll(string(b), "\r\n", "\n"))))
	quote := shQuote
	if strings.HasSuffix(kind, ".ps1") {
		quote = psQuote
	}
	fill := []string{"@KEY@", quote(key), "@BASE@", quote(o.Server), "@IMAGE@", quote(agentImage)}
	switch kind {
	case "install.sh":
		args := quoted(o.args(o.Server), shQuote, " ")
		if rest, home := strings.CutPrefix(o.Work, "~/"); home {
			args += ` -work-dir "$HOME"/` + shQuote(rest)
		} else if o.Work != "" {
			args += " -work-dir " + shQuote(o.Work)
		}
		fill = append(fill, "@ARGS@", args)
	case "install.ps1":
		run, err := installerFiles.ReadFile("installers/run.cmd")
		if err != nil {
			return "", err
		}
		a := o.args(o.Server)
		if o.Work != "" {
			a = append(a, "-work-dir", strings.TrimRight(o.Work, `\`))
		}
		run = scriptIn(lang, "run.cmd", run)
		// The file sits in a literal here-string of the script.
		body := strings.NewReplacer("@KEY@", key, "@ARGS@", quoted(a, cmdQuote, " ")).Replace(strings.ReplaceAll(string(run), "\r\n", "\n"))
		fill = append(fill, "@CMD@", strings.TrimSpace(body))
	default:
		sep, yes, no := " ", "true", "false"
		if strings.HasSuffix(kind, ".ps1") {
			sep, yes, no = ", ", "$true", "$false"
		}
		container := o.Container
		if container == "" {
			container = containerName("orbita-agent-" + strings.ToLower(o.Name))
		}
		run, args := o.container(container, o.Local)
		run2, args2 := run, args
		publish, other := yes, no
		if o.Local == "main" {
			publish = no // the port belongs to the other container
			if o.Peer > 0 {
				run2, args2 = o.container(container, "host")
				other = yes
			}
		}
		fill = append(fill, "@CONTAINER@", quote(container), "@PUBLISH@", publish, "@OTHER@", other,
			"@RUN@", quoted(run, quote, sep), "@ARGS@", quoted(args, quote, sep), "@RUN2@", quoted(run2, quote, sep), "@ARGS2@", quoted(args2, quote, sep))
	}
	return strings.NewReplacer(fill...).Replace(text), nil
}

// container lists the options of "docker run" and the arguments of the agent.
func (o installOptions) container(name, local string) (run, args []string) {
	server := o.Server
	switch local {
	case "main":
		server, run = "http://127.0.0.1:8080", []string{"--network", "container:orbita-main"}
	case "host":
		server, run = fmt.Sprintf("http://host.docker.internal:%d", o.Peer), []string{"--add-host=host.docker.internal:host-gateway"}
	}
	o.Docker = false // no containers from a container
	if o.Port > 0 && local != "main" {
		run = append(run, "-p", fmt.Sprintf("%d:%d", o.Port, o.Port))
	}
	if o.CPU > 0 {
		run = append(run, fmt.Sprintf("--cpus=%d", o.CPU))
	}
	if o.MiB > 0 {
		run = append(run, fmt.Sprintf("--memory=%dm", o.MiB), fmt.Sprintf("--memory-swap=%dm", o.MiB))
	}
	if o.GPU {
		run = append(run, "--gpus", "all")
	}
	// Data lives in a volume, so -work-dir is not passed on.
	run = append(run, "--read-only", "--tmpfs", "/tmp:exec,size=2g", "-v", name+"-data:/data", "--cap-drop=ALL", "--security-opt=no-new-privileges", "-e", "ORBITA_ISOLATION=auto")
	return run, append(o.args(server), "-profiles", "/opt/orbita/docker.json")
}

// containerName keeps what Docker allows in names: Latin letters and digits.
func containerName(s string) string {
	clean := strings.Map(func(r rune) rune {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_.-", r)) {
			return r
		}
		return -1
	}, s)
	if clean == s {
		return s
	}
	return strings.TrimRight(clean, "-") + "-" + digest([]byte(s))[:6]
}

// serveInstaller sends a script to the holder of the device's key.
func (s *server) serveInstaller(w http.ResponseWriter, r *http.Request, kind string) {
	key := bearer(r)
	var o installOptions
	b, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("o"))
	if err == nil {
		err = json.Unmarshal(b, &o)
	}
	if err != nil {
		http.Error(w, "Команда скопирована не полностью", http.StatusBadRequest)
		return
	}
	if err := o.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	lang := langOf(r)
	if slices.Contains(languages(), o.Lang) {
		if lang = o.Lang; catalogs()[lang] != nil {
			w = &langWriter{ResponseWriter: w, to: catalogs()[lang]}
		}
	}
	allowed := false
	if len(key) >= 32 && len(key) <= 256 && !strings.ContainsFunc(key, func(r rune) bool {
		return !(r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_'))
	}) {
		s.queue.Lock()
		allowed = s.queue.deviceKey(o.Name, key, s.worker)
		s.queue.Unlock()
	}
	if !allowed {
		http.Error(w, "Ключ устройства не принят: он отозван или скопирован не полностью", http.StatusUnauthorized)
		return
	}
	text, err := installScript(kind, key, lang, o)
	if err != nil {
		writeReply(w, nil, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, text)
}

// serveDockerContext sends what "docker build" needs for the agent's image.
func serveDockerContext(w http.ResponseWriter, arch string) {
	path := agentBinary("linux-" + arch)
	if path == "" {
		http.Error(w, "На Main нет агента для linux-"+arch, http.StatusNotFound)
		return
	}
	program, err := os.Open(path)
	if err != nil {
		http.Error(w, "Не удалось открыть агент", http.StatusInternalServerError)
		return
	}
	defer program.Close()
	info, err := program.Stat()
	if err != nil {
		http.Error(w, "Не удалось открыть агент", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	tw := tar.NewWriter(w)
	add := func(name string, mode, size int64, r io.Reader) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: size, ModTime: time.Unix(0, 0), Format: tar.FormatPAX}); err != nil {
			return err
		}
		_, err := io.Copy(tw, r)
		return err
	}
	for name, from := range map[string]string{"Dockerfile": "installers/Dockerfile", "stats.py": "examples/stats.py", "docker.json": "examples/docker.json"} {
		b, err := installerFiles.ReadFile(from)
		if err != nil || add(name, 0o644, int64(len(b)), bytes.NewReader(b)) != nil {
			return
		}
	}
	if add("cluster", 0o755, info.Size(), program) == nil {
		tw.Close()
	}
}
