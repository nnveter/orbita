package main

// Output files. A program writes files into the folder named by
// CLUSTER_OUTPUT (in a container: /output, or the paths a TES task lists).
// After a successful run the agent sends them to storage through Main,
// which records them on the task. Results are thus not limited by the size
// of the standard output.

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	outputInBox = "/output"
)

// OutputFile is a file a task left in storage.
type OutputFile struct {
	Name string // relative to the task's output folder
	File string // ID of the stored file
	Size int64
	Part int `json:",omitempty"`
	// Run is the attempt that sent it (runMark).
	Run string `json:",omitempty"`
}

var outputName = regexp.MustCompile(`^[^\x00-\x1f\\:*?"<>|]{1,200}$`)

// cleanOutputName accepts a relative path with forward slashes.
func cleanOutputName(n string) (string, bool) {
	n = strings.Trim(path.Clean("/"+n), "/")
	if n == "" || n == "." || !outputName.MatchString(n) || strings.Contains(n, "..") {
		return "", false
	}
	return n, true
}

/* Agent */

// uploadOutputs sends every file of dir to Main for the task.
func uploadOutputs(ctx context.Context, base, key string, node Node, j Job, dir string, sent []string, run *runner) error {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range files {
		rel, _ := filepath.Rel(dir, p)
		if slices.Contains(sent, filepath.ToSlash(rel)) {
			continue // the program had it sent already
		}
		if run != nil {
			run.sentBytes(p)
		}
		if err := uploadOutput(ctx, base, key, node, j, filepath.ToSlash(rel), p); err != nil {
			return fmt.Errorf("файл результата %s: %w", rel, err)
		}
	}
	return nil
}

func uploadOutput(ctx context.Context, base, key string, node Node, j Job, name, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	info, _ := f.Stat()
	job := j.ID
	if j.Caps != nil && j.Caps.Bucket {
		if done, err := sendToBucket(ctx, base, key, node, job, name, f, info.Size()); done {
			return err
		}
	}
	for try := 0; ; try++ {
		again, err := sendOutput(ctx, base, key, node, job, name, f, info.Size())
		if !again || try == 3 || ctx.Err() != nil {
			return err
		}
	}
}

