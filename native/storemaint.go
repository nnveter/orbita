package main

// Upkeep of the storage: integrity checks of chunks on devices, draining a
// device before it leaves, balancing devices, and importing files from a
// URL straight onto a device.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// scrubInfo tells how integrity checks went: totals since Main started and
// the pass in progress or the last one.
type scrubInfo struct {
	Checked, Bad int
	Last         int64
	cursorName   string
	cursor       uint64
	// The current or last pass: copies to check, checked, damaged found.
	Running            bool
	Total, Done, Found int
	Started, Finished  int64
	Full               bool // the pass covers every copy
}

/* Integrity */

// verifyOn asks a device whether its copy of a chunk is intact.
func (q *queue) verifyOn(session, digest string) (bool, error) {
	c, err := q.storeConn(session, 5*time.Second)
	if err != nil {
		return false, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Minute))
	fmt.Fprintf(c, "VERIFY %s\n", digest)
	line, err := readLine(c)
	if err != nil {
		return false, err
	}
	return line == "OK", nil
}

// scrub checks up to limit copies, continuing where the last pass ended; a
// damaged or missing copy is deleted and the repair pass restores it.
func (q *queue) scrub(now time.Time, limit int) {
	// A cursor in the reverse index visits each reachable copy once,
	// without sorting the catalogue or retaining a list of all checks.
	q.Lock()
	st := &q.scrubState
	if st.Running || limit <= 0 {
		q.Unlock()
		return
	}
	var names []string
	total := 0
	through := map[string]uint64{}
	for h, x := range q.catalog.holders {
		if len(x.pos) > 0 && q.repair.devices[h].online {
			names = append(names, h)
			through[h] = x.last
			total += len(x.pos)
		}
	}
	slices.Sort(names)
	start, _ := slices.BinarySearch(names, st.cursorName)
	if start >= len(names) {
		start = 0
	}
	cursor := st.cursor
	if len(names) == 0 || names[start] != st.cursorName || limit >= total {
		cursor = 0
	}
	st.Running, st.Total, st.Done, st.Found, st.Started, st.Finished, st.Full = true, min(limit, total), 0, 0, now.Unix(), 0, limit >= total
	q.notify()
	q.Unlock()
	done, bad := 0, 0
	for i := 0; i < len(names)+1 && len(names) > 0 && done < min(limit, total); i++ {
		h := names[(start+i)%len(names)]
		after, end := uint64(0), through[h]
		if i == 0 {
			after = cursor
		}
		if i == len(names) {
			if cursor == 0 {
				break
			}
			end = cursor
		}
		for done < min(limit, total) {
			q.Lock()
			ds, next := q.holderPageLocked(h, after, end, min(128, limit-done))
			v := q.repair.devices[h]
			q.Unlock()
			if !v.online {
				break
			}
			for _, d := range ds {
				var ok bool
				var err error
				if v.session == "" {
					ok, err = q.verifyS3(h, d)
				} else {
					ok, err = q.verifyOn(v.session, d)
				}
				if err == nil && !ok {
					q.Lock()
					pos := q.holderPositionLocked(h, d)
					valid := pos > 0 && pos <= end && q.repair.devices[h].session == v.session && q.uploading[d] == 0
					q.Unlock()
					if valid {
						bad++
						log.Printf("storage: copy of %.12s on %s is damaged or missing", d, h)
						q.deleteOn(h, d)
						q.dropHolder(d, h)
					}
				}
				done++
				q.Lock()
				st.Done, st.Found = done, bad
				if done%20 == 0 {
					q.notify()
				}
				q.Unlock()
			}
			q.Lock()
			if next == 0 {
				st.cursorName, st.cursor = names[(start+i+1)%len(names)], 0
			} else {
				st.cursorName, st.cursor = h, next
			}
			q.Unlock()
			if next == 0 {
				break
			}
			after = next
		}
	}
	q.Lock()
	st.Total = done
	st.Checked += done
	st.Bad += bad
	st.Last = now.Unix()
	st.Running, st.Finished = false, time.Now().Unix()
	q.notify()
	q.Unlock()
}

