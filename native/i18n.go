package main

// Languages. The sources are written in Russian, and the Russian text itself
// is the key of a translation: lang/en.json maps it to English, any other
// lang/xx.json adds a language of its own. Nothing is wrapped in the code:
//
//   - files of the panel are translated once, when they are first asked for,
//     by replacing the text inside string literals and markup;
//   - what Main and agents say stays Russian in the database and between
//     nodes and is translated on its way to the reader, so the same event
//     reads right for people with different languages;
//   - commands print through say, sayf and the log writer below.
//
// TestTranslations fails while a language lacks a text; see CONTRIBUTING.md.

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// sourceLang is the language of the texts in the code.
const sourceLang = "ru"

// fallbackLang is for readers whose language has no translation.
const fallbackLang = "en"

const langCookie = "orbita_lang"

//go:embed lang/*.json
var langFiles embed.FS

// catalog is one lang/xx.json.
type catalog struct {
	// Name is how the language calls itself, for the list in the panel.
	Name string `json:"name"`
	// Panel are texts of web/, Texts those of Go code, Templates those of
	// the built-in templates.
	Panel     map[string]string `json:"panel"`
	Texts     map[string]string `json:"texts"`
	Templates map[string]string `json:"templates"`
	// Scripts are texts of installers and of the browser extension, Android
	// those of the app, which android/main.go puts into it.
	Scripts map[string]string `json:"scripts"`
	Android map[string]string `json:"android"`

	bare     map[string]string // texts without the signs around them
	patterns []textPattern
	mu       sync.Mutex
	known    map[string]string
}

// textPattern is a text with places for values: "Задача {0} не найдена".
type textPattern struct {
	parts  []string // literal text between the places
	slots  []int
	to     string
	weight int
	weak   bool // so little text of its own that values must have none
}

var placeMark = regexp.MustCompile(`\{(\d+)\}`)

func hasRussian(s string) bool {
	// Every letter of the Russian alphabet takes two bytes, D0 or D1 first.
	for i := 0; i < len(s); i++ {
		if s[i] == 0xD0 || s[i] == 0xD1 {
			return true
		}
	}
	return false
}

func russianBytes(s string) (n int) {
	for i := 0; i < len(s); i++ {
		if s[i] == 0xD0 || s[i] == 0xD1 {
			n++
		}
	}
	return n
}

var catalogs = sync.OnceValue(func() map[string]*catalog {
	out := map[string]*catalog{}
	files, _ := langFiles.ReadDir("lang")
	for _, f := range files {
		b, err := langFiles.ReadFile("lang/" + f.Name())
		if err != nil {
			continue
		}
		c := &catalog{known: map[string]string{}, bare: map[string]string{}}
		if err := json.Unmarshal(b, c); err != nil {
			panic("lang/" + f.Name() + ": " + err.Error())
		}
		// Pieces that begin or end with a sign are met without it too.
		for from, to := range c.Texts {
			a, b := strings.Trim(from, ".,;: "), strings.Trim(to, ".,;: ")
			if a != from && a != "" && b != "" {
				c.bare[a] = b
			}
		}
		for _, list := range []map[string]string{c.Texts, c.bare} {
			for from, to := range list {
				if p := newPattern(from, to); p != nil {
					c.patterns = append(c.patterns, *p)
				}
			}
		}
		// The most exact pattern first; the order never depends on the map.
		sort.Slice(c.patterns, func(i, k int) bool {
			a, b := c.patterns[i], c.patterns[k]
			if a.weight != b.weight {
				return a.weight > b.weight
			}
			return strings.Join(a.parts, "\x00") < strings.Join(b.parts, "\x00")
		})
		out[strings.TrimSuffix(f.Name(), ".json")] = c
	}
	return out
})

// newPattern is nil for a text without places.
func newPattern(from, to string) *textPattern {
	at := placeMark.FindAllStringSubmatchIndex(from, -1)
	if at == nil || to == "" {
		return nil
	}
	p := &textPattern{to: to}
	last := 0
	for _, m := range at {
		n, _ := strconv.Atoi(from[m[2]:m[3]])
		p.parts, p.slots = append(p.parts, from[last:m[0]]), append(p.slots, n)
		last = m[1]
	}
	p.parts = append(p.parts, from[last:])
	letters := 0
	for _, x := range p.parts {
		p.weight += len(x)
		for _, r := range x {
			if unicode.Is(unicode.Cyrillic, r) {
				letters++
			}
		}
	}
	p.weak = letters < 5
	return p
}

