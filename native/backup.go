package main

// Copies of Main's state made by itself: once a day, sealed with a password,
// into a folder next to the state and, if chosen, into a bucket. Each is read
// back before the old ones go: a copy nobody can open is worse than none.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"
)

const (
	backupMagic    = "ORBITA-BACKUP-1 "
	backupEvery    = 24 * time.Hour
	backupsKept    = 7
	backupAgain    = time.Hour // after a failure
	backupSuffix   = ".backup"
	backupInBucket = "orbita-backups/"
)

func backupSealer(password string, salt []byte) (*sealer, error) {
	k, err := scrypt.Key([]byte(password), salt, 1<<15, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	return sealerOf([32]byte(k)), nil
}

func sealBackup(plain []byte, password string) ([]byte, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	s, err := backupSealer(password, salt)
	if err != nil {
		return nil, err
	}
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	z.Write(plain)
	if err := z.Close(); err != nil {
		return nil, err
	}
	head := []byte(backupMagic + hex.EncodeToString(salt) + "\n")
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	return append(slices.Clone(head), s.aead.Seal(nonce, nonce, packed.Bytes(), head)...), nil
}

func openBackup(b []byte, password string) ([]byte, error) {
	head, body, ok := bytes.Cut(b, []byte("\n"))
	text, mark := strings.CutPrefix(string(head), backupMagic)
	salt, err := hex.DecodeString(text)
	if !ok || !mark || err != nil {
		return nil, errors.New("not a sealed backup of Orbita")
	}
	s, err := backupSealer(password, salt)
	if err != nil {
		return nil, err
	}
	n := s.aead.NonceSize()
	if len(body) < n {
		return nil, errors.New("the backup is cut short")
	}
	packed, err := s.aead.Open(nil, body[:n], body[n:], append(slices.Clone(head), '\n'))
	if err != nil {
		return nil, errors.New("wrong password, or the backup is damaged")
	}
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(z)
}

// checkBackup reads a sealed copy the way a restore would.
func checkBackup(b []byte, password string) error {
	plain, err := openBackup(b, password)
	if err != nil {
		return err
	}
	var db database
	if err := json.Unmarshal(plain, &db); err != nil {
		return err
	}
	return validateState(db)
}

// backupPassword seals the daily copies.
func backupPassword(admin string) string { return env("ORBITA_BACKUP_PASSWORD", admin) }

func (q *queue) backupDir() string { return q.file + ".backups" }

// backupFiles lists the copies, the oldest first: names begin with the date.
func (q *queue) backupFiles() []string {
	list, _ := filepath.Glob(filepath.Join(q.backupDir(), "orbita-*"+backupSuffix))
	slices.Sort(list)
	return list
}

type backupState struct {
	busy, late bool
	tried      time.Time
	done       int64 // when the last good copy was made
	bytes      int
	err        string
}

// watchBackups starts the daily copy when it is due.
func (q *queue) watchBackups(now time.Time, password string) {
	q.Lock()
	b := &q.backups
	if b.done == 0 {
		if list := q.backupFiles(); len(list) > 0 {
			if info, err := os.Stat(list[len(list)-1]); err == nil {
				b.done, b.bytes = info.ModTime().Unix(), int(info.Size())
			}
		}
	}
	due := !q.Settings.NoBackups && !b.busy && now.Sub(time.Unix(b.done, 0)) >= backupEvery && now.Sub(b.tried) >= backupAgain
	if due {
		b.busy, b.tried = true, now
	}
	q.Unlock()
	if due {
		go q.backUp(now, password)
	}
}

func (q *queue) backUp(now time.Time, password string) {
	size, err := q.writeBackup(now, password)
	q.Lock()
	defer q.Unlock()
	b := &q.backups
	b.busy = false
	if err != nil {
		log.Printf("backup: %v", err)
		b.err = err.Error()
		if !b.late {
			b.late = true
			q.tellCluster("backup-failed", "резервная копия Main не создана: "+b.err)
		}
		return
	}
	b.done, b.bytes, b.err, b.late = now.Unix(), size, "", false
	log.Printf("backup: %d KiB", size>>10)
}

func (q *queue) writeBackup(now time.Time, password string) (int, error) {
	q.Lock()
	plain, err := json.Marshal(q.database)
	var bucket *s3Remote
	missing := q.Settings.BackupBucket != ""
	for _, t := range q.S3Targets {
		if t.ID == q.Settings.BackupBucket && t.ID != "" {
			r := q.remote(t)
			bucket, missing = &r, false
		}
	}
	q.Unlock()
	if err != nil {
		return 0, err
	}
	sealed, err := sealBackup(plain, password)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(q.backupDir(), 0o700); err != nil {
		return 0, err
	}
	name := "orbita-" + now.UTC().Format("2006-01-02-150405") + backupSuffix
	file := filepath.Join(q.backupDir(), name)
	if err := atomicWrite(file, sealed); err != nil {
		return 0, err
	}
	back, err := os.ReadFile(file)
	if err == nil {
		err = checkBackup(back, password)
	}
	if err != nil {
		os.Remove(file)
		return 0, fmt.Errorf("the copy cannot be read back: %w", err)
	}
	if missing {
		return 0, errors.New("бакет для резервных копий отключён, копия осталась только на сервере Main")
	}
	list := q.backupFiles()
	old := list[:max(0, len(list)-backupsKept)]
	if bucket != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if err := bucket.put(ctx, backupInBucket+name, bytes.NewReader(sealed), int64(len(sealed))); err != nil {
			return 0, errors.New("копия не отправлена в бакет: " + s3Trouble(err))
		}
		for _, f := range old {
			bucket.del(ctx, backupInBucket+filepath.Base(f)) // some keys may only add
		}
	}
	for _, f := range old {
		os.Remove(f)
	}
	return len(sealed), nil
}

// backupCLI opens a sealed copy: the result goes to the path of -state when
// Main is restored.
func backupCLI(args []string) {
	if len(args) != 2 {
		log.Fatal("cluster backup-open FILE jobs.json; the password is in ORBITA_BACKUP_PASSWORD, else the administrator's key in CLUSTER_ADMIN_TOKEN")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		log.Fatal(err)
	}
	password := backupPassword(os.Getenv("CLUSTER_ADMIN_TOKEN"))
	if err := checkBackup(b, password); err != nil {
		log.Fatal(err)
	}
	plain, _ := openBackup(b, password)
	f, err := os.OpenFile(args[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	if _, err = f.Write(plain); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("the backup is whole:", args[1])
}
