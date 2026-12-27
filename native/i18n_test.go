package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var fmtVerb = regexp.MustCompile(`%(\[\d+\])?[-+# 0]*\d*(\.\d+)?[a-zA-Z%]`)

// goTexts collects what Go code can say: string literals, joined with + and
// with verbs of fmt turned into places {0}, {1}.
func goTexts(t *testing.T) map[string]bool {
	out := map[string]bool{}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var text func(e ast.Expr, places *int, format bool) string
	text = func(e ast.Expr, places *int, format bool) string {
		place := func() string { *places++; return "{" + strconv.Itoa(*places-1) + "}" }
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind != gotoken.STRING {
				return place()
			}
			s, _ := strconv.Unquote(x.Value)
			if format {
				s = fmtVerb.ReplaceAllStringFunc(s, func(v string) string {
					if v == "%%" {
						return "%"
					}
					return place()
				})
			}
			return s
		case *ast.BinaryExpr:
			if x.Op == gotoken.ADD {
				return text(x.X, places, format) + text(x.Y, places, format)
			}
		case *ast.ParenExpr:
			return text(x.X, places, format)
		}
		return place()
	}
	add := func(e ast.Expr, format bool) {
		n := 0
		if s := strings.TrimSpace(text(e, &n, format)); hasRussian(s) {
			out[s] = true
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "i18n.go" {
			continue
		}
		tree, err := parser.ParseFile(gotoken.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		formats := map[ast.Expr]bool{}
		var visit func(n ast.Node) bool
		visit = func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				name := ""
				switch fn := x.Fun.(type) {
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				case *ast.Ident:
					name = fn.Name
				}
				if strings.HasSuffix(name, "f") || name == "sys" {
					for _, a := range x.Args {
						formats[a] = true
					}
				}
			case *ast.BinaryExpr:
				if x.Op == gotoken.ADD {
					add(x, formats[x])
					// Texts deeper inside, in calls, are on their own.
					var inner func(e ast.Expr)
					inner = func(e ast.Expr) {
						switch y := e.(type) {
						case *ast.BinaryExpr:
							inner(y.X)
							inner(y.Y)
						case *ast.ParenExpr:
							inner(y.X)
						case *ast.BasicLit:
						default:
							ast.Inspect(y, visit)
						}
					}
					inner(x)
					return false
				}
			case *ast.BasicLit:
				if x.Kind == gotoken.STRING {
					add(x, formats[x])
				}
			}
			return true
		}
		ast.Inspect(tree, visit)
	}
	return out
}

// sourceTexts are all texts a language has to have, by section.
func sourceTexts(t *testing.T) map[string]map[string]bool {
	panel, templates := map[string]bool{}, map[string]bool{}
	note := func(to map[string]bool) texts {
		return func(s string) string { to[s] = true; return "" }
	}
	files, _ := fs.Glob(assets, "web/*")
	for _, f := range files {
		b, err := fs.ReadFile(assets, f)
		if err != nil {
			t.Fatal(err)
		}
		switch path.Ext(f) {
		case ".js":
			if got := translateJS(b, note(panel)); string(got) != string(b) {
				t.Errorf("%s changes without a translation", f)
				os.WriteFile(filepath.Join(os.TempDir(), "changed.js"), got, 0o600)
			}
		case ".css":
			translateCSS(b, note(panel))
		case ".html":
			translateHTML(b, note(panel))
		}
	}
	files, _ = fs.Glob(builtinFiles, "templates/*.yaml")
	for _, f := range files {
		b, err := fs.ReadFile(builtinFiles, f)
		if err != nil {
			t.Fatal(err)
		}
		translateTemplate(b, note(templates))
	}
	scripts, android := map[string]bool{}, map[string]bool{}
	for _, dir := range []string{"installers", "extension", "."} {
		files, _ := filepath.Glob(dir + "/*")
		for _, f := range files {
			if dir == "." && f != "install.sh" || !slices.Contains([]string{".sh", ".ps1", ".cmd", ".js", ".html", ".json"}, path.Ext(f)) {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			translateFile(f, b, note(scripts))
		}
	}
	files, _ = filepath.Glob("android/app/java/org/orbita/agent/*.java")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range javaText.FindAllSubmatch(b, -1) {
			android[string(m[1])] = true
		}
		if rest := scriptComments.ReplaceAll(javaText.ReplaceAll(b, nil), nil); hasRussian(string(rest)) {
			t.Errorf("%s: Russian text outside Texts.t", f)
		}
	}
	return map[string]map[string]bool{"panel": panel, "texts": goTexts(t), "templates": templates, "scripts": scripts, "android": android}
}