// languages are those the panel offers: the source one, then the others.
func languages() []string {
	out := []string{sourceLang}
	for name := range catalogs() {
		out = append(out, name)
	}
	slices.Sort(out[1:])
	return out
}

// match returns the values that stand in the places of the pattern.
func (p *textPattern) match(s string) ([]string, bool) {
	rest, ok := strings.CutPrefix(s, p.parts[0])
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(p.slots))
	for i, part := range p.parts[1:] {
		at := 0
		switch {
		case i == len(p.slots)-1:
			if !strings.HasSuffix(rest, part) {
				return nil, false
			}
			at = len(rest) - len(part)
		default:
			if at = strings.Index(rest, part); at < 0 || part == "" {
				return nil, false
			}
		}
		out = append(out, rest[:at])
		rest = rest[at+len(part):]
	}
	return out, true
}

// maxTranslated bounds texts worth looking up: longer ones are files and
// journals of users.
const maxTranslated = 8 << 10

// text translates what Main or an agent said. Texts that are not in the
// catalog, such as names and output of programs, come back as they are.
func (c *catalog) text(s string) string {
	if c == nil || len(s) > maxTranslated || !hasRussian(s) {
		return s
	}
	c.mu.Lock()
	out, ok := c.known[s]
	c.mu.Unlock()
	if ok {
		return out
	}
	out = c.find(s, 0)
	c.mu.Lock()
	if len(c.known) > 20000 {
		clear(c.known)
	}
	c.known[s] = out
	c.mu.Unlock()
	return out
}

func (c *catalog) find(s string, depth int) string {
	if !hasRussian(s) || depth > 12 {
		return s
	}
	core := strings.TrimSpace(s)
	if core != s {
		at := strings.Index(s, core)
		return s[:at] + c.find(core, depth) + s[at+len(core):]
	}
	if to := c.Texts[s]; to != "" {
		return to
	}
	if to := c.bare[s]; to != "" {
		return to
	}
	for i := range c.patterns {
		p := &c.patterns[i]
		values, ok := p.match(s)
		if !ok || p.weak && slices.ContainsFunc(values, hasRussian) {
			continue
		}
		return placeMark.ReplaceAllStringFunc(p.to, func(m string) string {
			n, _ := strconv.Atoi(m[1 : len(m)-1])
			if k := slices.Index(p.slots, n); k >= 0 {
				return c.find(values[k], depth+1)
			}
			return m
		})
	}
	// Several texts put together: lists of mistakes, a cause after a colon.
	// The way to divide that leaves the least untranslated wins.
	best, left := s, russianBytes(s)
	for _, sep := range []string{"\n", ": ", "; ", ". ", ", "} {
		if left == 0 || depth > 5 {
			break
		}
		most := -1
		if sep == ": " {
			most = 2 // what follows may be a list
		}
		if parts := strings.SplitN(s, sep, most); len(parts) > 1 {
			for i := range parts {
				parts[i] = c.find(parts[i], depth+1)
			}
			if out := strings.Join(parts, sep); russianBytes(out) < left {
				best, left = out, russianBytes(out)
			}
		}
	}
	if short, ok := strings.CutSuffix(s, "."); ok && left > 0 && depth <= 5 {
		if out := c.find(short, depth+1) + "."; russianBytes(out) < left {
			best = out
		}
	}
	return best
}

/* Whose language */

// pickLang chooses among the languages there are by a list as browsers send
// it: "de-CH, de;q=0.9, en;q=0.8".
func pickLang(accept string) string {
	best, weight := fallbackLang, 0.0
	for _, x := range strings.Split(accept, ",") {
		name, q, _ := strings.Cut(x, ";")
		name, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(name)), "-")
		w := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(q), "q="); ok {
			w, _ = strconv.ParseFloat(v, 64)
		}
		if w > weight && slices.Contains(languages(), name) {
			best, weight = name, w
		}
	}
	return best
}

// langOf is the language of a request: the one chosen in the panel, else that
// of the browser. A client that names none, such as an agent, gets the texts
// as they are in the code.
func langOf(r *http.Request) string {
	if c, err := r.Cookie(langCookie); err == nil && slices.Contains(languages(), c.Value) {
		return c.Value
	}
	if a := r.Header.Get("Accept-Language"); a != "" && a != "*" {
		return pickLang(a)
	}
	return sourceLang
}

// phrase is a text for the one who made the request.
func phrase(r *http.Request, s string) string { return catalogs()[langOf(r)].text(s) }

