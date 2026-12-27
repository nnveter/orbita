package main

// HTTP API of the storage for the panel and the CLI, and public links.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type fileView struct {
	ID, Name, Owner, OwnerName string
	Size                       int64
	Chunks, Replicas           int
	// Available is the share of chunks with a copy online; Copies is the
	// smallest number of copies online over all chunks.
	Available float64
	Copies    int
	OnMain    int
	Created   int64
	Deleted   int64 `json:",omitempty"`
	Encrypted bool  `json:",omitempty"`
	Raw       bool  `json:",omitempty"`
	// Shared: the file belongs to another user who shared its folder.
	Shared  bool `json:",omitempty"`
	Version int  `json:",omitempty"` // number of earlier versions
	// Away are the devices with the parts that are out of reach.
	Away []string `json:",omitempty"`
	// Source: the file is read from this connected bucket.
	Source string `json:",omitempty"`
}

type folderView struct {
	Path, Owner string
	Replicas    int  `json:",omitempty"`
	Shared      bool `json:",omitempty"`
	ReadOnly    bool `json:",omitempty"`
}

type grantView struct {
	Grant
	OwnerName, ToName string
}

type shareView struct {
	ID, Label, File, Folder string
	Expires, Created        int64
	Password                bool
	Downloads               int
}

// storageView describes the storage for the panel: totals, folders, shared
// folders and links. The files come in pages (storelist.go). Called with q locked.
func (q *queue) storageView(owner *string) map[string]any {
	folders := []folderView{}
	for _, f := range q.Folders {
		if owner == nil || f.Owner == *owner || q.granted(f.Owner, f.Path, *owner, false) {
			folders = append(folders, folderView{Path: f.Path, Owner: f.Owner, Replicas: f.Replicas, Shared: owner != nil && f.Owner != *owner, ReadOnly: q.readOnly(f.Owner, f.Path)})
		}
	}
	grants := []grantView{}
	for _, g := range q.Grants {
		if owner == nil || g.Owner == *owner || g.To == *owner {
			grants = append(grants, grantView{g, q.tenantName0(g.Owner), q.tenantName0(g.To)})
		}
	}
	shares := []shareView{}
	for _, s := range q.Shares {
		if owner == nil || s.Owner == *owner {
			label := s.Folder
			if f := q.storedFile(s.File); f != nil {
				label = f.Name
			}
			shares = append(shares, shareView{s.ID, label, s.File, s.Folder, s.Expires, s.Created, s.Password != "", s.Downloads})
		}
	}
	me := ""
	if owner != nil {
		me = *owner
	}
	free, used := q.davSpace(me)
	if me != "" {
		free = min(free, max(0, q.storageLimit(me)))
	}
	out := map[string]any{"Free": free, "Used": used, "Totals": q.totals(owner, time.Now()), "Buckets": q.bucketFolders(owner), "Folders": folders, "Grants": grants, "Shares": shares, "MaxCopies": maxCount, "TrashDays": int(q.trashKeep().Hours() / 24), "S3Keys": q.s3Keys(me)}
	if owner == nil {
		stored := q.storedBy()
		perDevice := q.fileStats(time.Now()).perDevice
		devices := []map[string]any{}
		for session, p := range q.nodes {
			if p.Storage {
				lost, lostSize := q.unknownSize(p.Name)
				devices = append(devices, map[string]any{"Unknown": lost, "UnknownMiB": int((lostSize + 1<<20 - 1) >> 20), "Blocked": q.drainBlocked(p.Name), "Full": q.storageFree(session) < 1, "Name": p.Name, "StoredMiB": stored[p.Name], "DiskMiB": q.storageMiB(p.Node), "Shared": q.Shared[p.Name],
					"Site": q.siteOf(p.Name), "Files": perDevice[p.Name], "Machine": q.machineOf(p.Name), "Draining": q.Agents[p.Name].Drain,
					"Maintenance": q.resting(p.Name), "MaintenanceUntil": q.Agents[p.Name].MaintenanceUntil})
			}
		}
		sort.Slice(devices, func(i, j int) bool { return devices[i]["Name"].(string) < devices[j]["Name"].(string) })
		if q.sitesNamed() || q.Settings.SiteSpread > 0 {
			out["Spread"] = q.spreadState(time.Now())
		}
		out["Devices"] = devices
		out["OnMainMiB"] = stored[mainHolder]
		out["Scrub"] = q.scrubState
		r := &q.repair
		out["Repair"] = map[string]int{
			"WaitingForDevice": len(r.unplaced.pos), "Unavailable": len(r.unavailable),
			"Queued": len(r.queued), "Grace": len(r.grace), "Checking": len(q.checking),
		}
		out["S3Targets"] = q.s3TargetViews()
	}
	return out
}

