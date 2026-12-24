package main

// What must outlive a version of an application: disks and managed
// databases. Both live on one device, are copied to the storage on a schedule
// and can be brought back, also on another device. Main keeps the wishes, the
// device does one operation at a time and reports.

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	maxDisks     = 200
	maxDBs       = 100
	backupFolder = "Резервные копии"
)

// BackupPlan copies something to the storage by a schedule.
type BackupPlan struct {
	Cron string `json:",omitempty"`
	Zone string `json:",omitempty"`
	Keep int    `json:",omitempty"` // copies made by the schedule
	// Live copies a disk without stopping the application: faster for its
	// visitors, but files being written may be caught halfway.
	Live bool `json:",omitempty"`
}

type backupCopy struct {
	File, Name string
	Size, At   int64
	Auto       bool   `json:",omitempty"`
	Note       string `json:",omitempty"`
}

// keepOp is what a device is asked to do.
type keepOp struct {
	ID   string
	Kind string // backup, restore, wipe or password
	File string `json:",omitempty"`
	Size int64  `json:",omitempty"`
	Live bool   `json:",omitempty"`
	Auto bool   `json:",omitempty"`
	Note string `json:",omitempty"`
	// MoveTo continues a backup of a disk with a restore on that device.
	MoveTo string `json:",omitempty"`
	Since  int64
	// Password is a new one, sealed on Main and plain on its way.
	Password string `json:",omitempty"`
}

// Kept is the common part of disks and databases.
type Kept struct {
	ID, Name, Owner, Device string
	Created                 int64
	Backup                  BackupPlan   `json:",omitzero"`
	Next                    int64        `json:",omitempty"`
	Copies                  []backupCopy `json:",omitempty"`
	Op                      *keepOp      `json:",omitempty"`
	Error                   string       `json:",omitempty"`
	Deleting                bool         `json:",omitempty"`
}

type Disk struct {
	Kept
	MiB int
}

// DiskMount attaches a disk to a project. Containers see it at Path;
// programs find the folder in DATA_DIR and DISK_NAME.
type DiskMount struct {
	Disk string
	Path string `json:",omitempty"`
}

// diskRef tells an agent about a disk of a copy.
type diskRef struct {
	ID, Name, Path string
	MiB            int
}

// ManagedDB is a database server for projects. It has nothing to do with the
// database of Main itself.
type ManagedDB struct {
	Kept
	Engine, Version string
	CPU, MiB        int
	DiskMiB         int
	// Bind says who can reach it: "device" (programs of this device),
	// "bridge" (also containers of this device), or an address of the device
	// typed by the administrator. Nothing is opened by itself.
	Bind     string
	Port     int
	User, DB string
	Password string // sealed
	Secret   string // ID of the secret with the address
	Stopped  bool   `json:",omitempty"`
	Rev      int
}

// keepState is what the device reported last.
type keepState struct {
	State   string // starting, running, stopped, error
	Error   string `json:",omitempty"`
	UsedMiB int
	Addr    string `json:",omitempty"` // host for the address of a database
	Version string `json:",omitempty"`
	Log     string `json:",omitempty"`
	At      int64
	Working string `json:",omitempty"`
}

var dbVersions = map[string][]string{
	"postgres": {"18", "17", "16", "15", "14"},
	"mysql":    {"8.4", "8.0"},
	"redis":    {"8", "7.4", "7.2"},
}
var dbPorts = map[string]int{"postgres": 5432, "mysql": 3306, "redis": 6379}
var dbTitles = map[string]string{"postgres": "PostgreSQL", "mysql": "MySQL", "redis": "Redis"}
var dbWord = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func (b *BackupPlan) check(now time.Time) (int64, error) {
	if b.Cron = strings.Join(strings.Fields(b.Cron), " "); b.Cron == "" {
		return 0, nil
	}
	if b.Keep == 0 {
		b.Keep = 7
	}
	if b.Keep < 1 || b.Keep > 365 {
		return 0, badAt("Keep", "Хранить копий — от 1 до 365")
	}
	next, err := nextRuns(b.Cron, b.Zone, now, 1)
	if err != nil {
		return 0, err
	}
	return next[0], nil
}

/* Main */

type keepRequest struct {
	Action, ID string
	Name       string
	Device     string
	MiB        int
	Backup     BackupPlan
	File       string // a copy to restore
	Note       string
	Force      bool
	// Databases.
	Engine, Version string
	CPU, DiskMiB    int
	Bind            string
	Port            int
	User, DB        string
	From            string // a copy to fill a new database with
}

// keepDevice checks that a device can hold the thing. Called with q locked.
func (q *queue) keepDevice(name, owner string, docker bool) (presence, error) {
	for _, p := range q.nodes {
		if p.Name != name {
			continue
		}
		switch {
		case !p.Hosting:
			return p, badAt("Device", "На устройстве не разрешён хостинг")
		case owner != "" && !q.Shared[name]:
			return p, badAt("Device", "Устройство закрыто для пользователей")
		case p.Level < 13:
			return p, badAt("Device", "Агент устройства устарел, требуется обновление")
		case docker && !slices.Contains(p.Builders, "image"):
			return p, badAt("Device", "Базе нужен Docker: запустите агент с параметром -allow-docker")
		}
		return p, nil
	}
	return presence{}, badAt("Device", "Выберите устройство в сети")
}