// systemLang is the language of commands and of the program's own journal:
// ORBITA_LANG, else that of the system.
var systemLang = sync.OnceValue(func() string {
	for _, name := range []string{"ORBITA_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(name); v != "" {
			v, _, _ = strings.Cut(v, ".")
			return pickLang(strings.ReplaceAll(v, "_", "-"))
		}
	}
	return pickLang(userLanguage())
})

// clusterLang is the language of what Main writes for nobody in particular:
// notifications and names of folders it makes. Without ORBITA_LANG it stays
// as it has always been.
func clusterLang() string {
	if v := os.Getenv("ORBITA_LANG"); v != "" {
		return pickLang(v)
	}
	return sourceLang
}

// own is a name Main gives to a folder or a task itself, in the language of
// the cluster: unlike messages, names are kept and never translated later.
func own(name string) string { return catalogs()[clusterLang()].text(name) }

// inOwnFolder tells whether a file lies in such a folder, whatever language
// the cluster had when the folder was made.
func inOwnFolder(file, name string) bool {
	if under(file, name) {
		return true
	}
	for _, c := range catalogs() {
		if under(file, c.text(name)) {
			return true
		}
	}
	return false
}

// tr is a text in the language of the system, for commands.
func tr(s string) string { return catalogs()[systemLang()].text(s) }

// askLang asks Main to answer a command in the language of its user. Agents
// never do: they pass texts on, and those stay as the code has them.
func askLang(h http.Header) {
	if len(os.Args) > 1 && !slices.Contains([]string{"main", "worker", "gateway"}, os.Args[1]) {
		h.Set("Accept-Language", systemLang())
	}
}

// say, sayf and sayText print for the one who runs a command.
func say(a ...any)            { sayText(fmt.Sprintln(a...)) }
func sayf(f string, a ...any) { sayText(fmt.Sprintf(f, a...)) }
func sayText(s string)        { io.WriteString(os.Stdout, tr(s)) }

// dateLayout is how commands write a time.
func dateLayout() string {
	if systemLang() == sourceLang {
		return "02.01.2006 15:04"
	}
	return "2006-01-02 15:04"
}

// trWriter translates the journal of the program line by line.
type trWriter struct {
	io.Writer
	to *catalog
}

func (t trWriter) Write(b []byte) (int, error) {
	if !hasRussian(string(b)) {
		return t.Writer.Write(b)
	}
	s := string(b)
	head := logHead.FindString(s)
	if _, err := io.WriteString(t.Writer, head+t.to.text(s[len(head):])); err != nil {
		return 0, err
	}
	return len(b), nil
}

var logHead = regexp.MustCompile(`^(\d{4}/\d\d/\d\d )?(\d\d:\d\d:\d\d(\.\d+)? )?`)

/* Answers of Main */

// langWriter translates refusals and knows the language for writeReply.
type langWriter struct {
	http.ResponseWriter
	to      *catalog
	refusal bool
}

