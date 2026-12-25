package main

// Docker Compose files. Orbita reads a part of the format and turns services
// into its own projects, disks and databases; it never runs the file itself.
// Whatever it does not support is named before anything is published. The
// services get no common network: one that finds another by name needs an
// explicit address instead.

import (
	"fmt"
	"math"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type composeRequest struct {
	Action string // plan or deploy
	Text   string
	Name   string // of the stack
	Device string // for disks and databases
	// Values fill ${VARIABLES}; Env adds or replaces variables of services,
	// Secrets gives them secrets by name.
	Values  map[string]string
	Env     map[string]map[string]string
	Secrets map[string]map[string]string
	// Databases: import these services as managed databases.
	Databases []string
	DiskMiB   int // of every new disk, 1 GiB by default
	Binary    []byte
	Module    string // an archive uploaded before
	Repo      string
	Branch    string
	Token     string
}

type composeIssue struct {
	Line    int `json:",omitempty"`
	Service string
	Field   string
	Text    string
}

type composeService struct {
	Name, Kind  string // kind: project or database
	Project     string // name of the project or database in Orbita
	Image       string `json:",omitempty"`
	Build       string `json:",omitempty"`
	Dockerfile  string `json:",omitempty"`
	Command     string `json:",omitempty"`
	Entry       string `json:",omitempty"`
	Port        int    `json:",omitempty"`
	Worker      bool   `json:",omitempty"`
	Health      string `json:",omitempty"`
	HealthCmd   string `json:",omitempty"`
	CPU         int
	MiB         int
	Replicas    int
	Env         map[string]string `json:",omitempty"`
	Disks       []composeDisk     `json:",omitempty"`
	Secrets     []string          `json:",omitempty"` // variables that need a secret
	After       []string          `json:",omitempty"`
	Engine      string            `json:",omitempty"`
	Version     string            `json:",omitempty"`
	User, DB    string            `json:",omitempty"`
	CanDatabase bool              `json:",omitempty"`
	Notes       []string          `json:",omitempty"`
}

type composeDisk struct{ Name, Disk, Path string }

type composePlan struct {
	Name     string
	Services []composeService
	Errors   []composeIssue
	Notes    []composeIssue
	// Values the file asks for.
	Values []string `json:",omitempty"`
	Device bool     // a device has to be chosen
}

// composeErrors are directives that would need rights of the host, or a
// network between services, with what to do instead.
var composeErrors = map[string]string{
	"network_mode": "сетевые режимы не поддерживаются", "networks": "общая сеть сервисов не создаётся. Удалите networks и укажите адреса явно",
	"links": "связь сервисов по имени не создаётся. Укажите адрес через переменную", "external_links": "связь сервисов по имени не создаётся",
	"privileged": "контейнеры не получают прав хоста", "cap_add": "контейнеры не получают прав хоста", "devices": "устройства хоста не передаются", "pid": "пространство процессов хоста не открывается",
	"ipc": "общая память хоста не открывается", "userns_mode": "не поддерживается", "cgroup_parent": "не поддерживается", "security_opt": "параметры защиты хоста не меняются", "sysctls": "параметры ядра не меняются",
	"volumes_from": "тома другого контейнера не подключаются", "extends": "разверните extends: выполните docker compose config и загрузите результат", "env_file": "файл переменных не читается. Перенесите значения в environment или секреты",
	"extra_hosts": "записи hosts не добавляются", "dns": "не поддерживается", "tmpfs": "не поддерживается", "configs": "файлы конфигурации не создаются. Включите их в образ", "credential_spec": "не поддерживается",
	"runtime": "не поддерживается", "gpus": "видеокарты доступны задачам, а не сервисам", "provider": "не поддерживается", "develop": "не поддерживается", "post_start": "не поддерживается", "pre_stop": "не поддерживается",
	"user": "пользователь задаётся в образе", "working_dir": "рабочая папка задаётся в образе", "read_only": "не поддерживается", "ulimits": "не поддерживается", "init": "не поддерживается", "platform": "не поддерживается",
}

// composeIgnored change nothing here, which the plan says.
var composeIgnored = map[string]string{
	"restart": "Орбита сама перезапускает копии", "container_name": "имя назначает Орбита", "hostname": "не используется", "labels": "не используются", "logging": "журналы собирает Орбита",
	"stop_grace_period": "не используется", "stop_signal": "не используется", "expose": "порт берётся из ports или expose", "pull_policy": "образ обновляется при публикации", "stdin_open": "не используется", "tty": "не используется",
	"depends_on": "порядок публикации сохраняется, но готовность другого сервиса не ожидается", "annotations": "не используются", "attach": "не используется", "profiles": "сервис публикуется всегда",
}

var composeVar = regexp.MustCompile(`\$(?:\$|\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?+])([^}]*))?\}|([A-Za-z_][A-Za-z0-9_]*))`)

// readCompose turns a file into a plan; nothing is created.
func readCompose(a composeRequest) (composePlan, error) {
	p := composePlan{Name: a.Name}
	root, err := parseDoc([]byte(a.Text))
	if err != nil {
		return p, err
	}
	issue := func(n *yaml.Node, service, field, text string) {
		line := 0
		if n != nil {
			line = n.Line
		}
		p.Errors = append(p.Errors, composeIssue{line, service, field, text})
	}
	note := func(n *yaml.Node, service, field, text string) {
		p.Notes = append(p.Notes, composeIssue{n.Line, service, field, text})
	}
	fillVars(root, a.Values, &p, issue)
	if n := child(root, "name"); n != nil && p.Name == "" {
		p.Name = n.Value
	}
	if p.Name == "" {
		p.Name = "stack"
	}
	if p.Name = strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(p.Name), "-"), "-"); len(p.Name) > 14 {
		p.Name = strings.Trim(p.Name[:14], "-")
	}
	named := map[string]bool{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		switch k.Value {
		case "version", "name", "services":
		case "volumes":
			for j := 0; j+1 < len(v.Content); j += 2 {
				named[v.Content[j].Value] = true
				if d := v.Content[j+1]; d.Kind == yaml.MappingNode && len(d.Content) > 0 {
					issue(d, "", "volumes."+v.Content[j].Value, "параметры тома не поддерживаются: Орбита создаёт обычный диск")
				}
			}
		case "secrets":
			for j := 0; j+1 < len(v.Content); j += 2 {
				if child(v.Content[j+1], "file") != nil || child(v.Content[j+1], "environment") != nil {
					note(v.Content[j], "", "secrets."+v.Content[j].Value, "значение не читается из файла: выберите секрет Орбиты")
				}
			}
		case "networks":
			// A file often spells out the network it would get anyway.
			issue(k, "", "networks", "общая сеть сервисов не создаётся, поэтому обращение к сервисам по именам недоступно. Удалите networks и укажите адреса явно")
		default:
			if !strings.HasPrefix(k.Value, "x-") {
				issue(k, "", k.Value, "раздел не поддерживается")
			}
		}
	}
	list := child(root, "services")
	if list == nil || list.Kind != yaml.MappingNode || len(list.Content) == 0 {
		issue(root, "", "services", "в файле нет сервисов")
		return p, nil
	}
	if len(list.Content)/2 > 30 {
		issue(list, "", "services", "сервисов — до 30")
		return p, nil
	}
	var names []string
	for i := 0; i+1 < len(list.Content); i += 2 {
		names = append(names, list.Content[i].Value)
	}
	disks := map[string]string{}
	for i := 0; i+1 < len(list.Content); i += 2 {
		name, n := list.Content[i].Value, list.Content[i+1]
		s := composeService{Name: name, Kind: "project", MiB: 256, Replicas: 1, Env: map[string]string{}}
		s.Project = strings.Trim(p.Name+"-"+strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(name), "-"), "-"), "-")
		if len(s.Project) > 32 {
			s.Project = strings.Trim(s.Project[:32], "-")
		}
		if n.Kind != yaml.MappingNode {
			issue(n, name, "", "ожидается описание сервиса")
			continue
		}
		bad := func(at *yaml.Node, field, text string) { issue(at, name, field, text) }
		for j := 0; j+1 < len(n.Content); j += 2 {
			k, v := n.Content[j], n.Content[j+1]
			if text := composeErrors[k.Value]; text != "" {
				if k.Value == "privileged" && v.Value == "false" || k.Value == "init" || k.Value == "read_only" && v.Value == "false" {
					continue
				}
				bad(k, k.Value, text)
				continue
			}
			switch k.Value {
			case "image":
				s.Image = strings.ToLower(v.Value)
				if !imagePattern.MatchString(s.Image) {
					bad(v, "image", "некорректное имя образа")
				}
			case "build":
				s.Build = v.Value
				if v.Kind == yaml.MappingNode {
					s.Build = "."
					for x := 0; x+1 < len(v.Content); x += 2 {
						switch v.Content[x].Value {
						case "context":
							s.Build = v.Content[x+1].Value
						case "dockerfile":
							s.Dockerfile = v.Content[x+1].Value
						default:
							bad(v.Content[x], "build."+v.Content[x].Value, "при сборке поддерживаются context и dockerfile")
						}
					}
				}
				if s.Build = strings.TrimPrefix(path.Clean(strings.TrimPrefix(s.Build, "./")), "./"); s.Build == "." {
					s.Build = "/"
				}
				if s.Dockerfile == "" {
					s.Dockerfile = "Dockerfile"
				}
				if s.Build != "/" && !relPath(s.Build) || !relPath(s.Dockerfile) {
					bad(v, "build", "папка сборки должна находиться внутри проекта")
				}
				if len(a.Binary) == 0 && a.Module == "" && a.Repo == "" {
					bad(v, "build", "для сборки приложите архив проекта или укажите репозиторий GitHub")
				}
			case "command", "entrypoint":
				text := v.Value
				if v.Kind == yaml.SequenceNode {
					var parts []string
					for _, x := range v.Content {
						if strings.Contains(x.Value, `"`) {
							bad(x, k.Value, "кавычки внутри аргумента не поддерживаются")
						}
						if x.Value == "" || strings.ContainsAny(x.Value, " \t") {
							parts = append(parts, `"`+x.Value+`"`)
						} else {
							parts = append(parts, x.Value)
						}
					}
					text = strings.Join(parts, " ")
				}
				text = strings.ReplaceAll(strings.TrimSpace(text), "\n", " ")
				if k.Value == "command" {
					s.Command = text
				} else if s.Entry = text; strings.ContainsAny(text, " \t") {
					// Docker takes one program; its arguments go first.
					args, err := splitCommand(text)
					if err != nil {
						bad(v, k.Value, err.Error())
						continue
					}
					s.Entry = args[0]
					s.Notes = append(s.Notes, "Аргументы entrypoint перенесены в команду")
					rest := strings.TrimSpace(strings.TrimPrefix(text, args[0]))
					s.Command = strings.TrimSpace(rest + " " + s.Command)
				}
			case "environment":
				if v.Kind == yaml.SequenceNode {
					for _, x := range v.Content {
						key, value, set := strings.Cut(x.Value, "=")
						if s.Env[key] = value; !set {
							s.Secrets = append(s.Secrets, key)
							delete(s.Env, key)
						}
					}
				} else {
					for x := 0; x+1 < len(v.Content); x += 2 {
						if v.Content[x+1].Tag == "!!null" {
							s.Secrets = append(s.Secrets, v.Content[x].Value)
							continue
						}
						s.Env[v.Content[x].Value] = v.Content[x+1].Value
					}
				}
			case "secrets":
				for _, x := range v.Content {
					key := x.Value
					if x.Kind == yaml.MappingNode {
						if src := child(x, "source"); src != nil {
							key = src.Value
						}
					}
					key = strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(key))
					s.Secrets = append(s.Secrets, key)
					note(x, name, "secrets", "секрет передаётся переменной "+key+", а не файлом в /run/secrets")
				}
			case "ports", "expose":
				for _, x := range v.Content {
					target, published := x.Value, ""
					if x.Kind == yaml.MappingNode {
						if t := child(x, "target"); t != nil {
							target = t.Value
						}
						if pub := child(x, "published"); pub != nil {
							published = pub.Value
						}
						if proto := child(x, "protocol"); proto != nil && proto.Value == "udp" {
							target += "/udp"
						}
					} else if i := strings.LastIndex(target, ":"); i >= 0 {
						published, target = target[:i], target[i+1:]
					}
					if strings.HasSuffix(target, "/udp") {
						bad(x, k.Value, "UDP не поддерживается: посетители приходят по HTTP через адрес проекта")
						continue
					}
					port, err := strconv.Atoi(strings.TrimSuffix(target, "/tcp"))
					if err != nil || port < 1 || port > 65535 {
						bad(x, k.Value, "укажите один порт контейнера, например 8080:80")
						continue
					}
					if s.Port != 0 && s.Port != port {
						if k.Value == "ports" {
							bad(x, k.Value, fmt.Sprintf("у сервиса один порт HTTP, уже выбран %d", s.Port))
						}
						continue
					}
					if s.Port = port; published != "" {
						note(x, name, "ports", "порт "+published+" на устройстве не открывается: сервис доступен по адресу проекта")
					}
				}
			case "volumes":
				for _, x := range v.Content {
					src, dest, mode := "", "", ""
					if x.Kind == yaml.MappingNode {
						if t := child(x, "type"); t != nil && t.Value != "volume" {
							bad(x, "volumes", "подключаются только именованные тома: папки устройства сервисам не открываются")
							continue
						}
						if y := child(x, "source"); y != nil {
							src = y.Value
						}
						if y := child(x, "target"); y != nil {
							dest = y.Value
						}
					} else {
						parts := strings.SplitN(x.Value, ":", 3)
						if len(parts) > 1 {
							src, dest = parts[0], parts[1]
						} else {
							dest = parts[0]
						}
						if len(parts) > 2 {
							mode = parts[2]
						}
					}
					switch {
					case strings.ContainsAny(src, `./\~`):
						bad(x, "volumes", "папка устройства «"+src+"» не подключается: у файла Compose нет прав на хост. Включите файлы в образ или используйте именованный том")
					case src == "":
						bad(x, "volumes", "укажите имя тома, иначе его данные не сохраняются")
					case !named[src]:
						bad(x, "volumes", "том «"+src+"» не описан в разделе volumes")
					case !volumePattern.MatchString(dest):
						bad(x, "volumes", "некорректный путь в контейнере")
					case disks[src] != "":
						bad(x, "volumes", "том «"+src+"» уже занят сервисом «"+disks[src]+"»: два сервиса не могут писать на один диск")
					default:
						if mode != "" && mode != "rw" {
							note(x, name, "volumes", "режим "+mode+" не применяется")
						}
						disks[src] = name
						disk := strings.Trim(p.Name+"-"+strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(src), "-"), "-"), "-")
						s.Disks = append(s.Disks, composeDisk{src, disk, dest})
					}
				}
			case "healthcheck":
				if d := child(v, "disable"); d != nil && d.Value == "true" {
					continue
				}
				if t := child(v, "test"); t != nil {
					text := t.Value
					if t.Kind == yaml.SequenceNode && len(t.Content) > 0 {
						var parts []string
						for _, x := range t.Content[1:] {
							parts = append(parts, x.Value)
						}
						text = strings.Join(parts, " ")
						if t.Content[0].Value == "NONE" {
							text = ""
						}
					}
					// A check of the service's own page is what Orbita does.
					if m := regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1)(?::\d+)?(/[^\s"'|]*)?`).FindStringSubmatch(text); m != nil && (strings.Contains(text, "curl") || strings.Contains(text, "wget")) {
						if s.Health = m[1]; s.Health == "" {
							s.Health = "/"
						}
					} else {
						s.HealthCmd = strings.ReplaceAll(text, "\n", " ")
					}
				}
				for _, x := range []string{"interval", "timeout", "retries", "start_period"} {
					if y := child(v, x); y != nil {
						note(y, name, "healthcheck."+x, "сроки проверки задаёт Орбита")
						break
					}
				}
			case "mem_limit":
				s.MiB = composeMiB(v.Value)
				if s.MiB == 0 {
					bad(v, "mem_limit", "память вида 512m или 1g")
				}
			case "cpus":
				s.CPU = composeCPU(v.Value)
			case "scale":
				s.Replicas, _ = strconv.Atoi(v.Value)
			case "deploy":
				for x := 0; x+1 < len(v.Content); x += 2 {
					f, y := v.Content[x], v.Content[x+1]
					switch f.Value {
					case "replicas":
						s.Replicas, _ = strconv.Atoi(y.Value)
					case "resources":
						if m := child(child(y, "limits"), "memory"); m != nil {
							s.MiB = composeMiB(m.Value)
							if s.MiB == 0 {
								bad(m, "deploy.resources.limits.memory", "память вида 512M или 1G")
							}
						}
						if c := child(child(y, "limits"), "cpus"); c != nil {
							s.CPU = composeCPU(c.Value)
						}
						if child(child(y, "reservations"), "devices") != nil {
							bad(y, "deploy.resources.reservations.devices", "видеокарты доступны задачам, а не сервисам")
						}
					case "restart_policy", "update_config", "rollback_config", "labels", "mode", "endpoint_mode", "placement":
						note(f, name, "deploy."+f.Value, "не применяется: этим управляет Орбита")
					default:
						bad(f, "deploy."+f.Value, "не поддерживается")
					}
				}
			default:
				if text := composeIgnored[k.Value]; text != "" {
					if k.Value == "depends_on" {
						for _, x := range v.Content {
							if slices.Contains(names, x.Value) {
								s.After = append(s.After, x.Value)
							}
						}
					}
					note(k, name, k.Value, text)
				} else if !strings.HasPrefix(k.Value, "x-") {
					bad(k, k.Value, "директива не поддерживается")
				}
			}
		}
		if s.Image == "" && s.Build == "" {
			bad(n, "image", "укажите image или build")
		}
		if s.Build != "" && s.Image != "" {
			s.Notes = append(s.Notes, "Образ собирается из исходников, имя image не используется")
			s.Image = ""
		}
		if s.Replicas < 1 || s.Replicas > maxCount {
			bad(n, "deploy.replicas", "копий — от 1")
		}
		if len(s.Disks) > 0 && s.Replicas > 1 {
			bad(n, "volumes", "сервис с томом работает в одной копии: несколько копий писали бы в одни файлы")
		}
		engine, version := composeEngine(s.Image)
		if s.CanDatabase = engine != ""; engine != "" && slices.Contains(a.Databases, name) {
			s.toDatabase(engine, version)
		} else {
			if engine != "" {
				note(n, name, "image", "сервис можно создать управляемой базой "+dbTitles[engine]+": с копиями, сменой пароля и адресом в секрете")
			}
			if s.Port == 0 {
				s.Worker = true
			}
			maps := a.Env[name]
			for k, v := range maps {
				s.Env[k] = v
			}
			for k := range a.Secrets[name] {
				delete(s.Env, k)
			}
		}
		p.Device = p.Device || len(s.Disks) > 0 || s.Kind == "database"
		p.Services = append(p.Services, s)
	}
	// A name of another service inside a value means that they would talk
	// over the network of the file.
	for _, s := range p.Services {
		if s.Kind == "database" {
			continue
		}
		for _, key := range sortedNames(s.Env) {
			for _, other := range names {
				if other != s.Name && mentionsHost(s.Env[key], other, key) {
					issue(child(list, s.Name), s.Name, "environment."+key, "сервис обращается к «"+other+"» по имени, а общей сети между приложениями в Орбите нет. Замените значение явным адресом или секретом с адресом базы")
				}
			}
		}
		for _, other := range names {
			if other != s.Name && mentionsHost(s.Command, other, "") {
				issue(child(list, s.Name), s.Name, "command", "команда обращается к «"+other+"» по имени, а общей сети между приложениями в Орбите нет. Укажите явный адрес")
			}
		}
	}
	// Published in the order of dependencies.
	slices.SortStableFunc(p.Services, func(x, y composeService) int { return p.depth(x.Name, 0) - p.depth(y.Name, 0) })
	return p, nil
}