// keepOf finds a disk or a database. Called with q locked.
func keepOf(db *database, id string) (*Kept, string) {
	for i := range db.Disks {
		if db.Disks[i].ID == id {
			return &db.Disks[i].Kept, "disk"
		}
	}
	for i := range db.DBs {
		if db.DBs[i].ID == id {
			return &db.DBs[i].Kept, "db"
		}
	}
	return nil, ""
}

func (q *queue) cloneKept() database {
	db := q.database
	db.Disks, db.DBs = slices.Clone(q.Disks), slices.Clone(q.DBs)
	return db
}

func (q *queue) disk(id string) *Disk {
	i := slices.IndexFunc(q.Disks, func(d Disk) bool { return d.ID == id })
	if i < 0 {
		return nil
	}
	return &q.Disks[i]
}

// userOf finds the project a disk belongs to.
func (q *queue) userOf(disk string) *Project {
	for i := range q.Projects {
		if slices.ContainsFunc(q.Projects[i].Disks, func(m DiskMount) bool { return m.Disk == disk }) {
			return &q.Projects[i]
		}
	}
	return nil
}

// checkDisks validates the disks of a project. Called with q locked.
func (q *queue) checkDisks(p *Project) error {
	if len(p.Disks) == 0 {
		return nil
	}
	if p.Kind == "static" {
		return badAt("Disks", "Для сайта из файлов диск не требуется")
	}
	if len(p.Disks) > 10 {
		return badAt("Disks", "Дисков — до 10")
	}
	if p.Replicas != 1 || p.MaxReplicas > 1 {
		return badAt("Disks", "Проект с диском работает в одной копии: две копии писали бы в одни файлы одновременно")
	}
	if p.Volume != "" {
		return badAt("Disks", "Укажите либо том, либо диски")
	}
	device := ""
	paths := map[string]bool{}
	for _, m := range p.Disks {
		d := q.disk(m.Disk)
		if d == nil || d.Owner != p.Owner || d.Deleting {
			return badAt("Disks", "Диск не найден")
		}
		if u := q.userOf(d.ID); u != nil && u.ID != p.ID {
			return badAt("Disks", "Диск «"+d.Name+"» уже подключён к проекту «"+u.Name+"»")
		}
		if device != "" && d.Device != device {
			return badAt("Disks", "Диски одного проекта должны располагаться на одном устройстве")
		}
		device = d.Device
		if p.Kind == "docker" && (!volumePattern.MatchString(m.Path) || m.Path == "/") {
			return badAt("Disks", "Укажите путь диска внутри контейнера, например /data")
		}
		if paths[m.Path] && p.Kind == "docker" {
			return badAt("Disks", "Два диска подключены в одну папку")
		}
		paths[m.Path] = true
	}
	if p.Rollout.On {
		return badAt("Disks", "Проект с диском публикуется целиком: выключите постепенную публикацию")
	}
	return nil
}

// diskRefs are the disks of a service with the device they lie on.
func (q *queue) diskRefs(db *database, p Project) (refs []diskRef, device string) {
	for _, m := range p.Disks {
		for _, d := range db.Disks {
			if d.ID == m.Disk {
				refs = append(refs, diskRef{d.ID, d.Name, m.Path, d.MiB})
				device = d.Device
			}
		}
	}
	return refs, device
}

// disksBusy: a disk is being restored or moved, so nobody may use it.
func (q *queue) disksBusy(s *Service) bool {
	return slices.ContainsFunc(s.Disks, func(r diskRef) bool {
		d := q.disk(r.ID)
		return d == nil || d.Deleting || d.Op != nil && (d.Op.Kind == "restore" || d.Op.Kind == "wipe")
	})
}

// secretRev changes when a secret of a project does, which restarts it.
func (q *queue) projectSecrets(db *database, p Project) (map[string]string, string) {
	if len(p.Secrets) == 0 {
		return nil, ""
	}
	ids := map[string]string{}
	var rev []string
	for name, id := range p.Secrets {
		for _, s := range db.Secrets {
			if s.ID == id && s.usable(p.Owner) {
				ids[name] = id
				rev = append(rev, fmt.Sprintf("%s=%s.%d", name, id, s.Version))
			}
		}
	}
	sort.Strings(rev)
	return ids, strings.Join(rev, ",")
}

// freeDBPort finds a port no database of the device uses.
func (q *queue) freeDBPort(device string, engine string) int {
	port := 10000 + dbPorts[engine]
	for slices.ContainsFunc(q.DBs, func(d ManagedDB) bool { return d.Device == device && d.Port == port }) {
		port++
	}
	return port
}