func (w *langWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *langWriter) WriteHeader(code int) {
	h := w.Header()
	if code >= 400 && strings.HasPrefix(h.Get("Content-Type"), "text/plain") && h.Get("Content-Encoding") == "" {
		w.refusal = true
		h.Del("Content-Length")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *langWriter) Write(b []byte) (int, error) {
	if !w.refusal || !hasRussian(string(b)) {
		return w.ResponseWriter.Write(b)
	}
	if _, err := io.WriteString(w.ResponseWriter, w.to.text(string(b))); err != nil {
		return 0, err
	}
	return len(b), nil
}

// inLang makes the answers to a request speak its language.
func inLang(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	if c := catalogs()[langOf(r)]; c != nil {
		w = &langWriter{ResponseWriter: w, to: c}
	}
	return w
}

func catalogOf(w http.ResponseWriter) *catalog {
	if l, ok := w.(*langWriter); ok {
		return l.to
	}
	return nil
}

// langOfWriter is the language inLang has set.
func langOfWriter(w http.ResponseWriter) string {
	c := catalogOf(w)
	for name, x := range catalogs() {
		if x == c {
			return name
		}
	}
	return sourceLang
}

// writeJSON is an answer with texts of Main translated.
func writeJSON(w http.ResponseWriter, v any) error {
	c := catalogOf(w)
	if c == nil {
		return json.NewEncoder(w).Encode(v)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(c.json(b), '\n'))
	return err
}

// textFields are the fields of answers that hold texts of Main and agents.
// Names, notes and files of users are in other ones and are never touched.
var textFields = map[string]bool{}

func init() {
	for _, f := range strings.Fields(`Error error LastError ListError TLSError HookError CheckError Problem Manual Reason Why NoMount
		NoUpdate Unknown By Skip Note Keep Message message Detail detail Text text FailedText Warnings warnings Notes notes Impossible Machine Step
		ToolNotes Orders Lack Resources Limits msg Errors Missing Trouble Status`) {
		textFields[f] = true
	}
}

// json translates the values of textFields in a JSON text, those of lists
// and maps under them too. The rest is copied byte by byte.
func (c *catalog) json(b []byte) []byte {
	if c == nil || !hasRussian(string(b)) {
		return b
	}
	type level struct {
		object, text bool // text: it lies right under a field with texts
	}
	var stack []level
	out := make([]byte, 0, len(b)+len(b)/8)
	field, key := false, true // field: the coming value belongs to textFields
	system := false           // a journal line of the agent itself
	name := ""
	top := func() level {
		if len(stack) == 0 {
			return level{}
		}
		return stack[len(stack)-1]
	}
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '{', '[':
			up := top()
			under := field || !up.object && up.text
			// Objects in a list of texts have fields of their own.
			stack = append(stack, level{b[i] == '{', under && (b[i] == '[' || field)})
			key, field = b[i] == '{', false
		case '}', ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			key, field = false, false
		case ',':
			key, field = top().object, false
		case ':':
			key = false
		case '"':
			end := i + 1
			for end < len(b) && b[end] != '"' {
				if b[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(b) {
				return append(out, b[i:]...)
			}
			raw := b[i : end+1]
			i = end
			if key {
				name = string(raw[1 : len(raw)-1])
				field = textFields[name] || name == "m" && system || top().text
				if name == "t" {
					system = false
				}
				out = append(out, raw...)
				continue
			}
			if name == "s" && top().object {
				system = string(raw) == `"sys"`
			}
			if (field || !top().object && top().text) && hasRussian(string(raw)) {
				var s string
				// Several lines of text are a file or a description of a user.
				if json.Unmarshal(raw, &s) == nil && (!strings.EqualFold(name, "text") || !strings.Contains(s, "\n")) {
					if to := c.text(s); to != s {
						raw, _ = json.Marshal(to)
					}
				}
			}
			out = append(out, raw...)
			continue
		}
		out = append(out, b[i])
	}
	return out
}

/* Files of the panel */

// texts gives the translation of one text and may note what it was asked.
type texts func(string) string

// Pieces of markup end a text: tags, attributes and their quotes.
var markup = regexp.MustCompile(`<!--|-->|</?[a-zA-Z][\w-]*|[\w\x{E000}-\x{F8FF}-]+="|["<>]`)

// valueMark stands for the n-th ${…} of a template while its text is translated.
func valueMark(n int) string { return string(rune(0xE000 + n)) }

var valueMarks = regexp.MustCompile(`[\x{E000}-\x{F8FF}]`)

// pieces translates the texts between the matches of cut.
func pieces(s string, cut *regexp.Regexp, to texts) string {
	var out strings.Builder
	piece := func(p string) {
		core := strings.TrimFunc(p, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(".,:;·—…?!", r) })
		if !hasRussian(core) {
			out.WriteString(p)
			return
		}
		at := strings.Index(p, core)
		// Values are numbered as they come: {0}, {1}.
		var marks []string
		key := valueMarks.ReplaceAllStringFunc(core, func(m string) string {
			marks = append(marks, m)
			return "{" + strconv.Itoa(len(marks)-1) + "}"
		})
		done := core
		if t := to(key); t != "" {
			done = placeMark.ReplaceAllStringFunc(t, func(m string) string {
				if n, _ := strconv.Atoi(m[1 : len(m)-1]); n < len(marks) {
					return marks[n]
				}
				return m
			})
		}
		out.WriteString(p[:at] + done + p[at+len(core):])
	}
	last := 0
	for _, m := range cut.FindAllStringIndex(s, -1) {
		piece(s[last:m[0]])
		out.WriteString(s[m[0]:m[1]])
		last = m[1]
	}
	piece(s[last:])
	return out.String()
}

var scripts = regexp.MustCompile(`(?s)(<script[^>]*>)(.*?)</script>`)

func translateHTML(b []byte, to texts) []byte {
	var out strings.Builder
	last := 0
	for _, m := range scripts.FindAllSubmatchIndex(b, -1) {
		out.WriteString(pieces(string(b[last:m[3]]), markup, to))
		out.Write(translateJS(b[m[4]:m[5]], to))
		last = m[5]
	}
	out.WriteString(pieces(string(b[last:]), markup, to))
	return []byte(out.String())
}

