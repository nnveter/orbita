package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

/* Requirements like python>=3.12 */

var toolPattern = regexp.MustCompile(`^([a-z][a-z0-9_.+-]{0,47}?)\s*(?:(==|>=|<=|>|<|=)\s*([0-9]+(?:\.[0-9]+){0,3}))?$`)

func parseTool(s string) (name, op, version string, ok bool) {
	m := toolPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

// validTool accepts a requirement or several joined by "|", one of which is
// enough.
func validTool(s string) bool {
	list := strings.Split(s, "|")
	return len(list) <= 20 && !slices.ContainsFunc(list, func(x string) bool { _, _, _, ok := parseTool(x); return !ok })
}

// versionCompare compares versions by the numbers both have: 3.12.4 is equal
// to 3.12.
func versionCompare(have, want string) int {
	a, b := strings.Split(have, "."), strings.Split(want, ".")
	for i := range min(len(a), len(b)) {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x - y
		}
	}
	return 0
}

func versionFits(have, op, want string) bool {
	c := versionCompare(have, want)
	switch op {
	case "":
		return true
	case "=", "==":
		return c == 0
	case ">=":
		return c >= 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	}
	return c < 0
}

/* Agent: what is installed here */

// probe asks a program for its version.
type probe struct {
	name string
	// commands to try; every one that answers adds a version.
	commands [][]string
	pattern  *regexp.Regexp
	// codes are the exit codes of an answer, only 0 when there are none.
	codes []int
}

// answered tells whether the program ended the way it should.
func (p probe) answered(err error) bool {
	code := 0
	if e := (*exec.ExitError)(nil); errors.As(err, &e) {
		code = e.ExitCode()
	} else if err != nil {
		return false
	}
	return code == 0 && len(p.codes) == 0 || slices.Contains(p.codes, code)
}

var anyVersion = regexp.MustCompile(`(\d+(?:\.\d+){1,3})`)

func probes() []probe {
	p := []probe{
		{"node", [][]string{{"node", "--version"}}, nil, nil},
		{"ffmpeg", [][]string{{"ffmpeg", "-version"}}, regexp.MustCompile(`version n?(\d+(?:\.\d+){0,3})`), nil},
		{"ffprobe", [][]string{{"ffprobe", "-version"}}, regexp.MustCompile(`version n?(\d+(?:\.\d+){0,3})`), nil},
		{"blender", append([][]string{{"blender", "--version"}}, blenderPaths()...), regexp.MustCompile(`Blender (\d+(?:\.\d+){1,3})`), nil},
		{"rocm", append([][]string{{"hipconfig", "--version"}}, installed("--version", "/opt/rocm*/bin/hipconfig", filepath.Join(os.Getenv("ProgramFiles"), "AMD", "ROCm", "*", "bin", "hipconfig.exe"))...), nil, nil},
		{"oneapi", append([][]string{{"icpx", "--version"}}, installed("--version", "/opt/intel/oneapi/compiler/latest/bin/icpx", filepath.Join(os.Getenv("ProgramFiles(x86)"), "Intel", "oneAPI", "compiler", "latest", "bin", "icpx.exe"))...), nil, nil},
		{"docker", [][]string{{"docker", "version", "--format", "{{.Server.Version}}"}}, nil, nil},
		{"git", [][]string{{"git", "--version"}}, nil, nil},
		{"go", [][]string{{"go", "version"}}, regexp.MustCompile(`go(\d+(?:\.\d+){1,3})`), nil},
		{"java", [][]string{{"java", "-version"}}, regexp.MustCompile(`version "(\d+(?:\.\d+){0,3})`), nil},
		{"rust", [][]string{{"rustc", "--version"}}, nil, nil},
		{"tesseract", [][]string{{"tesseract", "--version"}}, nil, nil},
		{"r", [][]string{{"Rscript", "--version"}}, nil, nil},
		{"dotnet", [][]string{{"dotnet", "--version"}}, nil, nil},
		{"php", [][]string{{"php", "--version"}}, nil, nil},
		{"ruby", [][]string{{"ruby", "--version"}}, nil, nil},
		{"pandoc", [][]string{{"pandoc", "--version"}}, nil, nil},
		{"imagemagick", [][]string{{"magick", "--version"}}, nil, nil},
		{"powershell", [][]string{{"pwsh", "--version"}}, nil, nil},
	}
	if runtime.GOOS == "windows" { // elsewhere it is always there
		p = append([]probe{{"sh", [][]string{{"sh", "--version"}}, nil, nil}}, p...)
	}
	if runtime.GOOS == "windows" {
		p[len(p)-1].commands = append(p[len(p)-1].commands, []string{"powershell", "-NoProfile", "-Command", "$PSVersionTable.PSVersion.ToString()"})
	}
	py := [][]string{{"python3", "--version"}, {"python", "--version"}}
	for v := 8; v <= 15; v++ {
		if runtime.GOOS == "windows" {
			py = append(py, []string{"py", "-3." + strconv.Itoa(v), "--version"})
		} else {
			py = append(py, []string{"python3." + strconv.Itoa(v), "--version"})
		}
	}
	return append(p, probe{"python", py, regexp.MustCompile(`Python (\d+(?:\.\d+){1,3})`), nil})
}

