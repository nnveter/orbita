package main

// Keys at rest. Secrets are sealed with a data key of their own, and only
// that key is sealed with the administrator's one, or with ORBITA_MASTER_KEY
// when it is set. So either may be changed: Main opens the data key with the
// former one (CLUSTER_ADMIN_TOKEN_OLD, ORBITA_MASTER_KEY_OLD) and seals it
// anew. With a master key the storage key does not lie open in PostgreSQL
// either: a copy of the database alone opens nothing.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const minMasterKey = 32

func sealerOf(key [32]byte) *sealer {
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	return &sealer{aead}
}

// legacyDataKey sealed secrets directly before data keys existed.
func legacyDataKey(admin string) [32]byte { return sha256.Sum256([]byte("orbita-secrets:" + admin)) }

func wrapper(key string) *sealer { return sealerOf(sha256.Sum256([]byte("orbita-key-of-keys:" + key))) }

// masterKeys reads the current master key and the former one.
func masterKeys() (now, old string, err error) {
	now, old = os.Getenv("ORBITA_MASTER_KEY"), os.Getenv("ORBITA_MASTER_KEY_OLD")
	for _, k := range []string{now, old} {
		if k != "" && len(k) < minMasterKey {
			return "", "", errors.New("ORBITA_MASTER_KEY needs at least 32 characters, make one with: cluster key")
		}
	}
	return now, old, nil
}

// sealedSample is one sealed value of each kind there is, to try a key on.
func (db *database) sealedSample() []string {
	var out []string
	add := func(v string) {
		if v != "" {
			out = append(out, v)
		}
	}
	add(db.Security.TOTP)
	for _, x := range db.Tenants {
		add(x.Security.TOTP)
	}
	for _, x := range db.Secrets {
		add(x.Value)
	}
	for _, x := range db.Projects {
		add(x.Token)
	}
	for _, x := range db.DBs {
		add(x.Password)
	}
	for _, x := range db.S3Targets {
		add(x.Secret)
	}
	for _, x := range db.GitHubs {
		add(x.Key)
		add(x.Secret)
	}
	for _, x := range db.GitUsers {
		add(x.Token)
	}
	for _, x := range db.Rules {
		add(x.Key)
	}
	return out
}

func opensAny(s *sealer, values []string) bool {
	for _, v := range values {
		if s.open(v) != "" {
			return true
		}
	}
	return false
}

var errSealedAway = errors.New("the secrets in the state are sealed with another key. " +
	"After a change of the administrator's key start Main once with the former one in CLUSTER_ADMIN_TOKEN_OLD, after a change of the master key in ORBITA_MASTER_KEY_OLD. " +
	"If the former key is lost, ORBITA_RESET_SECRETS=yes starts without the saved secrets: they have to be entered again")

// openSecrets sets q.seal. It refuses to start with a key that does not open
// the secrets: Main would go on with empty passwords and tokens.
func (q *queue) openSecrets(admin string) error {
	master, oldMaster, err := masterKeys()
	if err != nil {
		return err
	}
	oldAdmin := os.Getenv("CLUSTER_ADMIN_TOKEN_OLD")
	current := admin
	if master != "" {
		current = master
	}
	sample := q.database.sealedSample()
	var key [32]byte
	found, wrapped := false, false
	if q.DataKey != "" {
		for _, k := range []string{current, admin, oldAdmin, oldMaster} {
			if k == "" {
				continue
			}
			if b, err := hex.DecodeString(wrapper(k).open(q.DataKey)); err == nil && len(b) == len(key) {
				copy(key[:], b)
				found, wrapped = true, k == current
				break
			}
		}
	} else if len(sample) == 0 {
		rand.Read(key[:])
		found = true
	} else {
		for _, k := range []string{admin, oldAdmin} {
			if k != "" && opensAny(sealerOf(legacyDataKey(k)), sample) {
				key, found = legacyDataKey(k), true
				break
			}
		}
	}
	reset := os.Getenv("ORBITA_RESET_SECRETS") == "yes"
	if !found {
		if !reset && q.DataKey == "" {
			// The key was changed before data keys existed. Such a cluster
			// has worked without its secrets so far, let it.
			q.seal = newSealer(admin)
			log.Print("WARNING: ", errSealedAway)
			return nil
		}
		if !reset {
			return errSealedAway
		}
		rand.Read(key[:])
		log.Print("the saved secrets are given up by ORBITA_RESET_SECRETS=yes: enter them again and remove the variable")
	}
	q.seal = sealerOf(key)
	if wrapped {
		return nil
	}
	db := q.database
	db.DataKey = wrapper(current).seal(hex.EncodeToString(key[:]))
	if !found { // codes can no longer be checked: nobody could log in
		off := func(s *AdminSecurity) {
			if s.TOTP != "" {
				s.TOTP, s.Recovery = "", nil
				s.Epoch++
				log.Print("two-step login is off for an account: it has to be set up again")
			}
		}
		off(&db.Security)
		db.Tenants = slices.Clone(db.Tenants)
		for i := range db.Tenants {
			off(&db.Tenants[i].Security)
		}
	}
	if err := q.save(db); err != nil {
		return err
	}
	q.refreshAuth()
	return nil
}

/* The storage key in PostgreSQL */

// sealedKeyMark starts a storage key sealed with the master key.
const sealedKeyMark = "sealed:"

// sealStorageKey is the same for the same keys, so an unchanged state stays
// unchanged; one nonce never serves two texts.
func sealStorageKey(master, key string) string {
	aead := wrapper("storage:" + master).aead
	m := hmac.New(sha256.New, []byte("orbita-storage-key-nonce:"+master))
	m.Write([]byte(key))
	nonce := m.Sum(nil)[:aead.NonceSize()]
	return sealedKeyMark + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(key), nil))
}

func openStorageKey(master, sealed string) string {
	return wrapper("storage:" + master).open(strings.TrimPrefix(sealed, sealedKeyMark))
}

// packCore writes down the state without its tables for PostgreSQL.
func packCore(db database) ([]byte, error) {
	db.Blobs, db.Files, db.Jobs = nil, nil, nil
	master, _, err := masterKeys()
	if err != nil {
		return nil, err
	}
	if master != "" && db.StorageKey != "" {
		db.StorageKey = sealStorageKey(master, db.StorageKey)
	}
	return json.Marshal(db)
}

// coreVersion marks a state with a sealed storage key: an older Main would
// take the sealed text for the key.
func coreVersion() int {
	if master, _, _ := masterKeys(); master != "" {
		return postgresSealed
	}
	return postgresVersion
}

// unpackKey opens the storage key of a state read from PostgreSQL and tells
// whether the state has to be written anew, with another key or without one.
func unpackKey(db *database) (stale bool, err error) {
	master, old, err := masterKeys()
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(db.StorageKey, sealedKeyMark) {
		return master != "" && db.StorageKey != "", nil
	}
	for _, k := range []string{master, old} {
		if k == "" {
			continue
		}
		if plain := openStorageKey(k, db.StorageKey); plain != "" {
			db.StorageKey = plain
			return k != master, nil
		}
	}
	return false, errors.New("the storage key is sealed: set ORBITA_MASTER_KEY, and after its change the former one in ORBITA_MASTER_KEY_OLD")
}

func rewriteCore(ctx context.Context, tx pgx.Tx, db database) error {
	core, err := packCore(db)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE orbita_state SET version=$1, payload=$2 WHERE singleton", coreVersion(), core)
	return err
}