// verify answers VERIFY on the agent: the copy matches its name.
func (s *storer) verify(digest string) string {
	f, err := os.Open(filepath.Join(s.dir, digest))
	if err != nil {
		return "MISSING"
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "BAD"
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return "BAD"
	}
	return "OK"
}

/* Draining and balancing */

func (q *queue) setDrain(name string, on bool) (any, error) {
	if !safeName.MatchString(name) {
		return nil, bad("Некорректное имя устройства")
	}
	db := q.database
	db.Agents = maps.Clone(q.Agents)
	if db.Agents == nil {
		db.Agents = map[string]AgentSettings{}
	}
	a := db.Agents[name]
	a.Drain = on
	a.Maintenance, a.MaintenanceUntil = false, 0
	db.Agents[name] = a
	err := q.save(db)
	q.kickStorage()
	return true, err
}

// balanceJobs moves a few chunks from the fullest device to the emptiest
// when their fill differs by more than a fifth. Called with q locked.
func (q *queue) balanceJobs() (from string, digests []string) {
	type dev struct {
		name string
		fill float64
	}
	stored := q.storedBy()
	var devs []dev
	for _, p := range q.nodes {
		if p.Storage && p.DiskMiB > 0 && !q.Agents[p.Name].Drain && !q.Paused[p.Name] {
			devs = append(devs, dev{p.Name, float64(stored[p.Name]) / float64(q.storageMiB(p.Node))})
		}
	}
	if len(devs) < 2 {
		return "", nil
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].fill > devs[j].fill })
	full, empty := devs[0], devs[len(devs)-1]
	if full.fill-empty.fill < 0.2 || q.machineOf(full.name) == q.machineOf(empty.name) {
		return "", nil
	}
	page, next := q.holderPageLocked(full.name, q.repair.balance[full.name], 0, repairPage)
	q.repair.balance[full.name] = next
	for _, d := range page {
		b := q.Blobs[d]
		if len(digests) >= 4 {
			break
		}
		need, used := q.catalog.need(d)
		if !used || len(b.Holders) != need.replicas || !slices.Contains(b.Holders, full.name) || slices.Contains(b.Holders, empty.name) || need.owner != "" && !q.Shared[empty.name] {
			continue
		}
		// The emptiest computer must not hold this chunk already.
		if slices.ContainsFunc(b.Holders, func(h string) bool {
			v := q.repair.devices[h]
			return !v.online || v.drain || q.checking[v.session] || v.machine == q.repair.devices[empty.name].machine
		}) {
			continue
		}
		// Nor may the copies end up in fewer places.
		if after := append(slices.DeleteFunc(slices.Clone(b.Holders), func(h string) bool { return h == full.name }), empty.name); q.liveSites(after) < min(q.liveSites(b.Holders), max(1, q.wantedSites(need.replicas))) {
			continue
		}
		digests = append(digests, d)
	}
	return full.name, digests
}

/* Import from a URL onto a device */

// importURL queues a fetch task: a storage device downloads the file and
// keeps its chunks; Main records them. For users the caller refuses a
// privateURL first, without the lock. Called with q locked.
func (q *queue) importURL(a fsRequest, viewer *string, now time.Time) (any, error) {
	u, err := url.Parse(a.Name)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, bad("Укажите адрес http:// или https://")
	}
	name, ok := cleanStorePath(a.Path)
	if !ok || name == "" {
		name = strings.TrimSuffix(pathBase(u.Path), "/")
		if name == "" || name == "." {
			name = u.Host
		}
		if dir, ok := cleanStorePath(a.To); ok && dir != "" {
			name = dir + "/" + name
		}
	}
	owner, _ := q.ownerFor(name, viewer)
	if !q.writable(owner, name, viewer) {
		return nil, bad("Нет доступа к папке")
	}
	replicas := a.Replicas
	if replicas == 0 {
		replicas = q.folderReplicas(owner, name)
	}
	t := Task{Kind: "fetch", Name: "Загрузка " + name, Input: a.Name, Resources: Resources{1, 128}, Timeout: 86400, Retries: 2,
		Owner: owner, Shared: owner != "", Root: name, Priority: 5}
	db := q.database
	j := Job{Task: t, ID: rand.Text(), Created: now.Unix(), State: "pending", Index: replicas} // Index carries the copies
	db.Jobs = append(slices.Clone(q.Jobs), j)
	return j, q.save(db)
}