func (d ManagedDB) address(host, password string) string {
	u := url.URL{Scheme: map[string]string{"postgres": "postgresql", "mysql": "mysql", "redis": "redis"}[d.Engine], Host: net.JoinHostPort(host, fmt.Sprint(d.Port)), Path: "/" + d.DB, User: url.UserPassword(d.User, password)}
	if d.Engine == "redis" {
		u.User, u.Path = url.UserPassword("", password), "/0"
	}
	return u.String()
}

// setDBSecret stores the address of a database for projects.
func (q *queue) setDBSecret(db *database, d *ManagedDB, host string, now time.Time) {
	value := q.seal.seal(d.address(host, q.seal.open(d.Password)))
	db.Secrets = slices.Clone(db.Secrets)
	for i := range db.Secrets {
		if s := &db.Secrets[i]; s.ID == d.Secret {
			if q.seal.open(s.Value) != q.seal.open(value) {
				s.Value, s.Updated = value, now.Unix()
				s.Version++
			}
			return
		}
	}
	name := "db-" + d.Name
	for slices.ContainsFunc(db.Secrets, func(s Secret) bool { return s.Owner == d.Owner && s.Name == name }) {
		name += "-1"
	}
	s := Secret{ID: rand.Text(), Name: name, Owner: d.Owner, Value: value, Note: "Адрес базы " + d.Name + ", обновляется сам", Version: 1, Created: now.Unix(), Updated: now.Unix()}
	db.Secrets = append(db.Secrets, s)
	d.Secret = s.ID
}

