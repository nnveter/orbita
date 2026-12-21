package main

// Access to stored files: folders shared with other users, public links,
// and encryption of chunks on devices so that owners of devices cannot read
// data of others. The storage key lives on Main; an agent receives the key
// of a chunk only for a task that reads it.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Grant shares a folder of an owner with a user.
type Grant struct {
	ID, Owner, Path, To string
	Write               bool `json:",omitempty"`
	Created             int64
}

// Share is a public link to a file or folder, optionally with a password.
type Share struct {
	ID, Owner, File, Folder string
	Hash                    string // SHA-256 of the link secret
	Password                string `json:",omitempty"` // SHA-256 of the password
	Expires, Created        int64
	Downloads               int `json:",omitempty"`
}

// granted reports whether viewer may read (or write) path p of owner
// through a shared folder. Called with q locked.
func (q *queue) granted(owner, p, viewer string, write bool) bool {
	return slices.ContainsFunc(q.Grants, func(g Grant) bool {
		return g.Owner == owner && g.To == viewer && under(p, g.Path) && (!write || g.Write)
	})
}

func urlPathEscape(s string) string { return url.PathEscape(s) }

func secretHash(s string) string {
	sum := sha256.Sum256([]byte("orbita-share:" + s))
	return hex.EncodeToString(sum[:])
}

// share finds a valid public link. Called with q locked.
func (q *queue) share(secret string, now time.Time) *Share {
	h := secretHash(secret)
	for i := range q.Shares {
		s := &q.Shares[i]
		if subtle.ConstantTimeCompare([]byte(s.Hash), []byte(h)) == 1 && (s.Expires == 0 || s.Expires > now.Unix()) {
			return s
		}
	}
	return nil
}

/* Encryption of chunks */

// storageKey returns the key of the storage, creating it once. Called with
// q locked.
func (q *queue) storageKey() []byte {
	if q.chunkMaster != nil {
		return q.chunkMaster
	}
	if q.StorageKey == "" {
		k := make([]byte, 32)
		rand.Read(k)
		db := q.database
		db.StorageKey = hex.EncodeToString(k)
		q.save(db)
	}
	k, _ := hex.DecodeString(q.StorageKey)
	q.chunkMaster = k
	return k
}

// ctrAt is AES-CTR positioned at offset of the stream.
func ctrAt(key, iv []byte, offset int64) cipher.Stream {
	block, _ := aes.NewCipher(key)
	ctr := make([]byte, 16)
	copy(ctr, iv)
	// Add offset/16 to the 128-bit big-endian counter.
	hi, lo := binary.BigEndian.Uint64(ctr[:8]), binary.BigEndian.Uint64(ctr[8:])
	add := uint64(offset / 16)
	lo2 := lo + add
	if lo2 < lo {
		hi++
	}
	binary.BigEndian.PutUint64(ctr[:8], hi)
	binary.BigEndian.PutUint64(ctr[8:], lo2)
	s := cipher.NewCTR(block, ctr)
	if skip := offset % 16; skip > 0 {
		dummy := make([]byte, skip)
		s.XORKeyStream(dummy, dummy)
	}
	return s
}

type cryptReader struct {
	r io.ReadCloser
	s cipher.Stream
}

func (c *cryptReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.s.XORKeyStream(b[:n], b[:n])
	return n, err
}
func (c *cryptReader) Close() error { return c.r.Close() }

// decryptor decrypts a chunk read from offset. Called without the lock.
func (q *queue) decryptor(digest string, rd io.ReadCloser, offset int64) io.ReadCloser {
	q.Lock()
	key, iv := q.blobCipher(digest)
	q.Unlock()
	if key == nil {
		return rd
	}
	return &cryptReader{rd, ctrAt(key, iv, offset)}
}

// agentDecryptor lets an agent read an encrypted chunk of its task.
func agentDecryptor(j Job, rd io.ReadCloser) io.ReadCloser {
	if j.BlobKey == "" {
		return rd
	}
	key, _ := hex.DecodeString(j.BlobKey)
	iv, _ := hex.DecodeString(j.BlobIV)
	return &cryptReader{rd, ctrAt(key, iv, 0)}
}

// shareLabel names what a link opens.
func shareLabel(s Share) string {
	if s.Folder != "" {
		return strings.TrimSuffix(s.Folder, "/") + "/"
	}
	return s.File
}