// sendOutput sends a file through Main; again tells that its name in a bucket
// was taken meanwhile and the next try gets another.
func sendOutput(ctx context.Context, base, key string, node Node, job, name string, f io.ReaderAt, size int64) (again bool, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/storage/output?job="+url.QueryEscape(job)+"&name="+url.QueryEscape(name), io.NewSectionReader(f, 0, size))
	if err != nil {
		return false, err
	}
	req.ContentLength = size
	if size == 0 {
		req.Body = http.NoBody
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Orbita-Name", node.Name)
	req.Header.Set("X-Orbita-Session", node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return resp.StatusCode == http.StatusConflict, errors.New(strings.TrimSpace(string(msg)))
	}
	return false, nil
}

// collectOutputs copies the files a TES task names from their mounted
// folders into the output folder.
func collectOutputs(mounts map[string]string, paths []string, dir string) error {
	for _, p := range paths {
		host := mounts[path.Dir(p)]
		if host == "" {
			continue
		}
		src := filepath.Join(host, path.Base(p))
		info, err := os.Stat(src)
		if err != nil {
			return fmt.Errorf("выходной файл %s не создан", p)
		}
		if info.IsDir() {
			if err := os.CopyFS(filepath.Join(dir, path.Base(p)), os.DirFS(src)); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, path.Base(p)), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

/* Main */

// receiveOutput stores an output file of a leased task.
func (q *queue) receiveOutput(w http.ResponseWriter, r *http.Request, key string) {
	if r.URL.Query().Get("said") == "1" {
		q.receiveSaid(w, r, key)
		return
	}
	o, code, err := q.placeOutput(r, key, r.ContentLength)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	out, err := q.upload(r.Context(), r.Body, o.file, chunkSize(r.ContentLength, 0), o.limit)
	if errors.Is(err, errAppeared) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := q.addOutput(o, out); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	writeReply(w, map[string]string{"File": out.ID}, nil)
}

// outputPlace is where a file of a run goes, and for which attempt.
type outputPlace struct {
	job, name, owner, mark string
	file                   StoredFile
	limit                  int64
}

// placeOutput checks that a device may send a file of a run and finds its
// place in the storage.
func (q *queue) placeOutput(r *http.Request, key string, size int64) (outputPlace, int, error) {
	query := r.URL.Query()
	id := query.Get("job")
	name, ok := cleanOutputName(query.Get("name"))
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	defer q.Unlock()
	j, found := q.find(id)
	if !ok || !found || j.State != "pending" || q.leases[id].Owner != session || q.nodes[session].Key != key {
		return outputPlace{}, http.StatusForbidden, errors.New("Задача не найдена или имя файла недопустимо")
	}
	if err := pluginOutputs(j); err != nil {
		return outputPlace{}, http.StatusForbidden, err
	}
	root := j
	if j.Parent != "" {
		root, _ = q.find(j.Parent)
	}
	// An earlier attempt of this run left the file: the new one counts, or the
	// result would not match what the program says about it.
	q.dropEarlier(root.ID, j, name)
	owner := j.Owner
	stored := outputPath(root, j, name)
	if owner != "" { // a folder shared for writing belongs to another
		owner, _ = q.ownerFor(stored, &j.Owner)
	}
	o := outputPlace{job: id, name: name, owner: session, mark: runMark(j), limit: q.storageLimit(owner)}
	t, bucket := q.bucketAt(owner, stored)
	if !bucket && (o.limit <= 0 || size > o.limit) {
		return o, http.StatusBadRequest, errors.New("Превышен лимит хранилища учётной записи")
	}
	if !q.writable(owner, stored, &j.Owner) && j.Owner != "" || q.readOnly(owner, stored) {
		return o, http.StatusForbidden, errReadOnly
	}
	if bucket && t.Replace {
		stored = q.freeInBucket(root, j, stored)
	} else if j.PerFile || j.Spec != "" || bucket { // a copy of a slow part must not hide its files
		stored = uniqueName(q.Files, owner, stored)
	}
	o.file = StoredFile{ID: randomID(), Name: stored, Owner: owner, Replicas: q.folderReplicas(owner, stored), Created: time.Now().Unix(), trial: root.Trial}
	return o, 0, nil
}

// freeInBucket lets a new result replace one of an earlier run, as repeating
// a pipeline should, but neither a file of the same task nor what the run
// reads: a bucket has no versions to go back to. Called with q locked.
func (q *queue) freeInBucket(root, j Job, stored string) string {
	if q.placed == nil {
		q.placed = map[string]placedName{}
	}
	now := time.Now()
	taken := func(name string) bool {
		if p, ok := q.placed[name]; ok && p.job != j.ID && now.Sub(p.at) < time.Hour {
			return true // on its way there
		}
		i := q.liveFile(q.Files, "", name)
		if i < 0 {
			return false
		}
		id := q.Files[i].ID
		mine := func(a Attachment) bool { return a.File == id }
		return slices.ContainsFunc(root.Outputs, func(o OutputFile) bool { return o.File == id }) || slices.ContainsFunc(j.Attach, mine) || slices.ContainsFunc(root.Attach, mine) ||
			j.Slice != nil && j.Slice.File == id
	}
	name, ext := stored, path.Ext(stored)
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(stored, ext), i, ext)
	}
	if len(q.placed) > 10000 {
		maps.DeleteFunc(q.placed, func(_ string, p placedName) bool { return now.Sub(p.at) > time.Hour })
	}
	q.placed[name] = placedName{j.ID, now}
	return name
}

type placedName struct {
	job string
	at  time.Time
}

// addOutput adds a stored file to the results of its task.
func (q *queue) addOutput(o outputPlace, out StoredFile) error {
	q.Lock()
	defer q.Unlock()
	delete(q.placed, out.Name)
	now, ok := q.find(o.job)
	if !ok || now.State != "pending" || q.leases[o.job].Owner != o.owner || runMark(now) != o.mark {
		// Another attempt has won meanwhile: the file belongs to nothing.
		db := q.database
		if out.Remote == nil {
			q.removeFiles(&db, func(f StoredFile) bool { return f.ID == out.ID })
			q.logErr(q.save(db))
		} else if q.deleteObjects(&db, []StoredFile{out}, time.Now()) == nil {
			q.logErr(q.save(db))
		}
		return errors.New("Запуск уже завершён или выполняется на другом устройстве")
	}
	db := q.edit()
	if i := q.position(now.root()); i >= 0 {
		x := db.touch(i)
		x.Outputs = append(x.Outputs, OutputFile{Name: o.name, File: out.ID, Size: out.Size, Part: now.Index, Run: o.mark})
	}
	q.logErr(q.save(db))
	q.kickStorage()
	return nil
}

// dropEarlier forgets the file of this name that the same run sent before.
// Called with q locked.
func (q *queue) dropEarlier(root string, j Job, name string) {
	i := q.position(root)
	old := func(o OutputFile) bool {
		return o.Part == j.Index && o.Name == name && (o.Run == "" && j.Spec == "" || strings.HasPrefix(o.Run, j.ID+"#"))
	}
	if i < 0 || !slices.ContainsFunc(q.Jobs[i].Outputs, old) {
		return
	}
	db := q.edit()
	gone := map[string]bool{}
	db.touch(i).Outputs = slices.DeleteFunc(slices.Clone(q.Jobs[i].Outputs), func(o OutputFile) bool {
		gone[o.File] = gone[o.File] || old(o)
		return old(o)
	})
	db.Files = q.Files
	q.dropResults(&db, gone)
	q.logErr(q.save(db))
}

// dropResults deletes files of attempts that do not count, from buckets too
// when the connection lets it. Called with q locked.
func (q *queue) dropResults(db *database, gone map[string]bool) {
	var objects []StoredFile
	for id := range gone {
		if f := q.storedFile(id); gone[id] && f != nil && f.Remote != nil {
			objects = append(objects, *f)
		}
	}
	if len(objects) > 0 && q.deleteObjects(db, objects, time.Now()) != nil {
		for _, f := range objects { // not allowed to delete: they stay
			gone[f.ID] = false
		}
	}
	q.removeFiles(db, func(f StoredFile) bool { return gone[f.ID] })
}

func randomID() string { return rand.Text() }