// keepAction changes disks and databases. Called with q locked.
func (q *queue) keepAction(who role, owner string, a keepRequest, now time.Time) (any, error) {
	db := q.cloneKept()
	k, kind := keepOf(&db, a.ID)
	if a.ID != "" && (k == nil || !who.admin && k.Owner != owner) {
		return nil, bad("Диск или база не найдены")
	}
	idle := func() error {
		if k == nil {
			return bad("Диск или база не найдены")
		}
		if k.Deleting {
			return bad("Удаление уже выполняется")
		}
		if k.Op != nil {
			return bad("Дождитесь завершения текущей операции")
		}
		return nil
	}
	online := func() bool {
		for _, p := range q.nodes {
			if k != nil && p.Name == k.Device {
				return true
			}
		}
		return false
	}
	start := func(op keepOp) { op.ID, op.Since = rand.Text(), now.Unix(); k.Op, k.Error = &op, "" }
	copyOf := func(file string) (backupCopy, error) {
		for _, d := range db.Disks {
			for _, c := range d.Copies {
				if c.File == file && d.Owner == owner && kind != "db" {
					return c, nil
				}
			}
		}
		for _, d := range db.DBs {
			for _, c := range d.Copies {
				if c.File == file && d.Owner == owner {
					return c, nil
				}
			}
		}
		return backupCopy{}, badAt("File", "Резервная копия не найдена")
	}
	usable := func(c backupCopy) error {
		if f := q.storedFile(c.File); f == nil || !f.live() {
			return badAt("File", "Файл резервной копии удалён из хранилища")
		}
		return nil
	}
	switch a.Action {
	case "disk-create":
		if !serviceName.MatchString(a.Name) || slices.ContainsFunc(db.Disks, func(d Disk) bool { return d.Name == a.Name && d.Owner == owner }) {
			return nil, badAt("Name", "Имя диска: латинские буквы в нижнем регистре, цифры и дефисы, без повторов")
		}
		if len(db.Disks) >= maxDisks {
			return nil, bad("Слишком много дисков")
		}
		p, err := q.keepDevice(a.Device, owner, false)
		if err != nil {
			return nil, err
		}
		if a.MiB < 16 || a.MiB > 1<<30 {
			return nil, badAt("MiB", "Размер диска — от 16 МиБ")
		}
		if free := p.DiskMiB - q.reservedDisk(p.Session); a.MiB > free {
			return nil, badAt("MiB", "На устройстве свободно "+gibText(max(0, free)))
		}
		d := Disk{Kept: Kept{ID: rand.Text(), Name: a.Name, Owner: owner, Device: a.Device, Created: now.Unix(), Backup: a.Backup}, MiB: a.MiB}
		if d.Next, err = d.Backup.check(now); err != nil {
			return nil, err
		}
		db.Disks = append(db.Disks, d)
		if err := q.checkKeepQuota(owner, &db); err != nil {
			return nil, err
		}
		return map[string]string{"ID": d.ID}, q.save(db)
	case "disk-resize":
		if err := idle(); err != nil {
			return nil, err
		}
		for i := range db.Disks {
			if d := &db.Disks[i]; d.ID == a.ID {
				if used := q.keepStates[d.ID].UsedMiB; a.MiB < 16 || a.MiB < used {
					return nil, badAt("MiB", "На диске уже занято "+gibText(used))
				}
				for s, p := range q.nodes {
					if p.Name == d.Device && a.MiB-d.MiB > p.DiskMiB-q.reservedDisk(s) {
						return nil, badAt("MiB", "На устройстве не хватает места")
					}
				}
				d.MiB = a.MiB
			}
		}
		if err := q.checkKeepQuota(k.Owner, &db); err != nil {
			return nil, err
		}
		q.syncServices(&db, now)
	case "disk-move":
		if err := idle(); err != nil {
			return nil, err
		}
		if a.Device == k.Device {
			return nil, badAt("Device", "Диск уже на этом устройстве")
		}
		if _, err := q.keepDevice(a.Device, k.Owner, false); err != nil {
			return nil, err
		}
		if u := q.userOf(k.ID); u != nil && len(u.Disks) > 1 {
			return nil, bad("У проекта несколько дисков, они должны располагаться на одном устройстве. Переносите их по одному, отключив от проекта")
		}
		if !online() {
			// The files are out of reach; only the last copy can be used, and
			// what changed after it is lost. That needs a word.
			if len(k.Copies) == 0 {
				return nil, bad("Устройство " + k.Device + " не в сети, а резервные копии отсутствуют, поэтому перенос невозможен. Подключите устройство")
			}
			last := k.Copies[len(k.Copies)-1]
			if !a.Force {
				return nil, bad("Устройство " + k.Device + " не в сети. Можно восстановить диск из копии от " + time.Unix(last.At, 0).Format("02.01.2006 15:04") + "; более поздние изменения будут потеряны. Подтвердите перенос")
			}
			if err := usable(last); err != nil {
				return nil, err
			}
			k.Device = a.Device
			start(keepOp{Kind: "restore", File: last.File, Size: last.Size, Note: "перенос с недоступного устройства"})
			q.syncServices(&db, now)
			break
		}
		start(keepOp{Kind: "backup", MoveTo: a.Device, Note: "перенос на " + a.Device})
	case "keep-backup":
		if err := idle(); err != nil {
			return nil, err
		}
		start(keepOp{Kind: "backup", Live: k.Backup.Live, Note: clipName(a.Note, 200)})
	case "keep-restore":
		if err := idle(); err != nil {
			return nil, err
		}
		c, err := copyOf(a.File)
		if err == nil {
			err = usable(c)
		}
		if err != nil {
			return nil, err
		}
		start(keepOp{Kind: "restore", File: c.File, Size: c.Size})
	case "keep-plan":
		if k == nil {
			return nil, bad("Диск или база не найдены")
		}
		plan := a.Backup
		next, err := plan.check(now)
		if err != nil {
			return nil, err
		}
		k.Backup, k.Next = plan, next
	case "keep-copy-delete":
		if k == nil {
			return nil, bad("Диск или база не найдены")
		}
		i := slices.IndexFunc(k.Copies, func(c backupCopy) bool { return c.File == a.File })
		if i < 0 || k.Op != nil && k.Op.File == a.File {
			return nil, bad("Копия не найдена или сейчас используется")
		}
		k.Copies = slices.Delete(slices.Clone(k.Copies), i, i+1)
		q.removeFiles(&db, func(f StoredFile) bool { return f.ID == a.File })
	case "keep-cancel":
		// An operation a device never took up.
		if k == nil || k.Op == nil {
			return nil, bad("Операций нет")
		}
		if online() && !a.Force {
			return nil, bad("Устройство в сети и уже может выполнять операцию. Дождитесь её окончания")
		}
		k.Op = nil
	case "keep-delete":
		if k == nil {
			return nil, bad("Диск или база не найдены")
		}
		if u := q.userOf(k.ID); u != nil {
			return nil, bad("Диск подключён к проекту «" + u.Name + "». Сначала отключите его")
		}
		if kind == "db" {
			for _, d := range db.DBs {
				if d.ID != k.ID {
					continue
				}
				if i := slices.IndexFunc(q.Projects, func(p Project) bool {
					for _, id := range p.Secrets {
						if id == d.Secret {
							return true
						}
					}
					return false
				}); i >= 0 && !a.Force {
					return nil, bad("Адрес базы использует проект «" + q.Projects[i].Name + "». Подтвердите удаление")
				}
			}
		}
		if !online() {
			if !a.Force {
				return nil, bad("Устройство не в сети: запись будет удалена, а данные сохранятся на устройстве. Подтвердите удаление")
			}
			q.dropKept(&db, k.ID)
			break
		}
		k.Deleting = true
		start(keepOp{Kind: "wipe"})
	case "db-create":
		if !serviceName.MatchString(a.Name) || len(a.Name) > 40 || slices.ContainsFunc(db.DBs, func(d ManagedDB) bool { return d.Name == a.Name && d.Owner == owner }) {
			return nil, badAt("Name", "Имя базы: латинские буквы в нижнем регистре, цифры и дефисы, без повторов")
		}
		if len(db.DBs) >= maxDBs {
			return nil, bad("Слишком много баз")
		}
		if !slices.Contains(dbVersions[a.Engine], a.Version) {
			return nil, badAt("Version", "Поддерживаются PostgreSQL "+strings.Join(dbVersions["postgres"], ", ")+"; MySQL "+strings.Join(dbVersions["mysql"], ", ")+"; Redis "+strings.Join(dbVersions["redis"], ", "))
		}
		p, err := q.keepDevice(a.Device, owner, true)
		if err != nil {
			return nil, err
		}
		if a.User == "" {
			a.User = "app"
		}
		if a.DB == "" {
			a.DB = "app"
		}
		if a.Engine != "redis" && (!dbWord.MatchString(a.User) || !dbWord.MatchString(a.DB) || a.User == "root" || a.User == "mysql" || a.User == "postgres" || strings.HasPrefix(a.DB, "orbita_restore_")) {
			return nil, badAt("User", "Имя пользователя и базы: латинские буквы в нижнем регистре, цифры и _; root, mysql и postgres заняты")
		}
		if a.CPU < 0 || a.CPU > 64 || a.MiB < 64 || a.Engine == "mysql" && a.MiB < 512 || a.Engine == "postgres" && a.MiB < 128 {
			return nil, badAt("MiB", "Память: MySQL от 512 МиБ, PostgreSQL от 128 МиБ, Redis от 64 МиБ")
		}
		if a.DiskMiB < 256 {
			return nil, badAt("DiskMiB", "Диск базы — от 256 МиБ")
		}
		if err := checkBind(&a.Bind, who.admin); err != nil {
			return nil, err
		}
		if a.Port == 0 {
			a.Port = q.freeDBPort(a.Device, a.Engine)
		}
		if a.Port < 1024 || a.Port > 65535 || slices.ContainsFunc(db.DBs, func(d ManagedDB) bool { return d.Device == a.Device && d.Port == a.Port }) {
			return nil, badAt("Port", "Порт от 1024 до 65535, не занятый другой базой устройства")
		}
		if free := q.free(p.Session); a.MiB > free.MiB || a.CPU > free.CPU {
			return nil, badAt("MiB", fmt.Sprintf("На устройстве свободно %d CPU и %s памяти", max(0, free.CPU), gibText(max(0, free.MiB))))
		}
		if free := p.DiskMiB - q.reservedDisk(p.Session); a.DiskMiB > free {
			return nil, badAt("DiskMiB", "На устройстве свободно "+gibText(max(0, free)))
		}
		d := ManagedDB{Kept: Kept{ID: rand.Text(), Name: a.Name, Owner: owner, Device: a.Device, Created: now.Unix(), Backup: a.Backup}, Engine: a.Engine, Version: a.Version,
			CPU: a.CPU, MiB: a.MiB, DiskMiB: a.DiskMiB, Bind: a.Bind, Port: a.Port, User: a.User, DB: a.DB, Password: q.seal.seal(rand.Text() + rand.Text()), Rev: 1}
		if d.Next, err = d.Backup.check(now); err != nil {
			return nil, err
		}
		if a.From != "" {
			c, err := copyOf(a.From)
			if err == nil {
				err = usable(c)
			}
			if err != nil {
				return nil, err
			}
			if !strings.Contains(c.Name, "."+a.Engine+".") {
				return nil, badAt("From", "Эта копия сделана с базы другого типа")
			}
			d.Op = &keepOp{ID: rand.Text(), Kind: "restore", File: c.File, Size: c.Size, Since: now.Unix(), Note: "новая база из копии"}
		}
		q.setDBSecret(&db, &d, "127.0.0.1", now)
		db.DBs = append(db.DBs, d)
		if err := q.checkKeepQuota(owner, &db); err != nil {
			return nil, err
		}
		return map[string]string{"ID": d.ID, "Secret": d.Secret}, q.save(db)
	case "db-update", "db-stop", "db-start", "db-password":
		if kind != "db" {
			return nil, bad("База не найдена")
		}
		if err := idle(); err != nil {
			return nil, err
		}
		for i := range db.DBs {
			d := &db.DBs[i]
			if d.ID != a.ID {
				continue
			}
			switch a.Action {
			case "db-stop", "db-start":
				d.Stopped = a.Action == "db-stop"
			case "db-password":
				if d.Stopped {
					return nil, bad("Сначала запустите базу")
				}
				start(keepOp{Kind: "password", Password: q.seal.seal(rand.Text() + rand.Text())})
			case "db-update":
				if err := checkBind(&a.Bind, who.admin); err != nil {
					return nil, err
				}
				if a.CPU < 0 || a.CPU > 64 || a.MiB < 64 || a.DiskMiB < 256 {
					return nil, badAt("MiB", "Проверьте лимиты базы")
				}
				for s, p := range q.nodes {
					if free := q.free(s); p.Name == d.Device && (a.MiB-d.MiB > free.MiB || a.CPU-d.CPU > free.CPU) {
						return nil, badAt("MiB", "На устройстве не хватает ресурсов")
					}
				}
				d.CPU, d.MiB, d.DiskMiB, d.Bind = a.CPU, a.MiB, a.DiskMiB, a.Bind
			}
			d.Rev++
		}
		if err := q.checkKeepQuota(k.Owner, &db); err != nil {
			return nil, err
		}
	default:
		return nil, bad("Неизвестное действие")
	}
	if err := q.save(db); err != nil {
		return nil, err
	}
	q.placeServices(now)
	return true, nil
}

