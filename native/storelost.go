package main

// Files whose data is out of reach: every device with a copy of some part is
// switched off or had its key revoked. The records stay, and the files work
// again as soon as one of those devices is connected, whatever its name.

import (
	"archive/zip"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
)

// reachable tells whether copies of a holder can be read now. Called with q
// locked.
func (q *queue) reachable(holder string) bool {
	if holder == mainHolder {
		return true
	}
	if strings.HasPrefix(holder, s3HolderPrefix) {
		_, ok := q.s3TargetOf(holder)
		return ok
	}
	for _, p := range q.nodes {
		if p.Name == holder && p.Storage {
			return true
		}
	}
	return false
}

// awayOf lists the devices whose return would bring back missing parts of a
// file; missing tells whether there are any such parts. Called with q locked.
func (q *queue) awayOf(f StoredFile, reachable func(string) bool) (devices []string, missing bool) {
	for _, c := range f.Chunks {
		hs := q.Blobs[c].Holders
		if slices.ContainsFunc(hs, reachable) {
			continue
		}
		missing = true
		for _, h := range hs {
			if !slices.Contains(devices, h) {
				devices = append(devices, h)
			}
		}
	}
	slices.Sort(devices)
	return devices, missing
}

type stakeView struct {
	Files int
	Size  int64
}

// stake counts files that can be read now and could not without the named
// devices. Called with q locked.
func (q *queue) stake(names []string) stakeView {
	var v stakeView
	memo := map[string]bool{}
	now := func(h string) bool {
		on, ok := memo[h]
		if !ok {
			on = q.reachable(h)
			memo[h] = on
		}
		return on
	}
	then := func(h string) bool { return !slices.Contains(names, h) && now(h) }
	for _, f := range q.Files {
		if f.Deleted > 0 || f.Superseded > 0 {
			continue
		}
		if _, lost := q.awayOf(f, then); !lost {
			continue
		}
		if _, already := q.awayOf(f, now); !already {
			v.Files++
			v.Size += f.Size
		}
	}
	return v
}

// revokeStake is the stake of the devices a key or a shared token connects.
// Called with q locked.
func (q *queue) revokeStake(name, token string) stakeView {
	names := []string{name}
	if i := slices.IndexFunc(q.JoinTokens, func(t JoinToken) bool { return t.Name == token }); token != "" && i >= 0 {
		names = q.JoinTokens[i].Devices
	}
	return q.stake(names)
}

const fileAway = "Данные файла сейчас недоступны: устройства, на которых они хранятся, не в сети."

type zipEntry struct {
	name string
	f    StoredFile
}

// writeZip streams files without compression, so it starts at once and needs
// no space on Main. Files out of reach are named in a note inside, and a
// failure on the way breaks the download instead of passing for a whole one.
func (q *queue) writeZip(w http.ResponseWriter, files []zipEntry) {
	zw := zip.NewWriter(w)
	var away []string
	q.Lock()
	files = slices.DeleteFunc(files, func(e zipEntry) bool {
		_, missing := q.awayOf(e.f, q.reachable)
		if missing {
			away = append(away, e.name)
		}
		return missing
	})
	q.Unlock()
	add := func(h *zip.FileHeader, rd io.Reader) {
		out, err := zw.CreateHeader(h)
		if err == nil {
			_, err = io.Copy(out, rd)
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	if len(away) > 0 {
		note := fmt.Sprintf("В архив не вошли файлы, данные которых сейчас недоступны (%d):\r\n\r\n%s\r\n", len(away), strings.Join(away, "\r\n"))
		add(&zip.FileHeader{Name: catalogOf(w).text("НЕ ВОШЛИ В АРХИВ.txt"), Method: zip.Store}, strings.NewReader(catalogOf(w).text(note)))
	}
	for _, e := range files {
		func() {
			rd := q.openFile(e.f)
			defer rd.Close()
			h := &zip.FileHeader{Name: e.name, Method: zip.Store, Modified: e.f.modTime()}
			h.UncompressedSize64 = uint64(e.f.Size)
			add(h, rd)
		}()
	}
	zw.Close()
}

func zipHeaders(w http.ResponseWriter, folder string) {
	name := path.Base(folder)
	if folder == "" {
		name = "storage"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s.zip", urlPathEscape(name)))
}