// installed finds programs that are not on PATH.
func installed(arg string, globs ...string) (out [][]string) {
	for _, g := range globs {
		found, _ := filepath.Glob(g)
		for _, f := range found {
			out = append(out, []string{f, arg})
		}
	}
	return
}

func blenderPaths() [][]string {
	var globs []string
	switch runtime.GOOS {
	case "windows":
		globs = []string{filepath.Join(os.Getenv("ProgramFiles"), "Blender Foundation", "*", "blender.exe")}
	case "darwin":
		globs = []string{"/Applications/Blender*.app/Contents/MacOS/Blender"}
	}
	return installed("--version", globs...)
}

// foundTool is one installed version and how to start it.
type foundTool struct {
	version string
	command []string
}

// toolChest is the inventory of this device.
type toolChest struct {
	sync.Mutex
	found map[string][]foundTool
	at    time.Time
	busy  bool
	// codecs are what the FFmpeg of the device really does (media.go).
	codecs   map[string][]foundTool
	codecsOf string
	codecsAt time.Time
	// orders are programs of plugins (pluginrun.go), notes how their
	// preparation goes; again asks for one more look after this one.
	orders   []toolOrder
	ordersOf string
	notes    map[string]string
	again    bool
	// tried tells how installing a package went, by its order.
	tried map[string]string
}

var toolbox toolChest

// look finds the tools again in the background when the list is old.
func (c *toolChest) look(every time.Duration) {
	c.Lock()
	defer c.Unlock()
	if c.busy || !c.at.IsZero() && time.Since(c.at) < every {
		return
	}
	c.busy = true
	list := probes()
	for _, o := range c.orders {
		list = append(list, o.probe())
	}
	go func() {
		found := findTools(list)
		c.Lock()
		if c.found, c.at = found, time.Now(); c.again {
			c.again, c.at = false, time.Time{}
		}
		c.Unlock()
		c.media(found)
		c.Lock()
		defer c.Unlock()
		c.busy = false
	}()
}

// bareAppImage lets an AppImage run where there is no FUSE.
const bareAppImage = "APPIMAGE_EXTRACT_AND_RUN=1"

func findTools(list []probe) map[string][]foundTool {
	out := map[string][]foundTool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, p := range list {
		for _, cmd := range p.commands {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
				c.WaitDelay = time.Second
				c.Env = append(cleanEnviron(), bareAppImage)
				b, err := c.CombinedOutput()
				if err != nil && len(b) == 0 || ctx.Err() != nil {
					return
				}
				re := p.pattern
				if re == nil {
					re = anyVersion
				}
				m := re.FindSubmatch(b)
				if m == nil || !p.answered(err) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				v := string(m[1])
				if !slices.ContainsFunc(out[p.name], func(f foundTool) bool { return f.version == v }) {
					out[p.name] = append(out[p.name], foundTool{v, cmd[:max(1, len(cmd)-1)]})
				}
			}()
		}
	}
	wg.Wait()
	for _, list := range out {
		slices.SortFunc(list, func(a, b foundTool) int { return versionCompare(b.version, a.version) })
	}
	if cards, err := queryNVIDIA(); err == nil && len(cards) > 0 {
		v := ""
		if tool, err := nvidiaSMI(); err == nil {
			if m := regexp.MustCompile(`CUDA (?:UMD )?Version\s*: *(\d+\.\d+)`).FindStringSubmatch(output(8*time.Second, tool)); m != nil {
				v = m[1]
			}
		}
		if v != "" {
			out["cuda"] = []foundTool{{v, nil}}
		}
	}
	return out
}