func checkBind(bind *string, admin bool) error {
	switch *bind {
	case "", "device":
		*bind = "device"
		return nil
	case "bridge":
		return nil
	}
	ip := net.ParseIP(*bind)
	if ip == nil {
		return badAt("Bind", "Доступ — device, bridge или IP-адрес устройства")
	}
	if !admin {
		return badAt("Bind", "Открыть базу по адресу устройства может только администратор")
	}
	if ip.IsUnspecified() {
		return badAt("Bind", "Укажите конкретный адрес устройства: база не открывается сразу на всех сетях")
	}
	return nil
}

func (q *queue) checkKeepQuota(owner string, db *database) error {
	limit := q.quotaOf(owner)
	if limit == nil {
		return nil
	}
	u := q.projectUsage(q.Projects, q.Services, q.Domains, owner)
	old := keepUsage(&q.database, owner)
	add := keepUsage(db, owner)
	u.Services += add.Services - old.Services
	u.Replicas += add.Replicas - old.Replicas
	u.CPU += add.CPU - old.CPU
	u.MiB += add.MiB - old.MiB
	u.DiskMiB += add.DiskMiB - old.DiskMiB
	if !u.fits(*limit) {
		return bad(fmt.Sprintf("Превышен лимит: CPU %d из %s, памяти %d из %s МиБ, диска %d из %s МиБ", u.CPU, quotaText(limit.CPU), u.MiB, quotaText(limit.MiB), u.DiskMiB, quotaText(limit.DiskMiB)))
	}
	return nil
}