// tenantName0 names a user; the administrator owns files with no owner.
func (q *queue) tenantName0(id string) string {
	if id == "" {
		return "администратор"
	}
	if t := q.tenant(id); t != nil {
		return t.Name
	}
	return id
}

// downloads holds short-lived links, so a browser can stream a large file.
var downloads sync.Map // token -> download

type download struct {
	file, folder string
	// A selection of several files and folders, sent as one archive.
	ids, folders []string
	owner        *string
	log          *logLink // the log of a task
	expires      time.Time
}

// addDownload keeps a link of a selection or a folder. Links of the past go.
func addDownload(d download, now time.Time) string {
	downloads.Range(func(k, v any) bool {
		if now.After(v.(download).expires) {
			downloads.Delete(k)
		}
		return true
	})
	token := rand.Text() + rand.Text()
	downloads.Store(token, d)
	return token
}

// A link to one file carries its ID, time and signature. Any controller of
// the cluster accepts it, so a download outlives a restart or a switch.
func (q *queue) fileToken(id string, expires time.Time) string {
	body := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d %s", expires.Unix(), id))
	return "f." + body + "." + q.signDownload(body)
}

func (q *queue) signDownload(body string) string {
	k := sha256.Sum256(append([]byte("orbita-download:"), q.chunkMaster...))
	m := hmac.New(sha256.New, k[:])
	m.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// findDownload checks a link of either kind.
func (q *queue) findDownload(token string, now time.Time) (download, bool) {
	if rest, ok := strings.CutPrefix(token, "f."); ok {
		body, sign, _ := strings.Cut(rest, ".")
		if !hmac.Equal([]byte(sign), []byte(q.signDownload(body))) {
			return download{}, false
		}
		b, _ := base64.RawURLEncoding.DecodeString(body)
		at, id, _ := strings.Cut(string(b), " ")
		unix, err := strconv.ParseInt(at, 10, 64)
		return download{file: id}, err == nil && id != "" && now.Unix() <= unix
	}
	v, _ := downloads.Load(token)
	d, ok := v.(download)
	return d, ok && !now.After(d.expires)
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// ownerFor picks the owner of a new file at p: the viewer, or the owner of
// a folder shared with the viewer for writing. Called with q locked.
func (q *queue) ownerFor(p string, viewer *string) (string, bool) {
	if viewer == nil {
		return "", true
	}
	for _, g := range q.Grants {
		if g.To == *viewer && g.Write && under(p, g.Path) {
			return g.Owner, true
		}
	}
	return *viewer, true
}

// storageLimit is the room left for files of owner. Called with q locked.
func (q *queue) storageLimit(owner string) int64 {
	if owner == "" {
		return 1 << 62
	}
	t := q.tenant(owner)
	if t == nil {
		return 0
	}
	if t.StorageMiB == Unlimited {
		return 1 << 62
	}
	return int64(t.StorageMiB)<<20 - q.storageUsage(owner)
}

// storageAPI serves /storage/* for the administrator and users.
func (q *queue) storageAPI(w http.ResponseWriter, r *http.Request, admin string) {
	route := strings.TrimPrefix(r.URL.Path, "/storage/")
	if route == "download" && r.Method == "GET" {
		d, ok := q.findDownload(r.URL.Query().Get("token"), time.Now())
		if !ok {
			http.Error(w, "Ссылка недействительна или устарела", http.StatusNotFound)
			return
		}
		if d.log != nil {
			q.serveLogLink(w, r, d.log)
			return
		}
		if d.ids != nil || d.folders != nil {
			q.serveSelectionZip(w, d.ids, d.folders, d.owner)
			return
		}
		if d.file == "" {
			q.serveFolderZip(w, d.folder, d.owner)
			return
		}
		q.Lock()
		f := q.storedFile(d.file)
		var file StoredFile
		if f != nil {
			file = *f
		}
		q.Unlock()
		if f == nil {
			http.NotFound(w, r)
			return
		}
		q.serveStored(w, r, file, r.URL.Query().Get("inline") == "1")
		return
	}
	q.Lock()
	who := q.who(r, admin)
	var owner *string
	if who.tenant != nil {
		id := who.tenant.ID
		owner = &id
	}
	// Devices and buckets that keep data have a permission of their own.
	manage := who.may(permStorageManage)
	cluster := slices.Contains([]string{"unknown-delete", "away-forget", "s3-target-save", "drain", "maintenance", "s3-target-drain", "s3-target-undrain", "s3-target-delete", "scrub", "s3-refresh", "s3-ops"}, route)
	allowed := who.admin || who.tenant != nil && !who.tenant.Suspended && (who.tenant.can(accessStorage) || who.may(permStorageFiles) || cluster && manage)
	// Keys outlive a role, so they always belong to the user in person.
	keyOwner := ""
	if who.actor != nil {
		keyOwner = who.actor.ID
	}
	keys := who.actor == nil || who.actor.can(accessStorage)
	if who.tenant != nil && who.may(permStorageFiles) {
		owner = nil
	}
	q.Unlock()
	if !allowed {
		q.refuse(w, r, admin, "Хранилище недоступно для этого ключа")
		return
	}
	if route == "upload" {
		q.receiveUpload(w, r, owner)
		return
	}
	var a fsRequest
	if r.Method != "POST" || readJSON(r, &a) != nil {
		http.Error(w, "Некорректный запрос", 400)
		return
	}
	if route == "unknown-delete" {
		// Talks to a device: without the lock.
		if !manage {
			writeReply(w, nil, errNoPerm)
			return
		}
		n, size, err := q.dropUnknown(a.Name, time.Now())
		q.Lock()
		left, _ := q.unknownSize(a.Name)
		q.Unlock()
		if err == nil {
			q.record(r, "storage-unknown-delete", a.Name, "", fmt.Sprintf("частей %d", n))
		}
		writeReply(w, map[string]any{"Deleted": n, "Size": size, "Left": left}, err)
		return
	}
	if a.ID != "" && len(a.IDs) == 0 {
		a.IDs = []string{a.ID}
	}
	if route == "s3-target-save" {
		// Checking the bucket goes over the network: without the lock.
		if !manage || a.Target == nil {
			writeReply(w, nil, errNoPerm)
			return
		}
		out, err := q.saveS3Target(*a.Target, time.Now())
		if err == nil {
			q.record(r, "storage-s3-target", a.Target.Name, a.Target.Bucket, a.Target.Endpoint)
		}
		writeReply(w, out, err)
		return
	}
	if route == "s3-refresh" {
		if !manage {
			writeReply(w, nil, errNoPerm)
			return
		}
		done := make(chan error, 1)
		go func() { done <- q.refreshSource(a.Name, time.Now()) }()
		select {
		case err := <-done:
			writeReply(w, true, err)
		case <-time.After(15 * time.Second): // a large bucket: the panel shows the rest
			writeReply(w, false, nil)
		}
		return
	}
	if route == "list" {
		if a.List == nil {
			a.List = &listRequest{}
		}
		out, err := q.listFiles(*a.List, owner)
		writeReply(w, out, err)
		return
	}
	if route == "import" && owner != nil && privateURL(a.Name) {
		writeReply(w, nil, bad("Загрузка с внутренних адресов недоступна пользователям"))
		return
	}
	q.Lock()
	defer q.Unlock()
	now := time.Now()
	fileFor := func(id string) (*StoredFile, error) {
		f := q.storedFile(id)
		if f == nil || !q.visible(*f, owner) {
			return nil, bad("Файл не найден")
		}
		return f, nil
	}
	var out any
	var err error
	switch route {
	case "files": // everything at once, for clients of earlier versions
		view := q.storageView(owner)
		view["Files"] = q.fileViews(owner)
		out = view
	case "fs":
		out, err = q.fsAction(a, owner, now)
		if err == nil {
			q.kickStorage()
			go q.record(r, "storage-"+a.Action, strings.Join(a.IDs, ","), strings.Join(a.Folders, ","), a.To)
		}
	case "file":
		out, err = q.fileDetail(a.Folder+firstID(a.IDs), owner)
	case "preview":
		var f *StoredFile
		if f, err = fileFor(firstID(a.IDs)); err == nil {
			file := *f
			q.Unlock()
			text, binary, e := q.previewText(file, a.Offset)
			q.Lock()
			out, err = map[string]any{"Text": text, "Binary": binary, "Offset": a.Offset, "Size": file.Size}, e
		}
	case "update":
		var f *StoredFile
		if f, err = fileFor(firstID(a.IDs)); err == nil {
			if !q.writable(f.Owner, f.Name, owner) || a.Replicas < 1 || a.Replicas > maxCount {
				err = bad("Копий — от 1")
				break
			}
			db := q.database
			db.Files = slices.Clone(q.Files)
			for i := range db.Files {
				if db.Files[i].ID == f.ID {
					db.Files[i].Replicas = a.Replicas
					if name, ok := cleanStorePath(a.Name); ok && name != "" && name != f.Name {
						if q.liveFile(db.Files, f.Owner, name) >= 0 {
							err = bad("Файл с таким именем уже есть")
							break
						}
						db.Files[i].Name = name
					}
				}
			}
			if err != nil {
				break
			}
			out, err = true, q.save(db)
			q.kickStorage()
		}
	case "link":
		d := download{owner: owner, expires: now.Add(time.Hour)}
		if len(a.IDs)+len(a.Folders) > 1 || len(a.Folders) > 0 {
			for _, id := range a.IDs {
				if _, err = fileFor(id); err != nil {
					break
				}
			}
			for _, p := range a.Folders {
				if _, ok := cleanStorePath(p); !ok {
					err = bad("Некорректная папка")
				}
			}
			if err != nil {
				break
			}
			d.ids, d.folders = slices.Clone(a.IDs), slices.Clone(a.Folders)
			if d.ids == nil {
				d.ids = []string{}
			}
		} else if len(a.IDs) > 0 {
			var f *StoredFile
			if f, err = fileFor(a.IDs[0]); err != nil {
				break
			}
			d.file = f.ID
		} else {
			p, ok := cleanStorePath(a.Folder)
			if !ok {
				err = bad("Некорректная папка")
				break
			}
			d.folder = p
		}
		var token string
		if d.file != "" {
			token = q.fileToken(d.file, d.expires)
		} else {
			token = addDownload(d, now)
		}
		out = map[string]string{"URL": "/storage/download?token=" + token}
	case "delete":
		// Older clients: delete for good, bypassing the trash.
		if _, err = q.fsAction(fsRequest{Action: "delete", IDs: a.IDs}, owner, now); err == nil {
			out, err = q.fsAction(fsRequest{Action: "purge", IDs: a.IDs}, owner, now)
			q.kickStorage()
		}
	case "session":
		out, err = q.startSession(a, owner, now)
	case "session-state":
		i := slices.IndexFunc(q.Uploads, func(s UploadSession) bool { return s.ID == a.Name && (owner == nil || s.Owner == *owner) })
		if i < 0 {
			err = bad("Загрузка не найдена или устарела")
			break
		}
		out = map[string]any{"ID": q.Uploads[i].ID, "Committed": q.Uploads[i].committed(), "Size": q.Uploads[i].Size}
	case "usage":
		out = q.usageView(owner)
	case "code-delete":
		me := ""
		if who.actor != nil {
			me = who.actor.ID
		} else if who.tenant != nil {
			me = who.tenant.ID
		}
		out, err = q.dropCode(a.IDs, a.Action == "all", func(u codeUse) bool {
			if who.admin || u.owner == me && me != "" {
				return true
			}
			perm := permTasksManage
			if u.Kind == "source" || u.Kind == "build" {
				perm = permHostingManage
			}
			return owner == nil && who.may(perm)
		}, now)
		if err == nil {
			go q.record(r, "storage-code-delete", "", "", fmt.Sprintf("записей %d", out.(codeDropped).Deleted))
		}
	case "away-forget":
		if !manage {
			err = errNoPerm
			break
		}
		var n int
		if n, err = q.forgetAway(a.Name); err == nil {
			go q.record(r, "storage-away-forget", a.Name, "", fmt.Sprintf("частей %d", n))
		}
		out = n
	case "uploads-delete":
		out, err = true, q.dropUploads(a.IDs, owner)
	case "session-cancel":
		// The chunks sent so far lose their last reference and are freed.
		db := q.database
		db.Uploads = slices.DeleteFunc(slices.Clone(q.Uploads), func(s UploadSession) bool { return s.ID == a.Name && (owner == nil || s.Owner == *owner) })
		out, err = true, q.save(db)
	case "share-create":
		out, err = q.createShare(a, owner, now)
	case "share-delete":
		db := q.database
		db.Shares = slices.DeleteFunc(slices.Clone(q.Shares), func(s Share) bool { return s.ID == a.Name && (owner == nil || s.Owner == *owner) })
		out, err = true, q.save(db)
	case "grant":
		if who.actor != nil && owner == nil && (a.To == who.actor.ID || strings.EqualFold(a.To, who.actor.Name)) {
			err = bad("Роль уже открывает вам все файлы; личный доступ остался бы и после снятия роли")
			break
		}
		out, err = q.createGrant(a, owner, now)
	case "s3-key-create", "s3-key-delete":
		if !keys {
			err = bad("Ключи S3 доступны учётным записям с собственным хранилищем")
		} else if route == "s3-key-create" {
			out, err = q.createS3Key(keyOwner, a.Name, now)
		} else {
			out, err = q.deleteS3Key(keyOwner, a.Name)
		}
	case "grant-delete":
		db := q.database
		db.Grants = slices.DeleteFunc(slices.Clone(q.Grants), func(g Grant) bool {
			return g.ID == a.Name && (owner == nil || g.Owner == *owner || g.To == *owner)
		})
		out, err = true, q.save(db)
	case "drain":
		if !manage {
			err = errNoPerm
			break
		}
		out, err = q.setDrain(a.Name, a.Replicas != 0)
	case "maintenance":
		// Name: a device or "s3:bucket"; Replicas: hours, 0 without an end;
		// Action "off" ends it.
		if !manage {
			err = errNoPerm
			break
		}
		out, err = q.setMaintenance(a.Name, a.Action != "off", a.Replicas)
	case "s3-target-drain", "s3-target-undrain", "s3-target-delete":
		if !manage {
			err = errNoPerm
			break
		}
		out, err = q.s3TargetAction(a.Name, strings.TrimPrefix(route, "s3-target-"))
	case "s3-ops":
		if !manage {
			err = errNoPerm
			break
		}
		out, err = true, q.settleS3Ops(a.Name, a.Action == "retry")
	case "scrub":
		if !manage {
			err = errNoPerm
			break
		}
		go q.scrub(time.Now(), 1<<30)
		out = true
	case "import":
		out, err = q.importURL(a, owner, now)
	default:
		http.NotFound(w, r)
		return
	}
	writeReply(w, out, err)
}

func firstID(ids []string) string {
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

// startSession opens a resumable upload. Called with q locked.
func (q *queue) startSession(a fsRequest, viewer *string, now time.Time) (any, error) {
	name, ok := cleanStorePath(a.Path)
	if !ok || name == "" || a.Size < 0 {
		return nil, bad("Укажите путь файла без .. и пустых частей")
	}
	owner, _ := q.ownerFor(name, viewer)
	if !q.writable(owner, name, viewer) {
		return nil, bad("Нет доступа к папке")
	}
	if t, ok := q.bucketAt(owner, name); ok {
		// Other files get a free name; a folder in sync needs this one.
		if _, exists := q.keyOf(t, name); exists && !t.Replace && a.sum != "" {
			return nil, errExists(name)
		}
	}
	if a.Size > q.storageLimit(owner) {
		return nil, bad("Превышен лимит хранилища учётной записи")
	}
	replicas := a.Replicas
	if replicas == 0 {
		replicas = q.folderReplicas(owner, name)
	}
	if replicas < 1 || replicas > maxCount {
		return nil, bad("Копий — от 1")
	}
	s := UploadSession{ID: rand.Text(), Name: name, Owner: owner, Size: a.Size, Replicas: replicas, Created: now.Unix(), Sum: a.sum}
	db := q.database
	db.Uploads = append(slices.Clone(q.Uploads), s)
	return map[string]any{"ID": s.ID, "Committed": 0, "Size": s.Size}, q.save(db)
}

// dropSession forgets an unfinished upload; its chunks are freed. Called with
// q locked.
func (q *queue) dropSession(id string) error {
	db := q.database
	db.Uploads = slices.DeleteFunc(slices.Clone(q.Uploads), func(s UploadSession) bool { return s.ID == id })
	return q.save(db)
}

// receiveUpload stores a file: in one request, or in a resumable session
// that continues from the last stored chunk after a break.
func (q *queue) receiveUpload(w http.ResponseWriter, r *http.Request, viewer *string) {
	if r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Time{})
	defer drainBody(r)
	chunkMiB, _ := strconv.Atoi(query.Get("chunk"))
	encrypt := query.Get("encrypt") == "1"
	var f StoredFile
	var session *UploadSession
	q.Lock()
	if id := query.Get("session"); id != "" {
		i := slices.IndexFunc(q.Uploads, func(s UploadSession) bool {
			return s.ID == id && (viewer == nil || s.Owner == *viewer || q.writable(s.Owner, s.Name, viewer))
		})
		if i < 0 {
			q.Unlock()
			writeReply(w, nil, bad("Загрузка не найдена или устарела; начните заново"))
			return
		}
		s := q.Uploads[i]
		session = &s
		offset, _ := strconv.ParseInt(query.Get("offset"), 10, 64)
		if offset != s.committed() {
			q.Unlock()
			writeReply(w, nil, bad(fmt.Sprintf("Продолжите загрузку с байта %d", s.committed())))
			return
		}
		f = StoredFile{ID: s.ID, Name: s.Name, Owner: s.Owner, Replicas: s.Replicas, Created: s.Created, Chunks: slices.Clone(s.Chunks), Sizes: slices.Clone(s.Sizes), Size: s.committed(), Encrypted: encrypt}
		if s.Sum != "" {
			f.sum, f.want = sha256.New(), s.Sum
			if len(s.Hash) > 0 && f.sum.(encoding.BinaryUnmarshaler).UnmarshalBinary(s.Hash) != nil {
				q.Unlock()
				writeReply(w, nil, bad("Загрузка не найдена или устарела; начните заново"))
				return
			}
		}
	} else {
		name, ok := cleanStorePath(query.Get("name"))
		if !ok || name == "" {
			q.Unlock()
			writeReply(w, nil, bad("Укажите путь файла без .. и пустых частей"))
			return
		}
		owner, _ := q.ownerFor(name, viewer)
		if !q.writable(owner, name, viewer) {
			q.Unlock()
			writeReply(w, nil, bad("Нет доступа к папке"))
			return
		}
		replicas, _ := strconv.Atoi(query.Get("replicas"))
		if replicas == 0 {
			replicas = q.folderReplicas(owner, name)
		}
		if replicas < 1 || replicas > maxCount || chunkMiB < 0 || chunkMiB > 4096 {
			q.Unlock()
			writeReply(w, nil, bad("Копий — от 1, кусок до 4096 МиБ"))
			return
		}
		f = StoredFile{ID: rand.Text(), Name: name, Owner: owner, Replicas: replicas, Created: time.Now().Unix(), Encrypted: encrypt}
		if f.want = query.Get("sum"); f.want != "" {
			f.sum = sha256.New()
		}
	}
	limit := q.storageLimit(f.Owner)
	_, bucket := q.bucketAt(f.Owner, f.Name)
	q.Unlock()
	if bucket {
		f.exact = f.want != ""
		out, err := f, error(nil)
		if session != nil {
			if out, err = q.bucketSession(r.Context(), r.Body, *session, f); err == nil {
				q.Lock()
				err = q.dropSession(session.ID)
				q.Unlock()
			}
		} else {
			out, err = q.bucketUpload(r.Context(), r.Body, f, r.ContentLength)
		}
		if err == nil {
			q.record(r, "storage-upload", out.ID, out.Name, fmt.Sprintf("%d МиБ, S3", out.Size>>20))
		}
		if errors.Is(err, errSyncChanged) || errors.Is(err, errAppeared) && session != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeReply(w, out, err)
		return
	}
	if limit <= 0 || r.ContentLength > limit {
		writeReply(w, nil, bad("Превышен лимит хранилища учётной записи"))
		return
	}
	total := r.ContentLength
	if session != nil && session.Size > 0 {
		total = session.Size
	}
	var progress func(StoredFile) error
	if session != nil {
		progress = func(cur StoredFile) error {
			var state []byte
			if cur.sum != nil {
				state, _ = cur.sum.(encoding.BinaryMarshaler).MarshalBinary()
			}
			q.Lock()
			defer q.Unlock()
			db := q.database
			db.Uploads = slices.Clone(q.Uploads)
			for i := range db.Uploads {
				if db.Uploads[i].ID == session.ID {
					db.Uploads[i].Chunks, db.Uploads[i].Sizes, db.Uploads[i].Hash = slices.Clone(cur.Chunks), slices.Clone(cur.Sizes), state
				}
			}
			return q.save(db)
		}
	}
	out, err := q.uploadWith(r.Context(), r.Body, f, chunkSize(total, chunkMiB), limit, progress)
	if err == nil && session != nil {
		// The session ends: the file joins the tree.
		q.Lock()
		db := q.database
		db.Uploads = slices.DeleteFunc(slices.Clone(q.Uploads), func(s UploadSession) bool { return s.ID == session.ID })
		out.ID = rand.Text()
		q.commitFile(&db, out)
		err = q.save(db)
		q.Unlock()
	}
	if errors.Is(err, errSyncChanged) {
		if session != nil { // these chunks are of another version
			q.Lock()
			q.dropSession(session.ID)
			q.Unlock()
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err == nil {
		q.record(r, "storage-upload", out.ID, out.Name, fmt.Sprintf("%d МиБ, частей %d", out.Size>>20, len(out.Chunks)))
		q.kickStorage()
	}
	writeReply(w, out, err)
}

/* Public links and shared folders */

func (q *queue) createShare(a fsRequest, owner *string, now time.Time) (any, error) {
	s := Share{ID: rand.Text(), Created: now.Unix()}
	if owner != nil {
		s.Owner = *owner
	}
	if len(a.IDs) > 0 {
		f := q.storedFile(a.IDs[0])
		if f == nil || !q.manages(f.Owner, f.Name, owner) {
			return nil, bad("Файл не найден")
		}
		s.File = f.ID
	} else {
		p, ok := cleanStorePath(a.Folder)
		if !ok {
			return nil, bad("Некорректная папка")
		}
		s.Folder = p
	}
	if a.Replicas < 0 || a.Replicas > 365 {
		return nil, bad("Срок действия ссылки — до 365 дней; 0 — бессрочно")
	}
	if a.Replicas > 0 {
		s.Expires = now.Add(time.Duration(a.Replicas) * 24 * time.Hour).Unix()
	}
	if a.Name != "" {
		s.Password = secretHash("password:" + a.Name)
	}
	secret := rand.Text() + rand.Text()
	s.Hash = secretHash(secret)
	db := q.database
	db.Shares = append(slices.Clone(q.Shares), s)
	return map[string]string{"URL": "/share/" + secret, "ID": s.ID}, q.save(db)
}

func (q *queue) createGrant(a fsRequest, owner *string, now time.Time) (any, error) {
	p, ok := cleanStorePath(a.Folder)
	if !ok || p == "" {
		return nil, bad("Выберите папку")
	}
	to := ""
	for _, t := range q.Tenants {
		if t.ID == a.To || strings.EqualFold(t.Name, a.To) {
			to = t.ID
		}
	}
	me := ""
	if owner != nil {
		me = *owner
	}
	if to == "" || to == me {
		return nil, bad("Пользователь не найден")
	}
	g := Grant{ID: rand.Text(), Owner: me, Path: p, To: to, Write: a.Replicas == 1, Created: now.Unix()}
	db := q.database
	db.Grants = append(slices.DeleteFunc(slices.Clone(q.Grants), func(x Grant) bool { return x.Owner == me && x.Path == p && x.To == to }), g)
	return g, q.save(db)
}

// sharePage serves /share/{secret}[/...]: a file, or a folder listing with
// downloads, behind an optional password.
func (q *queue) sharePage(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/share/")
	secret, sub, _ := strings.Cut(rest, "/")
	now := time.Now()
	q.Lock()
	s := q.share(secret, now)
	var sh Share
	if s != nil {
		sh = *s
	}
	q.Unlock()
	if s == nil {
		page(w, r, http.StatusNotFound, "Ссылка недействительна", "Ссылка не существует или срок её действия истёк.")
		return
	}
	pass := r.URL.Query().Get("p")
	if sh.Password != "" && secretHash("password:"+pass) != sh.Password {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, phrase(r, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Пароль</title><style>body{font:16px/1.5 system-ui;max-width:28rem;margin:15vh auto;padding:0 20px}input,button{font:inherit;padding:8px 12px}</style><h1>Файл защищён паролем</h1><form><input type="password" name="p" placeholder="Пароль" autofocus> <button>Открыть</button></form>`))
		return
	}
	q.Lock()
	var files []StoredFile
	for _, f := range q.Files {
		if f.live() && (sh.File == f.ID || sh.File == "" && f.Owner == sh.Owner && under(f.Name, sh.Folder)) {
			files = append(files, f)
		}
	}
	q.countShare(sh.ID)
	q.Unlock()
	if sh.File != "" || strings.HasPrefix(sub, "f/") {
		id := strings.TrimPrefix(sub, "f/")
		for _, f := range files {
			if sh.File == f.ID || f.ID == id {
				q.serveStored(w, r, f, r.URL.Query().Get("inline") == "1")
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if sub == "zip" {
		o := sh.Owner
		q.serveFolderZip(w, sh.Folder, &o)
		return
	}
	suffix := ""
	if pass != "" {
		suffix = "?p=" + urlPathEscape(pass)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	io.WriteString(w, phrase(r, fmt.Sprintf(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>%s</title><style>body{font:15px/1.5 system-ui;max-width:48rem;margin:6vh auto;padding:0 20px;color:#15171c}a{color:#3d3bf3}td{padding:6px 12px 6px 0;border-bottom:1px solid #e4e6ea}small{color:#646a76}</style><h1>%s</h1><p><a href="/share/%s/zip%s">Скачать всё одним архивом</a></p><table>`,
		html.EscapeString(shareLabel(sh)), html.EscapeString(shareLabel(sh)), secret, suffix)))
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, f := range files {
		rel := strings.TrimPrefix(strings.TrimPrefix(f.Name, sh.Folder), "/")
		io.WriteString(w, phrase(r, fmt.Sprintf(`<tr><td><a href="/share/%s/f/%s%s">%s</a></td><td><small>%.1f МиБ</small></td></tr>`, secret, f.ID, suffix, html.EscapeString(rel), float64(f.Size)/(1<<20))))
	}
	fmt.Fprint(w, `</table>`)
}

func (q *queue) countShare(id string) {
	db := q.database
	db.Shares = slices.Clone(q.Shares)
	for i := range db.Shares {
		if db.Shares[i].ID == id {
			db.Shares[i].Downloads++
		}
	}
	q.save(db)
}

type chunkView struct {
	Index   int
	Digest  string
	Size    int64
	Devices []chunkCopy
}

type chunkCopy struct {
	Device, Machine string
	Site            string `json:",omitempty"`
	Online          bool
}

type versionView struct {
	ID                  string
	Size                int64
	Created, Superseded int64
}

// fileDetail lists a file's chunks with their copies, its earlier versions
// and its access. Called with q locked.
func (q *queue) fileDetail(id string, owner *string) (any, error) {
	f := q.storedFile(id)
	if f == nil || !q.visible(*f, owner) {
		return nil, bad("Файл не найден")
	}
	online := map[string]bool{}
	for _, p := range q.nodes {
		if p.Storage {
			online[p.Name] = true
		}
	}
	for _, t := range q.chunkBuckets() {
		online[t.holder()] = true
	}
	machines := q.machines()
	label := map[string]string{}
	devices := map[string]int{}
	chunks := make([]chunkView, len(f.Chunks))
	for i, c := range f.Chunks {
		v := chunkView{Index: i + 1, Digest: c, Size: f.Sizes[i]}
		for _, h := range q.Blobs[c].Holders {
			cp := chunkCopy{Device: h, Online: h == mainHolder || online[h]}
			if h == mainHolder {
				cp.Device, cp.Machine = "Main (временно)", "Main"
			} else {
				m := machines[h]
				if m == "" {
					m = q.machineOf(h)
				}
				if label[m] == "" {
					label[m] = fmt.Sprintf("Компьютер %d", len(label)+1)
				}
				cp.Machine, cp.Site = label[m], q.siteOf(h)
				devices[h]++
			}
			v.Devices = append(v.Devices, cp)
		}
		chunks[i] = v
	}
	var perDevice []map[string]any
	for name, n := range devices {
		perDevice = append(perDevice, map[string]any{"Device": name, "Chunks": n, "Online": online[name]})
	}
	sort.Slice(perDevice, func(i, j int) bool { return perDevice[i]["Device"].(string) < perDevice[j]["Device"].(string) })
	var versions []versionView
	for _, x := range q.Files {
		if x.Superseded > 0 && x.Owner == f.Owner && x.Name == f.Name {
			versions = append(versions, versionView{x.ID, x.Size, x.Created, x.Superseded})
		}
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Created > versions[j].Created })
	var fv fileView
	if x := q.storedFile(id); x != nil {
		q.storeStat = nil
		fv = q.fileView(*x, owner, q.fileStats(time.Now()))
	}
	return map[string]any{"File": fv, "Chunks": chunks, "Devices": perDevice, "MaxCopies": maxCount, "Versions": versions,
		"Writable": q.writable(f.Owner, f.Name, owner), "Type": strings.TrimPrefix(path.Ext(f.Name), ".")}, nil
}

var _ = hex.EncodeToString