func (p composePlan) depth(name string, level int) int {
	d := 0
	if level > 30 {
		return d
	}
	for _, s := range p.Services {
		if s.Name == name {
			for _, a := range s.After {
				d = max(d, 1+p.depth(a, level+1))
			}
		}
	}
	return d
}

func sortedNames(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// mentionsHost finds the name of a service used as a host: db:5432, //db/,
// user@db, or a variable whose name says it holds a host.
func mentionsHost(value, host, key string) bool {
	h := regexp.QuoteMeta(host)
	if regexp.MustCompile(`(?:^|//|@|[\s,;=])` + h + `(?::\d+|/)`).MatchString(value) {
		return true
	}
	if regexp.MustCompile(`(?://|@)` + h + `(?:$|[\s,;?])`).MatchString(value) {
		return true
	}
	up := strings.ToUpper(key)
	return value == host && (strings.Contains(up, "HOST") || strings.Contains(up, "ADDR") || strings.Contains(up, "SERVER") || strings.Contains(up, "URL"))
}

func composeMiB(s string) int {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(strings.TrimSuffix(s, "b"), "i")
	mult := 1.0 / (1 << 20)
	for unit, m := range map[string]float64{"k": 1.0 / 1024, "m": 1, "g": 1024} {
		if n, ok := strings.CutSuffix(s, unit); ok {
			s, mult = n, m
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0
	}
	return max(16, int(math.Ceil(f*mult)))
}

// composeCPU: Orbita counts whole processors; less than one is a share of
// what is free.
func composeCPU(s string) int {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return int(math.Ceil(f - 0.999999))
}

// composeEngine recognises official database images.
func composeEngine(image string) (engine, version string) {
	name, tag, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/"), ":")
	engine = map[string]string{"postgres": "postgres", "mysql": "mysql", "redis": "redis"}[name]
	if engine == "" {
		return "", ""
	}
	tag, _, _ = strings.Cut(tag, "-")
	for _, v := range dbVersions[engine] {
		if tag == v || strings.HasPrefix(tag, v+".") {
			return engine, v
		}
	}
	return engine, dbVersions[engine][0]
}

func (s *composeService) toDatabase(engine, version string) {
	s.Kind, s.Engine, s.Version = "database", engine, version
	first := func(keys ...string) string {
		for _, k := range keys {
			if v := s.Env[k]; v != "" {
				return v
			}
		}
		return ""
	}
	switch engine {
	case "postgres":
		s.User, s.DB, s.MiB = first("POSTGRES_USER"), first("POSTGRES_DB"), max(s.MiB, 256)
	case "mysql":
		s.User, s.DB, s.MiB = first("MYSQL_USER"), first("MYSQL_DATABASE"), max(s.MiB, 512)
	}
	s.Notes = append(s.Notes, "Орбита создаёт пароль и сохраняет его вместе с адресом в секрете db-"+s.Project)
	if s.Command != "" {
		s.Notes = append(s.Notes, "Команда из файла не используется")
	}
	s.Env, s.Disks, s.Secrets, s.Command, s.Port, s.HealthCmd, s.Health = nil, nil, nil, "", 0, "", ""
}

// fillVars replaces ${NAME} the way Compose does, from the values given.
func fillVars(n *yaml.Node, values map[string]string, p *composePlan, issue func(*yaml.Node, string, string, string)) {
	if n.Kind == yaml.ScalarNode {
		if !strings.Contains(n.Value, "$") {
			return
		}
		text := composeVar.ReplaceAllStringFunc(n.Value, func(m string) string {
			if m == "$$" {
				return "$"
			}
			x := composeVar.FindStringSubmatch(m)
			name := x[1] + x[4]
			if !slices.Contains(p.Values, name) {
				p.Values = append(p.Values, name)
			}
			v, ok := values[name]
			switch op := x[2]; {
			case strings.HasSuffix(op, "-") && (!ok || op == ":-" && v == ""):
				return x[3]
			case strings.HasSuffix(op, "+"):
				if ok && v != "" {
					return x[3]
				}
				return ""
			case !ok || strings.HasSuffix(op, "?") && v == "":
				issue(n, "", name, "укажите значение переменной "+name)
				return ""
			}
			return v
		})
		if text != n.Value {
			n.Value, n.Tag, n.Style = text, "!!str", yaml.DoubleQuotedStyle
		}
		return
	}
	for i, c := range n.Content {
		if n.Kind != yaml.MappingNode || i%2 == 1 {
			fillVars(c, values, p, issue)
		}
	}
}

// composeAPI plans or publishes a file. It takes the lock where needed.
func (q *queue) composeAPI(r *http.Request, who role, a composeRequest) (any, error) {
	owner := ""
	if who.tenant != nil {
		owner = who.tenant.ID
	}
	p, err := readCompose(a)
	if err != nil {
		return nil, err
	}
	device := func(n string, field, text string) {
		p.Errors = append(p.Errors, composeIssue{0, n, field, text})
	}
	q.Lock()
	for i := range p.Services {
		s := &p.Services[i]
		if s.Kind == "project" && q.projectByName(s.Project) != nil || s.Kind == "database" && slices.ContainsFunc(q.DBs, func(d ManagedDB) bool { return d.Name == s.Project && d.Owner == owner }) {
			device(s.Name, "name", "«"+s.Project+"» уже существует. Укажите другое имя набора")
		}
		for _, d := range s.Disks {
			if slices.ContainsFunc(q.Disks, func(x Disk) bool { return x.Name == d.Disk && x.Owner == owner }) {
				device(s.Name, "volumes", "диск «"+d.Disk+"» уже существует. Укажите другое имя набора")
			}
		}
		for _, key := range s.Secrets {
			ref := a.Secrets[s.Name][key]
			if ref == "" {
				if a.Env[s.Name][key] == "" {
					device(s.Name, "secrets."+key, "выберите секрет или введите значение для "+key)
				}
			} else if q.secretFor(ref, owner) == nil {
				device(s.Name, "secrets."+key, "секрет «"+clipName(ref, 64)+"» не найден")
			}
		}
	}
	if p.Device && a.Device != "" {
		docker := true
		if _, err := q.keepDevice(a.Device, owner, docker); err != nil {
			device("", "device", err.Error())
		}
	}
	q.Unlock()
	if a.Action == "plan" {
		return p, nil
	}
	if p.Device && a.Device == "" {
		device("", "device", "выберите устройство для дисков и баз")
	}
	if len(p.Errors) > 0 {
		return nil, bad("Файл содержит ошибки и не может быть опубликован: " + p.Errors[0].Text)
	}
	if a.DiskMiB == 0 {
		a.DiskMiB = 1024
	}
	type made struct{ Name, Kind, ID string }
	var out []made
	var undo []func()
	fail := func(s composeService, err error) (any, error) {
		for _, f := range slices.Backward(undo) {
			f() // all or nothing
		}
		return nil, fmt.Errorf("%w", bad("Сервис «"+s.Name+"»: "+err.Error()))
	}
	keep := func(k keepRequest) (string, error) {
		q.Lock()
		defer q.Unlock()
		x, err := q.keepAction(who, owner, k, time.Now())
		if err != nil {
			return "", err
		}
		id := x.(map[string]string)["ID"]
		undo = append(undo, func() {
			q.Lock()
			defer q.Unlock()
			q.keepAction(who, owner, keepRequest{Action: "keep-delete", ID: id, Force: true}, time.Now())
		})
		return id, nil
	}
	for _, s := range p.Services {
		if s.Kind == "database" {
			id, err := keep(keepRequest{Action: "db-create", Name: s.Project, Device: a.Device, Engine: s.Engine, Version: s.Version, CPU: s.CPU, MiB: s.MiB, DiskMiB: max(1024, a.DiskMiB), Bind: "bridge", User: s.User, DB: s.DB})
			if err != nil {
				return fail(s, err)
			}
			out = append(out, made{s.Project, "database", id})
			continue
		}
		var mounts []DiskMount
		for _, d := range s.Disks {
			id, err := keep(keepRequest{Action: "disk-create", Name: d.Disk, Device: a.Device, MiB: a.DiskMiB})
			if err != nil {
				return fail(s, err)
			}
			mounts = append(mounts, DiskMount{Disk: id, Path: d.Path})
		}
		secrets := map[string]string{}
		for k, v := range a.Secrets[s.Name] {
			secrets[k] = v
		}
		x := projectRequest{Action: "create", Name: s.Project, Kind: "docker", Health: s.Health, Env: s.Env, Resources: Resources{s.CPU, s.MiB}, Replicas: s.Replicas, Disks: &mounts, Secrets: &secrets, Stack: p.Name,
			Container: Container{Builder: "image", Image: s.Image, Port: s.Port, Cmd: s.Command, Entry: s.Entry, Worker: s.Worker, HealthCmd: s.HealthCmd}}
		if s.Build != "" {
			x.Builder, x.Image, x.Dockerfile, x.Root = "dockerfile", "", s.Dockerfile, strings.Trim(s.Build, "/")
			x.Binary, x.Module, x.Repo, x.Branch, x.Token = a.Binary, a.Module, a.Repo, a.Branch, a.Token
			if x.Repo != "" {
				x.Binary, x.Module = nil, ""
			}
		}
		res, err := q.createProject(r, who, owner, x)
		if err != nil {
			return fail(s, err)
		}
		id := res.(map[string]string)["ID"]
		undo = append(undo, func() { q.changeProject(r, who, owner, projectRequest{Action: "delete", ID: id}) })
		out = append(out, made{s.Project, "project", id})
	}
	return map[string]any{"Name": p.Name, "Made": out}, nil
}
