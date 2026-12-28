package main

// Settings of the cluster made in the panel, and a backup of Main's state.

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// defaultChunkMiB is the part size of uploads from the settings; 0 chooses
// by the size of the file.
var defaultChunkMiB atomic.Int64

// applySettings puts settings that live outside the state into effect.
// Called when Main starts and after the settings change.
func (q *queue) applySettings() {
	q.domain = q.envDomain
	if q.Settings.Domain != "" {
		q.domain = q.Settings.Domain
	}
	q.logLimit.Store(int64(q.Settings.LogMiB) << 20)
	defaultChunkMiB.Store(int64(q.Settings.ChunkMiB))
	l := q.Settings.Limits.filled()
	currentLimits.Store(&l)
}

func (q *queue) maxVersions() int {
	switch v := q.Settings.Versions; {
	case v < 0:
		return 0
	case v > 0:
		return v
	}
	return maxVersions
}

func (q *queue) sleepAfter() time.Duration {
	if m := q.Settings.SleepMinutes; m > 0 {
		return time.Duration(m) * time.Minute
	}
	return sleepAfter
}

// scrubEvery is the period of integrity checks in minutes, 0 when off.
func (q *queue) scrubEvery() int {
	switch m := q.Settings.ScrubMinutes; {
	case m < 0:
		return 0
	case m > 0:
		return m
	}
	return 10
}

func (q *queue) scrubCopies() int {
	if c := q.Settings.ScrubCopies; c > 0 {
		return c
	}
	return 200
}

// newHistoryDays is the history setting of a new cluster. Existing ones keep
// theirs: an update must not delete anything.
const newHistoryDays = 30

// pruneHistory deletes finished tasks older than the settings allow, once
// an hour. Called with q locked.
func (q *queue) pruneHistory(now time.Time) {
	days := q.Settings.HistoryDays
	if days <= 0 || now.Sub(q.lastPrune) < time.Hour {
		return
	}
	q.lastPrune = now
	limit := now.Add(-time.Duration(days) * 24 * time.Hour).Unix()
	old, kept := map[string]bool{}, q.neededRuns()
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if j.Parent == "" && j.State != "pending" && j.Finished > 0 && j.Finished < limit && !kept[j.ID] {
			old[j.ID] = true
		}
	}
	q.purgeSet(old)
}

