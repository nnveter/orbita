package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// panelFile is a file of the panel ready to send.
type panelFile struct {
	mark       string // of the contents
	body, tiny []byte // tiny is compressed, nil when that saves nothing
}

var panelLink = regexp.MustCompile(`(src|href)="(/[\w-]+\.(?:js|css|svg))"`)

// panelFiles are prepared once. Pages name their scripts and styles with a
// mark of the contents, so browsers keep those for good and still get new
// ones with an update of Main.
// Every language has files of its own: a page asks for its scripts with
// ?lang=xx, so that they can be kept as well.
var panelFiles = sync.OnceValue(func() map[string]*panelFile {
	out := map[string]*panelFile{}
	for _, lang := range languages() {
		for path, f := range panelIn(lang) {
			out[lang+path] = f
		}
	}
	return out
})

func panelIn(lang string) map[string]*panelFile {
	out := map[string]*panelFile{}
	add := func(path string, b []byte) {
		sum := sha256.Sum256(b)
		f := &panelFile{mark: hex.EncodeToString(sum[:8]), body: b}
		var z bytes.Buffer
		w, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
		w.Write(b)
		w.Close()
		if z.Len() < len(b)*9/10 {
			f.tiny = z.Bytes()
		}
		out[path] = f
	}
	pages := []string{"/", "/connect"}
	for path := range mimes {
		if path != pages[0] && path != pages[1] {
			add(path, panelBytes(path, lang))
		}
	}
	for _, path := range pages {
		add(path, panelLink.ReplaceAllFunc(panelBytes(path, lang), func(m []byte) []byte {
			name := string(panelLink.FindSubmatch(m)[2])
			if f := out[name]; f != nil {
				return bytes.Replace(m, []byte(name), []byte(name+"?v="+f.mark+"&amp;lang="+lang), 1)
			}
			return m
		}))
	}
	return out
}

func panelBytes(path, lang string) []byte {
	switch path {
	case "/":
		path = "/index.html"
	case "/connect":
		path = "/connect.html"
	}
	if dir := os.Getenv("ORBITA_WEB_DIR"); dir != "" {
		b, _ := os.ReadFile(dir + path)
		return inPanelLang(path, lang, b)
	}
	b, _ := assets.ReadFile("web" + path)
	return inPanelLang(path, lang, b)
}

func takesGzip(r *http.Request) bool {
	for _, x := range strings.Split(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		name, rest, _ := strings.Cut(x, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		k, v, ok := strings.Cut(rest, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
			return true
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return err == nil && q > 0
	}
	return false
}

// servePanel sends the files of the panel. They are the same for everybody
// and hold no secrets: only they may be kept by browsers.
func servePanel(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	mime := mimes[path]
	if mime == "" {
		http.NotFound(w, r)
		return
	}
	lang := r.URL.Query().Get("lang")
	if !slices.Contains(languages(), lang) {
		if lang = langOf(r); lang == sourceLang && r.Header.Get("Accept-Language") == "" {
			lang = clusterLang()
		}
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	if os.Getenv("ORBITA_WEB_DIR") != "" {
		w.Write(panelBytes(path, lang)) // development: edit the panel without rebuilding
		return
	}
	f := panelFiles()[lang+path]
	switch {
	case strings.HasPrefix(mime, "font/"):
		h.Set("Cache-Control", "public, max-age=604800")
	case r.URL.Query().Get("v") == f.mark:
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		h.Set("Cache-Control", "no-cache") // kept, but asked about every time
	}
	body, tag := f.body, `"`+f.mark+`"`
	if f.tiny != nil {
		h.Set("Vary", "Accept-Encoding, Accept-Language, Cookie")
		if takesGzip(r) {
			body, tag = f.tiny, `"`+f.mark+`-gz"`
			h.Set("Content-Encoding", "gzip")
		}
	}
	h.Set("ETag", tag)
	for _, known := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		if strings.TrimPrefix(strings.TrimSpace(known), "W/") == tag {
			h.Del("Content-Encoding")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.Write(body)
}