var javaText = regexp.MustCompile(`Texts\.t\("([^"]*)"\)`)

func places(s string) []string {
	out := placeMark.FindAllString(s, -1)
	slices.Sort(out)
	return slices.Compact(out)
}

var shellValue = regexp.MustCompile(`\$[\w{(][^\s«»“”@.,:;]*`)

func shellValues(s string) []string {
	out := shellValue.FindAllString(s, -1)
	slices.Sort(out)
	return out
}

// TestTranslations: every language has every text. ORBITA_LANG_UPDATE=xx
// brings lang/xx.json up to date: new texts come empty, unused ones go.
func TestTranslations(t *testing.T) {
	need := sourceTexts(t)
	update := os.Getenv("ORBITA_LANG_UPDATE")
	if update != "" && catalogs()[update] == nil {
		catalogs()[update] = &catalog{Name: update}
	}
	for lang, c := range catalogs() {
		// The wizard for servers runs before there is a Main to translate it.
		src, err := os.ReadFile("install.sh")
		if err != nil {
			t.Fatal(err)
		}
		if to, got := string(scriptIn(lang, "install.sh", src)), "install."+lang+".sh"; lang == update {
			os.WriteFile(got, []byte(to), 0o755)
		} else if b, _ := os.ReadFile(got); strings.ReplaceAll(string(b), "\r\n", "\n") != strings.ReplaceAll(to, "\r\n", "\n") {
			t.Errorf("%s is not made from install.sh: run ORBITA_LANG_UPDATE=%s go test -run TestTranslations .", got, lang)
		}
		have := map[string]map[string]string{"panel": c.Panel, "texts": c.Texts, "templates": c.Templates, "scripts": c.Scripts, "android": c.Android}
		out := map[string]any{"name": c.Name}
		for section, keys := range need {
			fresh := map[string]string{}
			for key := range keys {
				to := have[section][key]
				fresh[key] = to
				switch {
				case lang == update:
				case to == "":
					t.Errorf("lang/%s.json, %s: no translation of %q", lang, section, key)
				case !slices.Equal(places(key), places(to)):
					t.Errorf("lang/%s.json, %s: other values in %q than in %q", lang, section, to, key)
				case section == "scripts" && !slices.Equal(shellValues(key), shellValues(to)):
					t.Errorf("lang/%s.json, %s: other variables in %q than in %q", lang, section, to, key)
				case section == "panel" && !strings.HasPrefix(key, "/") && strings.ContainsAny(to, "<>\"`"):
					t.Errorf("lang/%s.json: markup in %q", lang, to)
				}
			}
			for _, key := range slices.Sorted(maps.Keys(have[section])) {
				if !keys[key] && lang != update {
					t.Errorf("lang/%s.json, %s: %q is not used any more", lang, section, key)
				}
			}
			out[section] = fresh
		}
		if lang == update {
			f, err := os.Create("lang/" + lang + ".json")
			if err != nil {
				t.Fatal(err)
			}
			e := json.NewEncoder(f)
			e.SetEscapeHTML(false)
			e.SetIndent("", " ")
			if err := e.Encode(out); err != nil {
				t.Fatal(err)
			}
			f.Close()
			fmt.Println("lang/"+lang+".json:", len(need["panel"]), len(need["texts"]), len(need["templates"]), len(need["scripts"]), len(need["android"]))
		}
	}
}