func pathBase(p string) string {
	if i := strings.LastIndex(strings.TrimSuffix(p, "/"), "/"); i >= 0 {
		return strings.TrimSuffix(p, "/")[i+1:]
	}
	return strings.TrimSuffix(p, "/")
}

// fetchInto downloads a URL into chunks kept by this agent, cutting at line
// breaks like an upload, and reports them to Main.
func fetchInto(ctx context.Context, j Job, base, key string, node Node, out io.Writer) error {
	if blobDir == "" {
		return errors.New("хранение на устройстве отключено")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", j.Input, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("источник ответил %s", resp.Status)
	}
	chunk := chunkSize(resp.ContentLength, 0)
	type part struct {
		Digest, IV string
		Size       int64
	}
	var parts []part
	br := bufio.NewReaderSize(resp.Body, 1<<20)
	for {
		// Each chunk is encrypted with a key Main issues for it alone.
		ck, civ, err := fetchChunkKey(ctx, base, key, node, j)
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp(blobDir, ".put-*")
		if err != nil {
			return err
		}
		h := sha256.New()
		w := cipher.StreamWriter{S: ctrAt(ck, civ, 0), W: io.MultiWriter(tmp, h)}
		n, err := io.CopyN(w, br, chunk)
		if err == nil {
			// Finish the line so no line is split between chunks.
			line, lerr := br.ReadSlice('\n')
			for lerr == bufio.ErrBufferFull && len(line) > 0 {
				w.Write(line)
				n += int64(len(line))
				line, lerr = br.ReadSlice('\n')
			}
			w.Write(line)
			n += int64(len(line))
			if lerr != nil && lerr != io.EOF {
				err = lerr
			}
		} else if err == io.EOF {
			err = nil
		}
		tmp.Close()
		if err != nil {
			os.Remove(tmp.Name())
			return err
		}
		if n == 0 {
			os.Remove(tmp.Name())
			break
		}
		d := hex.EncodeToString(h.Sum(nil))
		if err := os.Rename(tmp.Name(), filepath.Join(blobDir, d)); err != nil {
			return err
		}
		parts = append(parts, part{d, hex.EncodeToString(civ), n})
		fmt.Fprintf(out, "часть %d: %.1f МиБ\n", len(parts), float64(n)/(1<<20))
		if len(parts) > maxChunks {
			return errors.New("файл делится больше чем на 512 частей")
		}
		if _, err := br.Peek(1); err == io.EOF {
			break
		}
	}
	body, _ := json.Marshal(parts)
	req, err = http.NewRequestWithContext(ctx, "POST", base+"/storage/imported?job="+url.QueryEscape(j.ID), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Orbita-Name", node.Name)
	req.Header.Set("X-Orbita-Session", node.Session)
	r2, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer r2.Body.Close()
	if r2.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(r2.Body, 300))
		return errors.New(strings.TrimSpace(string(msg)))
	}
	return nil
}

