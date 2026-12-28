package main

// Shared tokens: one token connects any number of devices. Each device picks
// its own name; the first connection ties the name to the token, so another
// token cannot take it over. Revoking the token disconnects all its devices.

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const maxJoinTokens, maxTokenDevices = 100, 1000

// JoinToken lets several devices connect; only its digest is kept.
type JoinToken struct {
	Name, Hash string
	Created    int64
	Devices    []string `json:",omitempty"` // names that have connected
}

/* Main */

// deviceKey reports whether a key belongs to the device of that name: its own
// key, a shared token, or the key Main was started with. Called with q locked.
func (q *queue) deviceKey(name, key, worker string) bool {
	h := digest([]byte(key))
	if own := q.Keys[name]; own != "" {
		return subtle.ConstantTimeCompare([]byte(own), []byte(h)) == 1
	}
	if i := q.joinedBy(name); i >= 0 {
		return subtle.ConstantTimeCompare([]byte(q.JoinTokens[i].Hash), []byte(h)) == 1
	}
	return q.joinToken(h) >= 0 || worker != "" && subtle.ConstantTimeCompare([]byte(key), []byte(worker)) == 1
}

// joinToken finds a shared token by its digest, -1 without one.
func (q *queue) joinToken(hash string) int {
	return slices.IndexFunc(q.JoinTokens, func(t JoinToken) bool {
		return subtle.ConstantTimeCompare([]byte(t.Hash), []byte(hash)) == 1
	})
}

// joinedBy finds the shared token a device connected with, -1 without one.
func (q *queue) joinedBy(name string) int {
	return slices.IndexFunc(q.JoinTokens, func(t JoinToken) bool { return slices.Contains(t.Devices, name) })
}

// bindDevice remembers which shared token a new device came with. Called
// with q locked.
func (q *queue) bindDevice(name, hash string) error {
	i := q.joinToken(hash)
	if i < 0 || slices.Contains(q.JoinTokens[i].Devices, name) {
		return nil
	}
	if len(q.JoinTokens[i].Devices) >= maxTokenDevices {
		return bad(fmt.Sprintf("По одному токену подключается до %d устройств", maxTokenDevices))
	}
	db := q.database
	db.JoinTokens = slices.Clone(db.JoinTokens)
	t := &db.JoinTokens[i]
	t.Devices = append(slices.Clone(t.Devices), name)
	db.forgetTrust(name) // it was given to whoever had the name before
	return q.save(db)
}

// forgetTrust takes back the trust and the gateway of devices whose key is
// gone: the next one to come under the name may belong to somebody else.
func (db *database) forgetTrust(names ...string) {
	agents := maps.Clone(db.Agents)
	for _, name := range names {
		if a, ok := agents[name]; ok {
			a.Trusted, a.Gateway, a.GatewayForce = false, "", false
			agents[name] = a
		}
	}
	db.Agents = agents
}

// knownKey tells whether a key opens Main for any device at all. Requests of
// strangers are refused by it before their bodies are read.
func (q *queue) knownKey(key, worker string) bool {
	h := digest([]byte(key))
	q.Lock()
	defer q.Unlock()
	if worker != "" && subtle.ConstantTimeCompare([]byte(key), []byte(worker)) == 1 || q.joinToken(h) >= 0 {
		return true
	}
	for _, own := range q.Keys {
		if subtle.ConstantTimeCompare([]byte(own), []byte(h)) == 1 {
			return true
		}
	}
	return false
}

// kick disconnects the devices and returns their tasks to the queue.
// Called with q locked.
func (q *queue) kick(names []string, now time.Time) {
	for session, p := range q.nodes {
		if !slices.Contains(names, p.Name) {
			continue
		}
		q.disconnectNodeLocked(session, now)
		for id, l := range q.leases {
			if l.Owner == session {
				delete(q.leases, id)
			}
		}
	}
}

func (q *queue) joinAction(a request, now time.Time) (any, error) {
	if !safeName.MatchString(a.Name) {
		return nil, bad("Название токена должно содержать от 1 до 64 букв, цифр, точек, дефисов или подчёркиваний")
	}
	db := q.database
	db.JoinTokens = slices.Clone(db.JoinTokens)
	i := slices.IndexFunc(db.JoinTokens, func(t JoinToken) bool { return t.Name == a.Name })
	if a.Action == "join-issue" {
		if i >= 0 {
			return nil, bad("Общий токен с таким названием уже выпущен")
		}
		if len(db.JoinTokens) >= maxJoinTokens {
			return nil, bad(fmt.Sprintf("Не более %d общих токенов", maxJoinTokens))
		}
		k := "oj_" + rand.Text() + rand.Text()
		db.JoinTokens = append(db.JoinTokens, JoinToken{Name: a.Name, Hash: digest([]byte(k)), Created: now.Unix()})
		return map[string]string{"Token": k}, q.save(db)
	}
	if i < 0 {
		return nil, bad("Общий токен не найден")
	}
	devices := db.JoinTokens[i].Devices
	db.JoinTokens = slices.Delete(db.JoinTokens, i, i+1)
	db.forgetTrust(devices...)
	if err := q.save(db); err != nil {
		return nil, err
	}
	q.kick(devices, now)
	return true, nil
}

type joinTokenView struct {
	Name    string
	Created int64
	Devices []string
}

// joinTokens lists the shared tokens for the panel, without digests.
func (q *queue) joinTokens() []joinTokenView {
	list := []joinTokenView{}
	for _, t := range q.JoinTokens {
		list = append(list, joinTokenView{t.Name, t.Created, slices.Clone(t.Devices)})
	}
	return list
}

/* Agent */

// autoName is the name of a device started with "-name auto": the name of
// the computer and a random tail, kept in the work folder, so many devices
// can start with one and the same command.
func autoName() (string, error) {
	file := filepath.Join(workDir("."), "device-name")
	b, err := os.ReadFile(file)
	if name := strings.TrimSpace(string(b)); err == nil && safeName.MatchString(name) {
		return name, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	host, _ := os.Hostname()
	if fileExists("/.dockerenv") {
		host = "docker"
	}
	name := newDeviceName(host)
	return name, atomicWrite(file, []byte(name+"\n"))
}

func newDeviceName(host string) string {
	host, _, _ = strings.Cut(host, ".")
	clean := []rune{}
	for _, r := range host {
		if safeName.MatchString(string(r)) && len(clean) < 40 {
			clean = append(clean, r)
		}
	}
	if host = string(clean); host == "" || host == "localhost" {
		host = runtime.GOOS
	}
	return host + "-" + strings.ToLower(rand.Text()[:5])
}