// report is the inventory for Main; nil until the first look is over.
func (c *toolChest) report() (map[string][]string, int64) {
	c.Lock()
	defer c.Unlock()
	if c.at.IsZero() {
		return nil, 0
	}
	out := map[string][]string{}
	for name, list := range c.found {
		for _, f := range list {
			out[name] = append(out[name], f.version)
		}
	}
	if len(c.found["ffmpeg"]) > 0 && c.codecs == nil && runtime.GOOS != "android" {
		out[mediaPending] = []string{"0"}
	}
	for name, list := range c.codecs {
		out[name] = []string{list[0].version}
	}
	return out, c.at.Unix()
}

func (c *toolChest) noted() map[string]string {
	c.Lock()
	defer c.Unlock()
	return maps.Clone(c.notes)
}

// choose finds an installed version that fits the task's requirements.
func (c *toolChest) choose(j Job, name string) (foundTool, bool) {
	c.Lock()
	defer c.Unlock()
	for _, f := range c.found[name] {
		ok := true
		for _, t := range j.Tools {
			if n, op, v, valid := parseTool(t); valid && n == name && op != "" && !versionFits(f.version, op, v) {
				ok = false
			}
		}
		if ok {
			return f, true
		}
	}
	return foundTool{}, false
}

func (c *toolChest) version(j Job, name string) string {
	f, _ := c.choose(j, name)
	return f.version
}

// pythonFor is the interpreter for a task: the required version, or the
// usual one.
func pythonFor(j Job) string {
	if slices.ContainsFunc(j.Tools, func(t string) bool { n, op, _, _ := parseTool(t); return n == "python" && op != "" }) {
		if f, ok := toolbox.choose(j, "python"); ok {
			if f.command[0] == "py" { // the launcher tells where the version lies
				if p := output(10*time.Second, "py", f.command[1], "-c", "import sys;print(sys.executable)"); p != "" {
					return p
				}
			}
			if p, err := exec.LookPath(f.command[0]); err == nil {
				return p
			}
		}
	}
	return python()
}

// byteMark begins a file in UTF-8 for programs of Windows.
const byteMark = "\ufeff"

// powerShell starts a script with the version the task requires. Code of the
// panel takes the newest one; an uploaded script stays with the PowerShell of
// Windows it was written for. The first is told to speak UTF-8, without
// colours, and not to break long lines.
func powerShell(j Job, file string) []string {
	args := defaultCommand(file)
	asked := slices.ContainsFunc(j.Tools, func(t string) bool { n, op, _, _ := parseTool(t); return n == "powershell" && op != "" })
	if j.Editor != "ps1" && !asked {
		return args
	}
	if f, ok := toolbox.choose(j, "powershell"); ok {
		args[0] = f.command[0]
	} else if _, err := exec.LookPath("pwsh"); err == nil {
		args[0] = "pwsh"
	}
	if j.Editor != "ps1" {
		return args
	}
	return append(args[:len(args)-2], "-Command", "$ProgressPreference='SilentlyContinue';if($PSStyle){$PSStyle.OutputRendering='PlainText'};"+
		"try{[Console]::OutputEncoding=[Console]::InputEncoding=New-Object Text.UTF8Encoding $false}catch{};"+
		"try{$Host.UI.RawUI.BufferSize=New-Object Management.Automation.Host.Size 500,3000}catch{};& '"+
		strings.ReplaceAll(file, "'", "''")+"';if(!$?){exit $LASTEXITCODE}")
}

// scriptError is the line of Node.js or QuickJS that names the error: the
// last one only tells the version or the place.
func scriptError(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if namedError.MatchString(lines[i]) {
			return clip(strings.ToValidUTF8(lines[i], "?"), 500)
		}
	}
	return lastLine(s)
}

