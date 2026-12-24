package main

// Packing a project folder for a task. What is not needed for a run and what
// looks like a local secret stays home; .gitignore and .orbitaignore add to
// it. The Python SDK follows the same rules (sdk/orbita.py).

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var packSkip = []string{".git/", ".hg/", ".svn/", "node_modules/", "venv/", ".venv/", "__pycache__/", "*.pyc", ".mypy_cache/", ".pytest_cache/", ".ruff_cache/", ".tox/", ".ipynb_checkpoints/",
	".idea/", ".vscode/", ".vs/", ".DS_Store", "Thumbs.db", ".gitignore", ".orbitaignore"}

// packSecrets may be sent only when .orbitaignore says so: !name.
var packSecrets = []string{".env", ".env.*", "*.env", "!.env.example", "!.env.sample", "!.env.template", "!*.example.env", "*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx",
	"id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*", ".netrc", "_netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials.json", "client_secret*.json", "service-account*.json", ".aws/", ".ssh/", ".kube/", ".gnupg/", ".docker/"}

type packRule struct {
	re        *regexp.Regexp
	keep, dir bool
}

// packRules reads patterns the way .gitignore has them. base is the folder
// of the file with the patterns, "" for the root.
func packRules(base string, lines []string) []packRule {
	var out []packRule
	for _, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		if l == "" || l[0] == '#' {
			continue
		}
		var r packRule
		if r.keep = l[0] == '!'; r.keep {
			l = l[1:]
		}
		if r.dir = strings.HasSuffix(l, "/"); r.dir {
			l = strings.TrimRight(l, "/")
		}
		rooted := strings.Contains(l, "/")
		l = strings.TrimPrefix(l, "/")
		var b strings.Builder
		b.WriteString("^")
		if base != "" {
			b.WriteString(regexp.QuoteMeta(base + "/"))
		}
		if !rooted {
			b.WriteString("(?:.*/)?")
		}
		for i := 0; i < len(l); {
			switch {
			case strings.HasPrefix(l[i:], "**/"):
				b.WriteString("(?:.*/)?")
				i += 3
			case strings.HasPrefix(l[i:], "**"):
				b.WriteString(".*")
				i += 2
			case l[i] == '*':
				b.WriteString("[^/]*")
				i++
			case l[i] == '?':
				b.WriteString("[^/]")
				i++
			default:
				n := 1
				for i+n < len(l) && l[i+n]&0xC0 == 0x80 { // the rest of a letter
					n++
				}
				b.WriteString(regexp.QuoteMeta(l[i : i+n]))
				i += n
			}
		}
		b.WriteString("$")
		if re, err := regexp.Compile(b.String()); err == nil && l != "" {
			r.re = re
			out = append(out, r)
		}
	}
	return out
}

// packed tells whether the last rule about a path leaves it out.
func packed(rules []packRule, name string, dir bool) (out, found bool) {
	for _, r := range rules {
		if (dir || !r.dir) && r.re.MatchString(name) {
			out, found = !r.keep, true
		}
	}
	return
}

// packProject makes the archive of a folder. The same files make the same
// archive, so libraries prepared for it are used again. secrets are the names
// of files left out because they look like secrets.
func packProject(root string) (data []byte, secrets []string, err error) {
	rules := packRules("", packSkip)
	hidden := packRules("", packSecrets)
	var own []packRule
	type item struct {
		name, full string
		mode       fs.FileMode
	}
	var files []item
	total := int64(0)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == "." {
			name = ""
		} else {
			out, _ := packed(rules, name, d.IsDir())
			mine, said := packed(own, name, d.IsDir())
			if said {
				out = mine
			}
			if secret, _ := packed(hidden, name, d.IsDir()); secret && !(said && !mine) {
				secrets, out = append(secrets, name), true
			}
			if out {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() {
			for _, f := range []string{".gitignore", ".orbitaignore"} {
				if b, err := os.ReadFile(filepath.Join(p, f)); err == nil {
					more := packRules(name, strings.Split(string(b), "\n"))
					if f == ".orbitaignore" {
						own = append(own, more...)
					} else {
						rules = append(rules, more...)
					}
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // links could lead out of the project
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if total += info.Size(); total > 1<<30 {
			return bad("Папка проекта больше 1 ГиБ. Исключите лишние файлы через .orbitaignore, а данные загрузите в хранилище")
		}
		files = append(files, item{name, p, info.Mode()})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, secrets, bad("В папке проекта нет файлов для отправки")
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range files {
		b, err := os.ReadFile(f.full)
		if err != nil {
			return nil, nil, err
		}
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)}
		mode := fs.FileMode(0o644)
		if f.mode&0o111 != 0 || path.Ext(f.name) == ".sh" {
			mode = 0o755
		}
		h.SetMode(mode)
		w, err := z.CreateHeader(h)
		if err != nil {
			return nil, nil, err
		}
		w.Write(b)
	}
	if err := z.Close(); err != nil {
		return nil, nil, err
	}
	if buf.Len() > maxCode {
		return nil, secrets, bad(fmt.Sprintf("Архив проекта — %d МиБ, а можно до %d. Исключите лишние файлы через .orbitaignore, а данные загрузите в хранилище", buf.Len()>>20, maxCode>>20))
	}
	return buf.Bytes(), secrets, nil
}
