package main

// The browser extension: an agent for Chromium browsers. Main puts its own
// address and the device's key into the archive, so there is nothing to type.

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

//go:embed extension
var extensionFiles embed.FS

type extensionConfig struct {
	Server, Name, Key string
	// Shared: the key is a shared token, so each browser picks a name.
	Shared   bool
	CPU, MiB int // 0: chosen by the extension
	Version  string
	Level    int
	// Engine is the interpreter of JavaScript with its sum.
	Engine, EngineSum string
}

// serveExtension sends the archive to the holder of the device's key.
func (s *server) serveExtension(w http.ResponseWriter, r *http.Request) {
	q, key, v := s.queue, bearer(r), r.URL.Query()
	c := extensionConfig{Server: v.Get("server"), Name: v.Get("name"), Key: key, Version: version, Level: agentLevel, Engine: engineMark("js"), EngineSum: wasmEngines["js"].Sum}
	c.CPU, _ = strconv.Atoi(v.Get("cpu"))
	c.MiB, _ = strconv.Atoi(v.Get("mib"))
	allowed := false
	if safeName.MatchString(c.Name) && len(key) >= 32 && len(key) <= 256 {
		q.Lock()
		allowed = q.deviceKey(c.Name, key, s.worker)
		c.Shared = q.Keys[c.Name] == ""
		q.Unlock()
	}
	if !allowed {
		http.Error(w, "Нужен ключ устройства", http.StatusUnauthorized)
		return
	}
	u, err := url.Parse(c.Server)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) || c.CPU < 0 || c.MiB < 0 {
		http.Error(w, "Некорректные параметры расширения", http.StatusBadRequest)
		return
	}
	data, err := extensionArchive(c, u, langOf(r))
	if err != nil {
		writeReply(w, nil, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="orbita-browser.zip"`)
	w.Write(data)
}

func extensionArchive(c extensionConfig, u *url.URL, lang string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) error {
		f, err := zw.Create(name)
		if err == nil {
			_, err = f.Write(data)
		}
		return err
	}
	files, err := extensionFiles.ReadDir("extension")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		data, err := fs.ReadFile(extensionFiles, "extension/"+f.Name())
		if err != nil {
			return nil, err
		}
		if ext := path.Ext(f.Name()); ext != ".png" && ext != ".css" {
			data = scriptIn(lang, f.Name(), data)
		}
		if f.Name() == "manifest.json" {
			var m map[string]any
			if err := json.Unmarshal(data, &m); err != nil {
				return nil, err
			}
			// Access to this Main only; patterns do not name the port.
			host := u.Hostname()
			if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
			m["host_permissions"] = []string{u.Scheme + "://" + host + "/*"}
			m["version"] = version
			if data, err = json.MarshalIndent(m, "", "  "); err != nil {
				return nil, err
			}
		}
		if err := add(f.Name(), data); err != nil {
			return nil, err
		}
	}
	if err := add("node.js", scriptIn(lang, "node.js", nodeLike)); err != nil {
		return nil, err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	if err := add("config.json", data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
