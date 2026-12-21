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
	"log"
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
	maxOutputFiles = 1000
	outputInBox    = "/output"
)

// OutputFile is a file a task left in storage.
type OutputFile struct {
	Name string // relative to the task's output folder
	File string // ID of the stored file
	Size int64
	Part int `json:",omitempty"`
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
func uploadOutputs(ctx context.Context, base, key string, node Node, j Job, dir string) error {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		if len(files) >= maxOutputFiles {
			return fmt.Errorf("в папке результата больше %d файлов", maxOutputFiles)
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range files {
		rel, _ := filepath.Rel(dir, p)
		if err := uploadOutput(ctx, base, key, node, j.ID, filepath.ToSlash(rel), p); err != nil {
			return fmt.Errorf("файл результата %s: %w", rel, err)
		}
	}
	return nil
}

func uploadOutput(ctx context.Context, base, key string, node Node, job, name, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	info, _ := f.Stat()
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/storage/output?job="+url.QueryEscape(job)+"&name="+url.QueryEscape(name), f)
	if err != nil {
		return err
	}
	req.ContentLength = info.Size()
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Orbita-Name", node.Name)
	req.Header.Set("X-Orbita-Session", node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return errors.New(strings.TrimSpace(string(msg)))
	}
	return nil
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
	query := r.URL.Query()
	id := query.Get("job")
	name, ok := cleanOutputName(query.Get("name"))
	session := r.Header.Get("X-Orbita-Session")
	q.Lock()
	j, found := q.find(id)
	valid := ok && found && j.State == "pending" && q.leases[id].Owner == session && q.nodes[session].Key == key
	root := j
	if valid && j.Parent != "" {
		root, _ = q.find(j.Parent)
	}
	count := len(root.Outputs)
	dup := slices.ContainsFunc(root.Outputs, func(o OutputFile) bool { return o.Part == j.Index && o.Name == name })
	limit := int64(1) << 62
	if valid && j.Owner != "" {
		if t := q.tenant(j.Owner); t != nil && t.StorageMiB != Unlimited {
			limit = int64(t.StorageMiB)<<20 - q.storageUsage(j.Owner)
		}
	}
	q.Unlock()
	if !valid {
		http.Error(w, "Нет такой задачи или имя файла недопустимо", http.StatusForbidden)
		return
	}
	if dup {
		io.Copy(io.Discard, r.Body) // a copy of a slow part sent it already
		writeReply(w, map[string]string{}, nil)
		return
	}
	if count >= maxOutputFiles*4 {
		http.Error(w, "Слишком много файлов результата", http.StatusBadRequest)
		return
	}
	if limit <= 0 || r.ContentLength > limit {
		http.Error(w, "Превышен лимит хранилища учётной записи", http.StatusBadRequest)
		return
	}
	folder := root.Name
	if folder == "" {
		folder = root.ID
	}
	if root.OutputDir != "" {
		folder = root.OutputDir
	}
	stored := folder + "/" + name
	if j.Parent != "" {
		stored = fmt.Sprintf("%s/part-%04d/%s", folder, j.Index, name)
	}
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	q.Lock()
	copies := q.folderReplicas(j.Owner, clip(stored, 200))
	q.Unlock()
	f := StoredFile{ID: randomID(), Name: clip(stored, 200), Owner: j.Owner, Replicas: copies, Created: time.Now().Unix()}
	out, err := q.upload(r.Context(), r.Body, f, chunkSize(r.ContentLength, 0), limit)
	if err != nil {
		if _, isBad := err.(bad); isBad && err.Error() == "Файл пуст" {
			out, err = q.emptyFile(f)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	q.Lock()
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	for i := range db.Jobs {
		if db.Jobs[i].ID == root.ID {
			db.Jobs[i].Outputs = append(db.Jobs[i].Outputs, OutputFile{Name: name, File: out.ID, Size: out.Size, Part: j.Index})
		}
	}
	err = q.save(db)
	q.Unlock()
	if err != nil {
		log.Print(err)
	}
	q.kickStorage()
	writeReply(w, map[string]string{"File": out.ID}, err)
}

// emptyFile records a file without chunks.
func (q *queue) emptyFile(f StoredFile) (StoredFile, error) {
	q.Lock()
	defer q.Unlock()
	db := q.database
	db.Files = append(slices.Clone(q.Files), f)
	return f, q.save(db)
}

func randomID() string { return rand.Text() }