// TestTexts: what Main says finds its translation with values inside, and
// what users wrote stays as it is.
func TestTexts(t *testing.T) {
	en := catalogs()["en"]
	for from, want := range map[string]string{
		"Задача не найдена": "Task not found",
		"задача «Готово» завершилась с ошибкой: превышено ограничение времени: 5s": "task “Done” terminated with an error: the time limit has been exceeded: 5s",
		"ошибка: устройство pc-1 не отвечает":                                      "error: device pc-1 does not respond",
		"Копия не создана: диск заполнен, увеличьте его":                           "The backup was not created: the disk is full; increase its size",
		"task.parts: неизвестное поле; есть mode, merge":                           "task.parts: unknown field; available: mode, merge",
		"running: готово 3 из 12, выполняется 4":                                   "running: 3 of 12 completed, 4 running",
		"pi, частей: 128":                   "pi, parts: 128",
		"мой отчёт по продажам":             "мой отчёт по продажам",
		"Traceback (most recent call last)": "Traceback (most recent call last)",
	} {
		if got := en.text(from); got != want {
			t.Errorf("%q: %q, not %q", from, got, want)
		}
	}
	in := `{"Name":"Готово","Error":"Задача не найдена","List":[{"Reason":"видеокарта занята","Name":"Нет"}],"Warnings":["Плагин не найден или недоступен"],"ToolNotes":{"ffmpeg":"нет прав"},"Errors":[{"Text":"нет значений","Path":"Готово"}],"Text":"Готово\\nИмя","x":[{"t":1,"s":"sys","m":"Запуск на устройстве pc"},{"t":2,"s":"out","m":"Готово"}]}`
	in = strings.ReplaceAll(in, `\\n`, `\n`)
	want := `{"Name":"Готово","Error":"Task not found","List":[{"Reason":"the video card is occupied","Name":"Нет"}],"Warnings":["The plugin was not found or is unavailable"],"ToolNotes":{"ffmpeg":"нет прав"},"Errors":[{"Text":"no values","Path":"Готово"}],"Text":"Готово\nИмя","x":[{"t":1,"s":"sys","m":"Execution on device pc"},{"t":2,"s":"out","m":"Готово"}]}`
	if got := string(en.json([]byte(in))); got != want {
		t.Errorf("json:\n%s\n%s", got, want)
	}
	if got := en.text("нет прав на запись в /data"); got != "write permission for /data is lacking" {
		t.Error(got)
	}
}

// TestPanelLanguages: the panel comes in the language of the reader, errors
// follow it, and agents get what the code says.
func TestPanelLanguages(t *testing.T) {
	_, url := newMain(t)
	get := func(method, path string, head ...string) (string, http.Header) {
		r, _ := http.NewRequest(method, url+path, strings.NewReader("{}"))
		for i := 0; i < len(head); i += 2 {
			r.Header.Set(head[i], head[i+1])
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b), resp.Header
	}
	page, _ := get("GET", "/", "Accept-Language", "en-US,en;q=0.9,ru;q=0.5")
	if !strings.Contains(page, `<html lang="en"`) || hasRussian(page) {
		t.Error("the English page has Russian in it")
	}
	for _, m := range panelLinkAny.FindAllStringSubmatch(page, -1) {
		body, head := get("GET", strings.ReplaceAll(m[1], "&amp;", "&"))
		if hasRussian(scriptComments.ReplaceAllString(body, "")) || !strings.Contains(head.Get("Cache-Control"), "immutable") {
			t.Error(m[1], head)
		}
	}
	if page, _ = get("GET", "/", "Accept-Language", "de"); !strings.Contains(page, `<html lang="en"`) {
		t.Error("no English for others")
	}
	if page, _ = get("GET", "/", "Accept-Language", "en", "Cookie", langCookie+"=ru"); !strings.Contains(page, `<html lang="ru"`) {
		t.Error("the choice is not respected")
	}
	for lang, want := range map[string]string{"": "Неверный ключ", "ru": "Неверный ключ", "en": "Invalid key"} {
		if got, _ := get("GET", "/backup", "Accept-Language", lang, "Authorization", "Bearer x"); lang != "" && lang != "ru" && hasRussian(got) || lang == "" && !hasRussian(got) {
			t.Errorf("%q: %q, not like %q", lang, got, want)
		}
	}
}

var (
	panelLinkAny   = regexp.MustCompile(`src="(/[^"]+\.js[^"]*)"`)
	scriptComments = regexp.MustCompile(`(?ms)/\*.*?\*/|^\s*//[^\n]*$`)
)