// translateJS replaces the texts in string, template and regular expression
// literals of a script and copies the rest.
func translateJS(b []byte, to texts) []byte {
	p := &jsText{s: string(b), to: to}
	p.code(false)
	return []byte(p.out.String())
}

type jsText struct {
	s    string
	i    int
	to   texts
	out  strings.Builder
	last string // the last word or sign, tells division from an expression
}

var wordBefore = map[string]bool{"return": true, "typeof": true, "case": true, "in": true, "of": true, "delete": true, "void": true, "throw": true, "new": true, "else": true, "do": true, "await": true, "yield": true}

// code copies up to the end, or in a template up to the brace that closes ${.
func (p *jsText) code(inner bool) {
	depth := 0
	for p.i < len(p.s) {
		c := p.s[p.i]
		rest := p.s[p.i:]
		switch {
		case strings.HasPrefix(rest, "//"):
			n := strings.IndexByte(rest, '\n')
			if n < 0 {
				n = len(rest)
			}
			p.copy(n)
		case strings.HasPrefix(rest, "/*"):
			n := strings.Index(rest, "*/")
			if n < 0 {
				n = len(rest) - 2
			}
			p.copy(n + 2)
		case c == '\'' || c == '"' || c == '`':
			p.literal(c)
			p.last = "x"
		case c == '/' && p.expression():
			p.regexp()
			p.last = "x"
		case c == ' ' || c == '\n' || c == '\t' || c == '\r':
			p.copy(1)
		case c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80:
			n := 1
			for n < len(rest) && (rest[n] == '_' || rest[n] == '$' || rest[n] >= '0' && rest[n] <= '9' || rest[n] >= 'a' && rest[n] <= 'z' || rest[n] >= 'A' && rest[n] <= 'Z' || rest[n] >= 0x80) {
				n++
			}
			p.last = rest[:n]
			p.copy(n)
		default:
			if c == '{' {
				depth++
			}
			if c == '}' {
				if depth == 0 && inner {
					return
				}
				depth--
			}
			p.last = string(c)
			p.copy(1)
		}
	}
}

func (p *jsText) copy(n int) {
	p.out.WriteString(p.s[p.i : p.i+n])
	p.i += n
}

// expression tells whether a slash here opens a regular expression.
func (p *jsText) expression() bool {
	if p.last == "" || wordBefore[p.last] {
		return true
	}
	r, _ := utf8.DecodeRuneInString(p.last)
	return !(r == ')' || r == ']' || r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r))
}

func (p *jsText) regexp() {
	n, class := 1, false
	for ; p.i+n < len(p.s); n++ {
		c := p.s[p.i+n]
		if c == '\\' {
			n++
		} else if c == '[' {
			class = true
		} else if c == ']' {
			class = false
		} else if c == '/' && !class || c == '\n' {
			break
		}
	}
	whole := p.s[p.i : p.i+n+1]
	if hasRussian(whole) {
		if t := p.to(whole); t != "" {
			p.out.WriteString(t)
			p.i += n + 1
			return
		}
	}
	p.copy(n + 1)
}