// keepUsage counts disks and databases of an owner towards the limits.
func keepUsage(db *database, owner string) Quota {
	var u Quota
	for _, d := range db.Disks {
		if d.Owner == owner {
			u.DiskMiB += d.MiB
		}
	}
	for _, d := range db.DBs {
		if d.Owner == owner {
			u.Services++
			u.Replicas++
			u.CPU += d.CPU
			u.MiB += d.MiB
			u.DiskMiB += d.DiskMiB
		}
	}
	return u
}

func (q *queue) dropKept(db *database, id string) {
	secret := ""
	for _, d := range db.DBs {
		if d.ID == id {
			secret = d.Secret
		}
	}
	db.Disks = slices.DeleteFunc(db.Disks, func(d Disk) bool { return d.ID == id })
	db.DBs = slices.DeleteFunc(db.DBs, func(d ManagedDB) bool { return d.ID == id })
	db.Secrets = slices.DeleteFunc(slices.Clone(db.Secrets), func(s Secret) bool { return s.ID == secret })
	delete(q.keepStates, id)
	// Copies stay in the storage: deleting them is a decision of its own.
}

// runKept starts copies that are due. Called with q locked.
func (q *queue) runKept(now time.Time) {
	var db *database
	each := func(k *Kept, stopped bool) {
		if k.Backup.Cron == "" || k.Next == 0 || k.Next > now.Unix() || k.Deleting {
			return
		}
		if db == nil {
			c := q.cloneKept()
			db = &c
		}
		x, _ := keepOf(db, k.ID)
		if next, err := nextRuns(x.Backup.Cron, x.Backup.Zone, now, 1); err == nil {
			x.Next = next[0]
		} else {
			x.Next = 0
		}
		switch {
		case stopped:
			x.Error = "Копия по расписанию пропущена: база остановлена"
		case x.Op != nil:
			x.Error = "Копия по расписанию пропущена: предыдущая операция не завершена"
			q.tellCluster("backup-late", "копия «"+x.Name+"» по расписанию пропущена: предыдущая операция не завершена")
		default:
			x.Op = &keepOp{ID: rand.Text(), Kind: "backup", Auto: true, Live: x.Backup.Live, Since: now.Unix()}
		}
	}
	for i := range q.Disks {
		each(&q.Disks[i].Kept, false)
	}
	for i := range q.DBs {
		each(&q.DBs[i].Kept, q.DBs[i].Stopped)
	}
	if db != nil {
		q.logErr(q.save(*db))
	}
}

/* Orders for devices */

type keepOrder struct {
	ID, Kind, Name string // kind: disk or db
	MiB            int
	Op             *keepOp   `json:",omitempty"`
	DB             *dbOrder  `json:",omitempty"`
	Used           []diskRef `json:",omitempty"`
}

type dbOrder struct {
	Engine, Version, Bind, User, DB, Password string
	CPU, MiB, DiskMiB, Port, Rev              int
	Stopped                                   bool
}

// keepOrders are the disks and databases of a device. Called with q locked.
func (q *queue) keepOrders(device string) []keepOrder {
	var out []keepOrder
	for _, d := range q.Disks {
		if d.Device == device {
			out = append(out, keepOrder{ID: d.ID, Kind: "disk", Name: d.Name, MiB: d.MiB, Op: d.Op})
		}
	}
	for _, d := range q.DBs {
		if d.Device != device {
			continue
		}
		op := d.Op
		if op != nil && op.Password != "" {
			c := *op
			c.Password = q.seal.open(op.Password)
			op = &c
		}
		out = append(out, keepOrder{ID: d.ID, Kind: "db", Name: d.Name, MiB: d.DiskMiB, Op: op, DB: &dbOrder{d.Engine, d.Version, d.Bind, d.User, d.DB, q.seal.open(d.Password), d.CPU, d.MiB, d.DiskMiB, d.Port, d.Rev, d.Stopped || q.suspended(d.Owner)}})
	}
	return out
}