// defaultCopies is the number of copies of stored files unless a folder
// says otherwise. Called with q locked.
func (q *queue) defaultCopies() int {
	if c := q.Settings.Copies; c >= 1 && c <= maxCount {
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

// The backend cannot change while Main is running.
func (q *queue) backendName() string {
	if q.pg != nil {
		return "PostgreSQL"
	}
	return "JSON"
}

// settingsView adds what the panel shows next to the settings. Called with
// q locked.
func (q *queue) settingsView() map[string]any {
	return map[string]any{
		"Database": q.backendName(),
		"Name":     q.Settings.Name, "PublicURL": q.Settings.PublicURL, "Copies": q.defaultCopies(), "TrashDays": int(q.trashKeep().Hours() / 24),
		"SetupDone": q.Settings.SetupDone || q.Settings.Onboarded || len(q.Jobs) > 0 || len(q.Files) > 0 || len(q.Projects) > 0, "Domain": q.domain, "State": q.file,
		"Encrypted": q.StorageKey != "", "MaxCopies": maxCount,
		"DomainSetting": q.Settings.Domain, "EnvDomain": q.envDomain, "ChunkMiB": q.Settings.ChunkMiB, "Versions": q.maxVersions(),
		"ScrubMinutes": q.scrubEvery(), "ScrubCopies": q.scrubCopies(), "SleepMinutes": int(q.sleepAfter().Minutes()), "HistoryDays": q.Settings.HistoryDays,
		"SharedKey": q.sharedKey, "Onboarded": q.Settings.Onboarded, "Notify": q.Settings.Notify, "AgentUpdates": !q.Settings.NoAgentUpdates,
		"Backup": map[string]any{"At": q.backups.done, "Bytes": q.backups.bytes, "Error": q.backups.err, "Password": os.Getenv("ORBITA_BACKUP_PASSWORD") != ""},
		"Limits": q.Settings.Limits.filled(), "DefaultLimits": defaultLimits,
		"Raw": q.Settings, "Security": securityView(q.Security),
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
	if utf8.RuneCountInString(s.Name) > 64 || strings.ContainsAny(s.Name, "<>\"'&\x00\n\r") {
		return nil, bad("Название кластера — до 64 символов")
	}
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.Path != "" {
			return nil, bad("Публичный адрес вида https://cluster.example.com")
		}
	}
	if s.Copies < 1 || s.Copies > maxCount {
		return nil, bad("Копий по умолчанию — от 1")
	}
	if s.TrashDays < 1 || s.TrashDays > 365 {
		return nil, bad("Срок хранения в корзине — от 1 до 365 дней")
	}
	s.Domain = strings.ToLower(strings.Trim(strings.TrimSpace(s.Domain), ". "))
	if s.Domain != "" {
		if u, err := url.Parse("https://x." + s.Domain); err != nil || u.Hostname() != "x."+s.Domain || !strings.Contains(s.Domain, ".") {
			return nil, bad("Домен проектов вида apps.example.com")
		}
	}
	switch {
	case s.ChunkMiB != 0 && (s.ChunkMiB < 16 || s.ChunkMiB > 4096):
		return nil, bad("Размер части — от 16 до 4096 МиБ или автоматически")
	case s.Versions < -1 || s.Versions > 100:
		return nil, bad("Версий — до 100")
	case s.ScrubMinutes < -1 || s.ScrubMinutes > 10080:
		return nil, bad("Проверка целостности — не реже раза в неделю")
	case s.ScrubCopies < 0 || s.ScrubCopies > 1000000:
		return nil, bad("Копий за одну проверку — до 1 000 000")
	case s.SleepMinutes < 0 || s.SleepMinutes > 1440:
		return nil, bad("Засыпание проекта — от 1 минуты до суток")
	case s.Peer != "" && s.Peer != "on" && s.Peer != "off":
		return nil, bad("Обмен между устройствами: on, off или пусто")
	case s.SiteSpread < 0 || s.SiteSpread > maxCount:
		return nil, bad("Число площадок не может быть отрицательным")
	case s.LogDays < 0 || s.LogDays > 3650 || s.LogMiB < 0 || s.LogMiB > 1024:
		return nil, bad("Журналы запусков — до 10 лет и до 1024 МиБ на попытку")
	case s.HistoryDays < 0 || s.HistoryDays > 3650:
		return nil, bad("История задач — до 10 лет")
	}
	if err := s.Limits.check(); err != nil {
		return nil, err
	}
	s.Notify = strings.TrimSpace(s.Notify)
	if err := validNotify(s.Notify, true); err != nil {
		return nil, err
	}
	if s.BackupBucket != "" && !slices.ContainsFunc(q.S3Targets, func(t S3Target) bool { return t.ID == s.BackupBucket }) {
		return nil, bad("Бакет для резервных копий не найден")
	}
	s.StaffTwoFactor = q.Settings.StaffTwoFactor // only the owner changes it
	s.Onboarded = s.Onboarded || q.Settings.Onboarded
	db := q.database
	db.Settings = *s
	err := q.save(db)
	q.applySettings()
	q.lastPrune = time.Time{}
	q.spread = nil
	q.repair.audit = repairScan{through: q.catalog.all.last} // the rule for places may have changed
	q.kickStorage()
	return q.settingsView(), err
}

// serveBackup sends Main's state: tasks, files and where their chunks lie,
// users, settings and the storage key. Without it encrypted data cannot be
// read after Main is lost.
func (q *queue) serveBackup(w http.ResponseWriter, r *http.Request) {
	q.Lock()
	data, err := json.MarshalIndent(q.database, "", " ")
	q.Unlock()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	name := "json"
	if p := r.Header.Get("X-Orbita-Backup-Password"); p != "" { // base64: any letters
		b, err := base64.StdEncoding.DecodeString(p)
		if err != nil || len(b) < 12 {
			http.Error(w, "Пароль копии — не короче 12 символов", 400)
			return
		}
		if data, err = sealBackup(data, string(b)); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		name = "backup"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=orbita-backup-%s.%s", time.Now().Format("2006-01-02"), name))
	w.Write(data)
}

// roomFor reports whether n more tasks or parts fit in the queue; finished
// ones do not count, the history setting removes them. Called
// with q locked.
func (q *queue) roomFor(n int) error {
	active := len(q.index().pending)
	if room := limits().Queue; n > room || active > room-n {
		return bad(fmt.Sprintf("В очереди %d ожидающих задач и частей; допускается до %d. Дождитесь выполнения или увеличьте предел в «Настройки → Пределы».", active, room))
	}
	return nil
}

// settingsCLI changes settings of the cluster from the command line; the
// installer uses it. Settings not given stay as they are.
func settingsCLI(args []string) {
	f := flag.NewFlagSet("settings", flag.ExitOnError)
	base := f.String("server", env("CLUSTER_SERVER", "http://127.0.0.1:8080"), "Main origin")
	name := f.String("name", "", "cluster name")
	public := f.String("public-url", "", "public address of Main, e.g. https://cluster.example.com")
	apps := f.String("apps", "", "domain for project addresses, e.g. apps.example.com")
	done := f.Bool("setup-done", false, "mark the first-run wizard as done")
	f.Parse(args)
	key := token("ADMIN")
	var view struct{ Raw Settings }
	if err := call(*base, "action", key, request{Action: "cluster-settings"}, &view); err != nil {
		log.Fatal(err)
	}
	s := view.Raw
	if s.Copies == 0 {
		s.Copies = defaultReplicas
	}
	if s.TrashDays == 0 {
		s.TrashDays = int(trashKeep.Hours() / 24)
	}
	set := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	if set["name"] {
		s.Name = *name
	}
	if set["public-url"] {
		s.PublicURL = *public
	}
	if set["apps"] {
		s.Domain = *apps
	}
	if set["setup-done"] {
		s.SetupDone = *done
	}
	var out any
	if err := call(*base, "action", key, request{Action: "cluster-settings", Settings: &s}, &out); err != nil {
		log.Fatal(err)
	}
	fmt.Println("settings saved")
}