// literal reads a string or a template, translates its texts and writes it
// back. The code inside ${…} is translated on its own.
func (p *jsText) literal(quote byte) {
	p.i++
	var text strings.Builder
	var values []string
	for p.i < len(p.s) && p.s[p.i] != quote {
		switch {
		case p.s[p.i] == '\\' && p.i+1 < len(p.s):
			c := p.s[p.i+1]
			if c == '\'' || c == '"' || c == '`' {
				text.WriteByte(c)
			} else {
				// Any other escape stays as it is written.
				text.WriteString(p.s[p.i : p.i+2])
			}
			p.i += 2
		case quote == '`' && strings.HasPrefix(p.s[p.i:], "${"):
			in := &jsText{s: p.s, i: p.i + 2, to: p.to}
			in.code(true)
			values = append(values, "${"+in.out.String()+"}")
			p.i = in.i + 1
			text.WriteString(valueMark(len(values) - 1))
		default:
			text.WriteByte(p.s[p.i])
			p.i++
		}
	}
	p.i++
	done := pieces(text.String(), markup, p.to)
	done = strings.ReplaceAll(done, string(quote), `\`+string(quote))
	done = valueMarks.ReplaceAllStringFunc(done, func(m string) string {
		r, _ := utf8.DecodeRuneInString(m)
		return values[int(r)-0xE000]
	})
	p.out.WriteString(string(quote) + done + string(quote))
}

// languageList is the list of languages for the panel, in letters no
// translation touches.
func languageList() string {
	out := []string{}
	for _, l := range languages() {
		name := "Русский"
		if c := catalogs()[l]; c != nil {
			name = c.Name
		}
		out = append(out, "["+strconv.QuoteToASCII(l)+", "+strconv.QuoteToASCII(name)+"]")
	}
	return "const LANGUAGES = [" + strings.Join(out, ", ") + "]"
}

// Styles name columns by their titles and add words of their own.
var cssText = regexp.MustCompile(`'[^'\n]*[\x{0400}-\x{04FF}][^'\n]*'`)

func translateCSS(b []byte, to texts) []byte {
	return cssText.ReplaceAllFunc(b, func(m []byte) []byte { return []byte("'" + pieces(string(m[1:len(m)-1]), markup, to) + "'") })
}

// Texts of a script end at quotes, comments and line breaks.
var scriptMarks = regexp.MustCompile(`["']|\\n|\n|# |\brem `)

func translateScript(b []byte, to texts) []byte {
	return []byte(pieces(string(b), scriptMarks, to))
}

// translateFile chooses the way by the name.
func translateFile(name string, b []byte, to texts) []byte {
	switch path.Ext(name) {
	case ".js":
		return translateJS(b, to)
	case ".html":
		return translateHTML(b, to)
	}
	return translateScript(b, to)
}

// scriptIn is a script or a file of the extension in a language.
func scriptIn(lang, name string, b []byte) []byte {
	c := catalogs()[lang]
	if c == nil {
		return b
	}
	b = translateFile(name, b, func(s string) string { return c.Scripts[s] })
	if path.Ext(name) == ".html" {
		b = []byte(strings.Replace(string(b), `<html lang="`+sourceLang+`"`, `<html lang="`+lang+`"`, 1))
	}
	return b
}

// inPanelLang translates a file of web/.
func inPanelLang(name, lang string, b []byte) []byte {
	if name == "/theme.js" {
		b = []byte(strings.Replace(string(b), "const LANGUAGES = []", languageList(), 1))
	}
	c := catalogs()[lang]
	if c == nil {
		return b
	}
	to := func(s string) string { return c.Panel[s] }
	switch path.Ext(name) {
	case ".js":
		return translateJS(b, to)
	case ".css":
		return translateCSS(b, to)
	case ".html":
		return []byte(strings.Replace(string(translateHTML(b, to)), `<html lang="`+sourceLang+`"`, `<html lang="`+lang+`"`, 1))
	}
	return b
}

// A template is translated line by line: first what stands in quotes, there
// {…} of Python is a value, then the rest up to keys, comments and, in a line
// like "- {name: x, title: Имя}", up to commas and brackets.
var (
	templateQuoted  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	templateValue   = regexp.MustCompile(`\{[^{}]*\}`)
	templateKey     = regexp.MustCompile(`^\s*(?:- )?[\w.]+: |# `)
	templateFlow    = regexp.MustCompile(`: |, |[{}\[\]]|# `)
	templateNothing = regexp.MustCompile(`"`)
)

func translateTemplate(b []byte, to texts) []byte {
	lines := strings.Split(string(b), "\n")
	for i, l := range lines {
		if !hasRussian(l) {
			continue
		}
		cut := templateKey
		if strings.HasPrefix(strings.TrimSpace(l), "- {") {
			cut = templateFlow
		}
		var out strings.Builder
		last := 0
		for _, m := range templateQuoted.FindAllStringIndex(l, -1) {
			if !hasRussian(l[m[0]:m[1]]) {
				continue
			}
			out.WriteString(pieces(l[last:m[0]], cut, to) + `"`)
			var values []string
			inner := templateValue.ReplaceAllStringFunc(l[m[0]+1:m[1]-1], func(v string) string {
				values = append(values, v)
				return valueMark(len(values) - 1)
			})
			inner = valueMarks.ReplaceAllStringFunc(pieces(inner, templateNothing, to), func(v string) string {
				r, _ := utf8.DecodeRuneInString(v)
				return values[int(r)-0xE000]
			})
			out.WriteString(inner + `"`)
			last = m[1]
		}
		out.WriteString(pieces(l[last:], cut, to))
		lines[i] = out.String()
	}
	return []byte(strings.Join(lines, "\n"))
}