var namedError = regexp.MustCompile(`^(Uncaught )?([A-Z][A-Za-z]*)?(Error|Exception)( \[[A-Z_]+\])?(: .|$)`)

// shellError is what a PowerShell script failed with: the last lines of its
// output only point at the place.
func shellError(s string) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(s), "\r", ""), "\n")
	var said []string
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if rest, ok := strings.CutPrefix(l, "|"); ok { // PowerShell 7 ends with the words
			if rest = strings.TrimSpace(rest); strings.Trim(rest, "~ ") == "" {
				break
			}
			said = append(said, rest)
			continue
		}
		if len(said) > 0 {
			break
		}
		if shellPlace.MatchString(l) { // Windows PowerShell says them first
			for i--; i >= 0 && strings.TrimSpace(lines[i]) != ""; i-- {
				if said = append(said, strings.TrimSpace(lines[i])); shellPath.MatchString(lines[i]) {
					said = nil // the place itself, too long for one line
				}
			}
			break
		}
	}
	if len(said) == 0 {
		return lastLine(s)
	}
	slices.Reverse(said)
	return clip(strings.ToValidUTF8(strings.Join(said, " "), "?"), 500)
}

var (
	shellPlace = regexp.MustCompile(`\.ps1:\d+ \S+:\d+$`)
	shellPath  = regexp.MustCompile(`^(?:\S{1,10} )?[A-Za-z]:\\`)
)

// toolPath replaces the name of a tool by where it was found outside PATH.
func toolPath(j Job, name string) string {
	if f, ok := toolbox.choose(j, name); ok && filepath.IsAbs(f.command[0]) {
		return f.command[0]
	}
	return name
}

/* Main: does the device have what a task needs */

// lacksTool names the first requirement a device does not meet. Devices of
// earlier versions do not say what they have. Called with q locked.
func lacksTool(j Job, n Node) string {
	for _, t := range j.Tools {
		if any := strings.Split(t, "|"); len(any) > 1 {
			one := j
			if !slices.ContainsFunc(any, func(x string) bool { one.Tools = []string{x}; return lacksTool(one, n) == "" }) {
				return "нет ни одного из: " + plainTool(strings.Join(any, ", "))
			}
			continue
		}
		name, op, v, ok := parseTool(t)
		if !ok {
			continue
		}
		if n.Tools == nil {
			return "проверка установленных программ ещё не закончена"
		}
		have := n.Tools[name]
		if !slices.ContainsFunc(have, func(x string) bool { return versionFits(x, op, v) }) {
			if len(have) == 0 {
				return "нет " + plainTool(t)
			}
			return "нужен " + plainTool(t) + ", установлен " + strings.Join(have, ", ")
		}
	}
	if need := scriptTool(j); need != "" && n.Tools != nil && len(n.Tools[need]) == 0 {
		switch {
		case need == "powershell" && n.OS == "windows": // its own; older agents do not list it
		case need == "sh" && (n.OS != "windows" || n.Level < freshLevel):
		default:
			return "не установлен " + interpreters[need]
		}
	}
	return ""
}

// interpreters by the names of tools.
var interpreters = map[string]string{"python": "Python", "node": "Node.js", "powershell": "PowerShell", "sh": "sh (входит, например, в Git для Windows)", "go": "Go", "ruby": "Ruby", "php": "PHP"}

// scriptTool is the interpreter a plain script needs without saying so.
func scriptTool(j Job) string {
	if j.Kind != "program" {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(j.Command), " ")
	file := j.File
	if j.Entry != "" {
		file = j.Entry
	}
	switch first {
	case "sh", "ruby", "php", "go":
		return first
	case "python", "python3":
		return "python"
	case "node", "npm", "npx":
		return "node"
	case "powershell", "pwsh":
		return "powershell"
	case "":
		switch strings.ToLower(filepath.Ext(file)) {
		case ".sh":
			return "sh"
		case ".go":
			return "go"
		case ".rb":
			return "ruby"
		case ".php":
			return "php"
		case ".ts":
			return "node"
		case ".py":
			return "python"
		case ".js":
			return "node"
		case ".ps1":
			return "powershell"
		}
	}
	return ""
}