// receiveImported records the chunks a device fetched for a task.
func (q *queue) receiveImported(w http.ResponseWriter, r *http.Request, key string) {
	var parts []struct {
		Digest, IV string
		Size       int64
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&parts) != nil || len(parts) == 0 || len(parts) > maxChunks {
		http.Error(w, "Некорректный список кусков", 400)
		return
	}
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	defer q.Unlock()
	j, ok := q.find(r.URL.Query().Get("job"))
	p := q.nodes[session]
	if !ok || j.Kind != "fetch" || j.State != "pending" || q.leases[j.ID].Owner != session || p.Key != key {
		http.Error(w, "Нет такой задачи", http.StatusForbidden)
		return
	}
	f := StoredFile{ID: rand.Text(), Name: j.Root, Owner: j.Owner, Replicas: max(1, j.Index), Created: time.Now().Unix(), Encrypted: true}
	var total int64
	for _, x := range parts {
		if v, ok := issuedIVs.Load(x.IV); x.IV != "" && (!ok || v != j.ID) {
			http.Error(w, "Ключ куска выдан не для этой задачи", 400)
			return
		}
		if !blobName.MatchString(x.Digest) || x.Size <= 0 {
			http.Error(w, "Некорректный кусок", 400)
			return
		}
		total += x.Size
	}
	if total > q.storageLimit(j.Owner) {
		http.Error(w, "Превышен лимит хранилища учётной записи", 400)
		return
	}
	db := q.database
	for _, x := range parts {
		b := db.pendingBlob(x.Digest)
		if b.Created == 0 {
			b = Blob{Size: x.Size, Created: time.Now().Unix()}
		}
		if !slices.Contains(b.Holders, p.Name) {
			b.Holders = append(slices.Clone(b.Holders), p.Name)
		}
		b.Freed = false
		if x.IV != "" {
			b.IV, b.PerChunk = x.IV, true
		} else {
			f.Encrypted = false // an older agent: re-encrypted later
		}
		db.stageBlob(x.Digest, &b)
		f.Chunks = append(f.Chunks, x.Digest)
		f.Sizes = append(f.Sizes, x.Size)
		f.Size += x.Size
	}
	q.commitFile(&db, f)
	if err := q.save(db); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	q.kickStorage()
	writeReply(w, map[string]string{"File": f.ID}, nil)
}

// changedNow wakes live panels from code that does not hold the lock.
func (q *queue) changedNow() {
	q.Lock()
	q.notify()
	q.Unlock()
}

/* Maintenance: a device or bucket away for a while */

// resting reports whether a holder is in maintenance now. Called with q
// locked.
func (q *queue) resting(holder string) bool {
	on, until := false, int64(0)
	if t, ok := q.s3TargetOf(holder); ok {
		on, until = t.Maintenance, t.MaintenanceUntil
	} else {
		a := q.Agents[holder]
		on, until = a.Maintenance, a.MaintenanceUntil
	}
	return on && (until == 0 || time.Now().Unix() < until)
}

// setMaintenance starts maintenance for hours (0: until turned off) or ends
// it. The holder is a device name or "s3:" and a bucket name. Called with q
// locked.
func (q *queue) setMaintenance(holder string, on bool, hours int) (any, error) {
	if hours < 0 || hours > 24*90 {
		return nil, bad("Срок обслуживания — до 90 дней")
	}
	until := int64(0)
	if on && hours > 0 {
		until = time.Now().Add(time.Duration(hours) * time.Hour).Unix()
	}
	db := q.database
	if t, ok := q.s3TargetOf(holder); ok {
		db.S3Targets = slices.Clone(q.S3Targets)
		for i := range db.S3Targets {
			if db.S3Targets[i].ID == t.ID {
				db.S3Targets[i].Maintenance, db.S3Targets[i].MaintenanceUntil = on, until
			}
		}
	} else {
		if !safeName.MatchString(holder) {
			return nil, bad("Некорректное имя устройства")
		}
		db.Agents = maps.Clone(q.Agents)
		if db.Agents == nil {
			db.Agents = map[string]AgentSettings{}
		}
		a := db.Agents[holder]
		a.Maintenance, a.MaintenanceUntil = on, until
		db.Agents[holder] = a
	}
	err := q.save(db)
	q.kickStorage()
	return true, err
}
