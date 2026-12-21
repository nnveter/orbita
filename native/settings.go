package main

// Settings of the cluster made in the panel, and a backup of Main's state.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// defaultCopies is the number of copies of stored files unless a folder
// says otherwise. Called with q locked.
func (q *queue) defaultCopies() int {
	if c := q.Settings.Copies; c >= 1 && c <= maxCopies {
		return c
	}
	return defaultReplicas
}

// trashKeep is how long deleted files stay in the trash.
func (q *queue) trashKeep() time.Duration {
	if d := q.Settings.TrashDays; d >= 1 && d <= 365 {
		return time.Duration(d) * 24 * time.Hour
	}
	return trashKeep
}

// settingsView adds what the panel shows next to the settings. Called with
// q locked.
func (q *queue) settingsView() map[string]any {
	return map[string]any{
		"Name": q.Settings.Name, "PublicURL": q.Settings.PublicURL, "Copies": q.defaultCopies(), "TrashDays": int(q.trashKeep().Hours() / 24),
		"SetupDone": q.Settings.SetupDone || len(q.Jobs) > 0 || len(q.Files) > 0 || len(q.Projects) > 0, "Domain": q.domain, "State": q.file,
		"Encrypted": q.StorageKey != "", "MaxCopies": maxCopies,
	}
}

// clusterSettings saves the settings; nil only reads them. Called with q
// locked.
func (q *queue) clusterSettings(s *Settings) (any, error) {
	if s == nil {
		return q.settingsView(), nil
	}
	s.Name = strings.TrimSpace(s.Name)
	s.PublicURL = strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
	if len(s.Name) > 64 || strings.ContainsAny(s.Name, "<>\"'&\x00\n\r") {
		return nil, bad("Название кластера — до 64 символов")
	}
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.Path != "" {
			return nil, bad("Публичный адрес вида https://cluster.example.com")
		}
	}
	if s.Copies < 1 || s.Copies > maxCopies {
		return nil, bad(fmt.Sprintf("Копий по умолчанию — от 1 до %d", maxCopies))
	}
	if s.TrashDays < 1 || s.TrashDays > 365 {
		return nil, bad("Срок хранения в корзине — от 1 до 365 дней")
	}
	db := q.database
	db.Settings = *s
	err := q.save(db)
	q.kickStorage()
	return q.settingsView(), err
}

// serveBackup sends Main's state: tasks, files and where their chunks lie,
// users, settings and the storage key. Without it encrypted data cannot be
// read after Main is lost.
func (q *queue) serveBackup(w http.ResponseWriter) {
	q.Lock()
	data, err := json.MarshalIndent(q.database, "", " ")
	q.Unlock()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=orbita-backup-%s.json", time.Now().Format("2006-01-02")))
	w.Write(data)
}