// keepAgent serves a device: copies in and out, and reports.
func (q *queue) keepAgent(w http.ResponseWriter, r *http.Request, what, device, key string) {
	query := r.URL.Query()
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	k, kind := keepOf(&q.database, query.Get("id"))
	ok := k != nil && k.Device == device && q.nodes[session].Name == device && q.nodes[session].Key == key
	var item Kept
	engine := ""
	if ok {
		item = *k
		for _, d := range q.DBs {
			if d.ID == item.ID {
				engine = d.Engine
			}
		}
	}
	q.Unlock()
	if !ok {
		http.Error(w, "Нет такого диска или базы", http.StatusForbidden)
		return
	}
	op := item.Op
	mine := op != nil && op.ID == query.Get("op")
	rc := http.NewResponseController(w)
	switch what {
	case "keep-get":
		if !mine || op.Kind != "restore" {
			http.Error(w, "Операция отменена", http.StatusForbidden)
			return
		}
		q.Lock()
		f := q.storedFile(op.File)
		var file StoredFile
		if f != nil {
			file = *f
		}
		q.Unlock()
		if file.ID == "" {
			http.Error(w, "Файл копии удалён из хранилища", http.StatusNotFound)
			return
		}
		rc.SetWriteDeadline(time.Time{})
		rd := q.openFile(file)
		defer rd.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(file.Size))
		io.Copy(w, rd)
	case "keep-put":
		if !mine || op.Kind != "backup" {
			http.Error(w, "Операция отменена", http.StatusForbidden)
			return
		}
		rc.SetReadDeadline(time.Time{})
		ext := ".tar.gz"
		if kind == "db" {
			ext = "." + engine + "." + map[string]string{"postgres": "dump", "mysql": "sql", "redis": "rdb"}[engine]
		}
		now := time.Now()
		q.Lock()
		name := uniqueName(q.Files, item.Owner, path.Join(backupFolder, item.Name, now.Format("2006-01-02 15-04-05")+ext))
		copies, limit := q.folderReplicas(item.Owner, name), q.storageLimit(item.Owner)
		q.Unlock()
		f, err := q.upload(r.Context(), r.Body, StoredFile{ID: randomID(), Name: name, Owner: item.Owner, Replicas: max(2, copies), Created: now.Unix()}, 0, limit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		q.kickStorage()
		writeReply(w, remoteFile{ID: f.ID, Size: f.Size, Path: f.Name}, nil)
	case "keep-report":
		var x struct {
			keepState
			Op, Failed string
			File       string
			Size       int64
		}
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&x) != nil {
			http.Error(w, "Некорректный отчёт", http.StatusBadRequest)
			return
		}
		q.Lock()
		defer q.Unlock()
		now := time.Now()
		if x.Op != "" {
			q.finishKeep(item.ID, x.Op, x.Failed, x.File, x.Size, now)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		x.keepState.At, x.Log = now.Unix(), clip(x.Log, 16<<10)
		if q.keepStates == nil {
			q.keepStates = map[string]keepState{}
		}
		was := q.keepStates[item.ID]
		q.keepStates[item.ID] = x.keepState
		if x.Addr != "" && x.Addr != was.Addr {
			db := q.cloneKept()
			for i := range db.DBs {
				if db.DBs[i].ID == item.ID {
					q.setDBSecret(&db, &db.DBs[i], x.Addr, now)
				}
			}
			q.syncServices(&db, now)
			q.logErr(q.save(db))
		}
		if was.State != x.State || was.Working != x.Working {
			q.notify()
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// finishKeep records the end of an operation and starts what follows. Called
// with q locked.
func (q *queue) finishKeep(id, op, failed, file string, size int64, now time.Time) {
	db := q.cloneKept()
	k, kind := keepOf(&db, id)
	if k == nil || k.Op == nil || k.Op.ID != op {
		return // it was finished before; the answer got lost
	}
	done := *k.Op
	k.Op, k.Error = nil, ""
	if failed != "" {
		k.Error = map[string]string{"backup": "Копия не создана: ", "restore": "Не восстановлено: ", "wipe": "Не удалено: ", "password": "Пароль не изменён: "}[done.Kind] + clipName(failed, 500)
		k.Deleting = false
		q.tellCluster("keep-failed", "«"+k.Name+"»: "+k.Error)
		q.logErr(q.save(db))
		q.notify()
		return
	}
	switch done.Kind {
	case "backup":
		f := q.storedFile(file)
		if f == nil || f.Owner != k.Owner || !under(f.Name, backupFolder) {
			k.Error = "Копия не создана: файл не найден в хранилище"
			break
		}
		k.Copies = append(slices.Clone(k.Copies), backupCopy{File: file, Name: path.Base(f.Name), Size: f.Size, At: now.Unix(), Auto: done.Auto, Note: done.Note})
		if done.Auto {
			auto := 0
			for _, c := range k.Copies {
				if c.Auto {
					auto++
				}
			}
			gone := map[string]bool{}
			for _, c := range k.Copies {
				if c.Auto && auto > max(1, k.Backup.Keep) {
					gone[c.File] = true
					auto--
				}
			}
			if len(gone) > 0 {
				k.Copies = slices.DeleteFunc(k.Copies, func(c backupCopy) bool { return gone[c.File] })
				q.removeFiles(&db, func(f StoredFile) bool { return gone[f.ID] })
			}
		}
		if done.MoveTo != "" && kind == "disk" {
			// The files are safe in the storage: go on at the new place. The
			// old folder stays on the first device until it is wiped by hand.
			k.Device = done.MoveTo
			k.Op = &keepOp{ID: rand.Text(), Kind: "restore", File: file, Size: f.Size, Since: now.Unix(), Note: "перенос"}
			q.syncServices(&db, now)
		}
	case "wipe":
		q.dropKept(&db, id)
	case "password":
		for i := range db.DBs {
			if d := &db.DBs[i]; d.ID == id {
				d.Password = done.Password
				host := q.keepStates[id].Addr
				if host == "" {
					host = "127.0.0.1"
				}
				q.setDBSecret(&db, d, host, now)
			}
		}
		q.syncServices(&db, now) // projects restart with the new address
	}
	q.logErr(q.save(db))
	q.notify()
	q.placeServices(now)
}

/* View */

type keptView struct {
	Kept
	State   keepState
	Online  bool
	Project string `json:",omitempty"`
	MiB     int    `json:",omitempty"`
}

type dbView struct {
	ManagedDB
	State      keepState
	Online     bool
	SecretName string
	Projects   []string `json:",omitempty"`
}

func (q *queue) keptViews(owner *string) map[string]any {
	online := map[string]bool{}
	for _, p := range q.nodes {
		online[p.Name] = true
	}
	hide := func(k *Kept) {
		if k.Op != nil {
			c := *k.Op
			c.Password = ""
			k.Op = &c
		}
	}
	disks, dbs := []keptView{}, []dbView{}
	for _, d := range q.Disks {
		if owner != nil && d.Owner != *owner {
			continue
		}
		v := keptView{Kept: d.Kept, State: q.keepStates[d.ID], Online: online[d.Device], MiB: d.MiB}
		hide(&v.Kept)
		if p := q.userOf(d.ID); p != nil {
			v.Project = p.Name
		}
		disks = append(disks, v)
	}
	for _, d := range q.DBs {
		if owner != nil && d.Owner != *owner {
			continue
		}
		v := dbView{ManagedDB: d, State: q.keepStates[d.ID], Online: online[d.Device]}
		v.Password = ""
		hide(&v.Kept)
		if s := q.secretByID(d.Secret); s != nil {
			v.SecretName = s.Name
		}
		for _, p := range q.Projects {
			for _, id := range p.Secrets {
				if id == d.Secret {
					v.Projects = append(v.Projects, p.Name)
				}
			}
		}
		dbs = append(dbs, v)
	}
	return map[string]any{"Disks": disks, "DBs": dbs, "Versions": dbVersions}
}

// keepAPI serves /hosting/keep and /hosting/compose.
func (q *queue) keepAPI(w http.ResponseWriter, r *http.Request, who role, path string) {
	if who.tenant != nil {
		if who.may(permHostingManage) && !who.tenant.can(accessHosting) {
			who = who.elevated()
		} else if !who.tenant.can(accessHosting) {
			writeReply(w, nil, errNoPerm)
			return
		}
	}
	owner := ""
	if who.tenant != nil {
		owner = who.tenant.ID
	}
	body := http.MaxBytesReader(w, r.Body, 48<<20)
	if path == "compose" {
		var a composeRequest
		if json.NewDecoder(body).Decode(&a) != nil {
			writeReply(w, nil, bad("Некорректный запрос"))
			return
		}
		out, err := q.composeAPI(r, who, a)
		if err == nil && a.Action != "plan" {
			q.record(r, "compose-deploy", a.Name, "", "")
		}
		var list specErrors
		if errors.As(err, &list) {
			err = bad(list.Error())
		}
		writeReply(w, out, err)
		return
	}
	var a keepRequest
	if json.NewDecoder(body).Decode(&a) != nil {
		writeReply(w, nil, bad("Некорректный запрос"))
		return
	}
	q.Lock()
	k, _ := keepOf(&q.database, a.ID)
	name := a.Name
	if k != nil {
		name = k.Name
		if owner != "" && k.Owner != owner && who.may(permHostingManage) {
			who, owner = who.elevated(), k.Owner
		}
		if who.admin {
			owner = k.Owner
		}
	}
	out, err := q.keepAction(who, owner, a, time.Now())
	q.Unlock()
	if err == nil {
		q.record(r, a.Action, a.ID, name, a.Device)
	}
	writeReply(w, out, err)
}
