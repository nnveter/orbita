package main

// Folders of the storage inside a run. On Linux with FUSE a folder is opened
// as a file system: data is read when the program reads it. Elsewhere the
// files are prepared before the start and changed ones are sent back after a
// good end. Access lasts as long as the run holds its lease and covers only
// the folders the task names; writing needs a permission of its own.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const mountsInBox = "/mnt/orbita"

func (m MountSpec) name() string {
	if m.Path != "" && !strings.HasPrefix(m.Path, "/") {
		return m.Path
	}
	return path.Base(m.Folder)
}

/* Main */

// mountOf finds the folder a request names among those of the task.
func mountOf(j Job, folder string) (MountSpec, bool) {
	i := slices.IndexFunc(j.Mounts, func(m MountSpec) bool { return m.Folder == folder })
	if i < 0 {
		return MountSpec{}, false
	}
	return j.Mounts[i], true
}

func (q *queue) mountAgent(w http.ResponseWriter, r *http.Request, what string, j Job) {
	query := r.URL.Query()
	m, ok := mountOf(j, query.Get("folder"))
	if !ok {
		http.Error(w, "Эта папка не подключена к задаче", http.StatusForbidden)
		return
	}
	sees := func(f *StoredFile) bool { return j.sees(q, m, f) }
	rc := http.NewResponseController(w)
	target := func(rel string) (string, bool) {
		p, ok := cleanStorePath(rel)
		return m.Folder + "/" + p, ok && p != ""
	}
	switch what {
	case "run-files":
		all := func(yield func(remoteFile) bool) {
			q.Lock()
			files := q.Files
			seen := make([]bool, len(files))
			for i := range files {
				seen[i] = sees(&files[i]) && files[i].Name != m.Folder
			}
			q.Unlock()
			for i := range files {
				if f := &files[i]; seen[i] && !yield(remoteFile{strings.TrimPrefix(f.Name, m.Folder+"/"), f.ID, f.Size, f.modTime().Unix()}) {
					return
				}
			}
		}
		limit, _ := strconv.Atoi(query.Get("limit"))
		after, who := query.Get("after"), "run\x00"+j.ID+"\x00"+r.Header.Get("X-Orbita-Session")+"\x00"+m.Folder
		out := q.folderPage(who, after, limit, all)
		// A folder no longer shared with the owner of the task is not listed on.
		q.Lock()
		revoked := slices.ContainsFunc(out, func(x remoteFile) bool {
			f := q.storedFile(x.ID)
			return f != nil && f.live() && under(f.Name, m.Folder) && !sees(f)
		})
		q.Unlock()
		if revoked {
			q.dropFolderList(who)
			out = pageOf(after, pageLimit(limit), all)
		}
		writeReply(w, out, nil)
	case "run-file":
		q.Lock()
		var file StoredFile
		if f := q.storedFile(query.Get("file")); f != nil && sees(f) {
			file = *f
		}
		q.Unlock()
		if file.ID == "" {
			http.NotFound(w, r)
			return
		}
		rc.SetWriteDeadline(time.Time{})
		rd := q.openFile(file)
		defer rd.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, rd)
	case "run-put":
		name, ok := target(query.Get("path"))
		if !m.Write || !ok {
			http.Error(w, "Запись в эту папку не разрешена", http.StatusForbidden)
			return
		}
		viewer := &j.Owner
		q.Lock()
		owner, _ := q.ownerFor(name, viewer)
		allowed := q.writable(owner, name, viewer)
		copies, limit := q.folderReplicas(owner, name), q.storageLimit(owner)
		q.Unlock()
		if !allowed || limit <= 0 || r.ContentLength > limit {
			http.Error(w, "Нет права записи в папку или превышен лимит хранилища", http.StatusForbidden)
			return
		}
		rc.SetReadDeadline(time.Time{})
		f, err := q.upload(r.Context(), r.Body, StoredFile{ID: randomID(), Name: name, Owner: owner, Replicas: copies, Created: time.Now().Unix(), trial: j.Trial, exact: true}, chunkSize(r.ContentLength, 0), limit)
		if err == nil {
			q.kickStorage()
			q.Lock() // rules must know who made the file
			db := q.edit()
			if i := q.position(j.root()); i >= 0 {
				root := db.touch(i)
				root.Outputs = append(root.Outputs, OutputFile{Name: name, File: f.ID, Size: f.Size, Part: j.Index})
				q.logErr(q.save(db))
			}
			q.Unlock()
		}
		writeReply(w, remoteFile{ID: f.ID, Size: f.Size, Modified: f.Created}, err)
	case "run-remove", "run-move":
		q.Lock()
		defer q.Unlock()
		f := q.storedFile(query.Get("file"))
		if !m.Write || f == nil || !sees(f) || !q.writable(f.Owner, f.Name, &j.Owner) {
			http.Error(w, "Изменение этого файла не разрешено", http.StatusForbidden)
			return
		}
		if f.Remote != nil || func() bool {
			p, _ := target(query.Get("path"))
			_, ok := q.bucketAt(f.Owner, p)
			return what == "run-move" && ok
		}() {
			db := q.database
			var err error
			if what == "run-remove" {
				err = q.deleteObjects(&db, []StoredFile{*f}, time.Now())
			} else if name, ok := target(query.Get("path")); !ok {
				err = bad("Недопустимое имя")
			} else {
				err = q.sendToBuckets(&db, []transfer{{*f, name}}, true, time.Now())
			}
			if err == nil {
				err = q.save(db)
				q.kickStorage()
			}
			writeReply(w, true, err)
			return
		}
		if what == "run-remove" {
			db := q.database
			db.Files = slices.Clone(q.Files)
			for i := range db.Files {
				if db.Files[i].ID == f.ID {
					db.Files[i].Deleted = time.Now().Unix()
				}
			}
			writeReply(w, true, q.save(db))
			return
		}
		name, ok := target(query.Get("path"))
		if !ok {
			http.Error(w, "Недопустимое имя", http.StatusBadRequest)
			return
		}
		db := q.database
		db.Files = slices.Clone(q.Files)
		now := time.Now().Unix()
		for i := range db.Files {
			if x := &db.Files[i]; x.live() && x.Owner == f.Owner && x.Name == name && x.ID != f.ID {
				x.Superseded = now // replaced, as by a new upload
			}
		}
		for i := range db.Files {
			if db.Files[i].ID == f.ID {
				moveFile(db.Files, i, name)
				break
			}
		}
		writeReply(w, true, q.save(db))
	}
}

/* Agent */

// mountAPI reads and writes a folder of the storage for one run.
type mountAPI struct {
	r *runner
	m MountSpec
}

func (a mountAPI) call(ctx context.Context, method, what string, v url.Values, body io.Reader, size int64, rng string) (*http.Response, error) {
	if v == nil {
		v = url.Values{}
	}
	v.Set("job", a.r.j.ID)
	v.Set("folder", a.m.Folder)
	req, err := http.NewRequestWithContext(ctx, method, a.r.base+"/run/"+what+"?"+v.Encode(), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	req.Header.Set("Authorization", "Bearer "+a.r.key)
	req.Header.Set("X-Orbita-Name", a.r.node.Name)
	req.Header.Set("X-Orbita-Session", a.r.node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, networkError{err}
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		return nil, fmt.Errorf("папка %s: %s", a.m.Folder, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

func (a mountAPI) list(ctx context.Context) ([]remoteFile, error) {
	return allPages(func(after string) ([]remoteFile, error) {
		resp, err := a.call(ctx, "GET", "files", url.Values{"after": {after}, "limit": {fmt.Sprint(agentPage)}}, nil, 0, "")
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var out []remoteFile
		return out, json.NewDecoder(resp.Body).Decode(&out)
	})
}

// read returns up to n bytes of a file from an offset.
func (a mountAPI) read(ctx context.Context, id string, off, n int64) ([]byte, error) {
	resp, err := a.call(ctx, "GET", "file", url.Values{"file": {id}}, nil, 0, fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, n))
}

// ranged reads a file of the folder in ranges from the nearest place.
func (a mountAPI) ranged(ctx context.Context, f remoteFile) *rangeFile {
	x := a.r.attachedRange(ctx, Attachment{File: f.ID, Name: f.Path, Size: f.Size})
	x.whole = func(ctx context.Context, off, n int64) ([]byte, error) { return a.read(ctx, f.ID, off, n) }
	x.open = func(ctx context.Context, off int64) (io.ReadCloser, error) {
		resp, err := a.call(ctx, "GET", "file", url.Values{"file": {f.ID}}, nil, 0, fmt.Sprintf("bytes=%d-", off))
		if err != nil {
			return nil, err
		}
		return resp.Body, nil
	}
	return x
}

func (a mountAPI) put(ctx context.Context, rel, file string) (remoteFile, error) {
	f, err := os.Open(file)
	if err != nil {
		return remoteFile{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return remoteFile{}, err
	}
	a.r.net.out.Add(info.Size())
	resp, err := a.call(ctx, "POST", "put", url.Values{"path": {rel}}, f, info.Size(), "")
	if err != nil {
		return remoteFile{}, err
	}
	defer resp.Body.Close()
	var out remoteFile
	err = json.NewDecoder(resp.Body).Decode(&out)
	out.Path = rel
	return out, err
}

// place opens one folder at dir and returns how to close it. ok tells
// whether the run succeeded, so its changes count.
func (r *runner) place1(ctx context.Context, m MountSpec, dir string) (func(ok bool) error, error) {
	api := mountAPI{r, m}
	why := ""
	if m.Mode != "copy" {
		if can, no := canMount(true); can {
			drop, err := api.mount(ctx, dir)
			if err == nil {
				r.sys("Папка хранилища «%s» подключена%s", m.Folder, map[bool]string{true: " для чтения и записи", false: " для чтения"}[m.Write])
				return drop, nil
			}
			why = err.Error()
		} else {
			why = no
		}
		if m.Mode == "mount" {
			return nil, environmentError{fmt.Errorf("папку хранилища %s не удалось подключить: %s", m.Folder, why)}
		}
	}
	if why != "" {
		why = " (" + why + ")"
	}
	r.sys("Папка хранилища «%s» готовится копией%s: файлы загружаются до запуска%s", m.Folder, why, map[bool]string{true: ", изменённые отправятся после успешного завершения"}[m.Write])
	return api.copy(ctx, dir)
}

// copy prepares the files of a folder and sends changed ones back.
func (a mountAPI) copy(ctx context.Context, dir string) (func(bool) error, error) {
	list, err := a.list(ctx)
	if err != nil {
		return nil, err
	}
	total := int64(0)
	for _, f := range list {
		total += f.Size
	}
	if free, _ := freeDiskMiB(dir); int64(free) < total>>20+512 {
		return nil, environmentError{fmt.Errorf("для копии папки %s нужно %d МиБ, на диске устройства свободно %d", a.m.Folder, total>>20, free)}
	}
	was := map[string]localFile{}
	for _, f := range list {
		rel, ok := cleanOutputName(f.Path)
		if !ok {
			a.r.sys("Файл %s пропущен: такое имя недопустимо на этом устройстве", f.Path)
			continue
		}
		dest := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o777); err != nil {
			return nil, err
		}
		if err := a.fetch(ctx, f, dest); err != nil {
			return nil, err
		}
		info, err := os.Stat(dest)
		if err != nil {
			return nil, err
		}
		was[rel] = localFile{info.Size(), info.ModTime().UnixNano()}
	}
	return func(ok bool) error {
		if !ok || !a.m.Write {
			return nil
		}
		now, _, err := scanLocal(dir, nil)
		if err != nil {
			return err
		}
		for rel, f := range now {
			if was[rel] == f {
				continue
			}
			if _, err := a.put(ctx, rel, filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
				return err
			}
			a.r.sys("Файл %s/%s сохранён в хранилище", a.m.Folder, rel)
		}
		return nil
	}, nil
}

func (a mountAPI) fetch(ctx context.Context, f remoteFile, dest string) error {
	resp, err := a.call(ctx, "GET", "file", url.Values{"file": {f.ID}}, nil, 0, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o666)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, resp.Body)
	a.r.net.in.Add(n)
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil && n != f.Size {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return networkError{err}
	}
	if !a.m.Write {
		os.Chmod(dest, 0o444)
	}
	return nil
}

// mountAll opens every folder of the task under one root.
func (r *runner) mountAll(ctx context.Context) (dirs []string, drop func(bool) error, err error) {
	var drops []func(bool) error
	root := filepath.Join(r.dir, "mnt")
	drop = func(ok bool) error {
		var first error
		for _, d := range slices.Backward(drops) {
			if err := d(ok); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	seen := map[string]bool{}
	for i, m := range r.j.Mounts {
		name := m.name()
		if seen[name] {
			name += "-" + strconv.Itoa(i+1)
		}
		seen[name] = true
		dir := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(dir, 0o777); err != nil {
			drop(false)
			return nil, nil, err
		}
		os.Chmod(dir, 0o777)
		d, err := r.place1(ctx, m, dir)
		if err != nil {
			drop(false)
			return nil, nil, err
		}
		drops = append(drops, d)
		dirs = append(dirs, dir)
	}
	return dirs, drop, nil
}

func (r *runner) openMounts(ctx context.Context, cmd *exec.Cmd) (func(bool) error, error) {
	if len(r.j.Mounts) == 0 {
		return func(bool) error { return nil }, nil
	}
	dirs, drop, err := r.mountAll(ctx)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, "CLUSTER_MOUNTS="+filepath.Join(r.dir, "mnt"), "CLUSTER_MOUNT="+dirs[0])
	return drop, nil
}

func (r *runner) boxMounts(ctx context.Context) ([]string, func(bool) error, error) {
	if len(r.j.Mounts) == 0 {
		return nil, func(bool) error { return nil }, nil
	}
	dirs, drop, err := r.mountAll(ctx)
	if err != nil {
		return nil, nil, err
	}
	args := []string{"-e", "CLUSTER_MOUNTS=" + mountsInBox}
	for i, m := range r.j.Mounts {
		at := mountsInBox + "/" + filepath.Base(dirs[i])
		if strings.HasPrefix(m.Path, "/") {
			at = m.Path
		}
		mode := "ro"
		if m.Write {
			mode = "rw"
		}
		args = append(args, "-v", dirs[i]+":"+at+":"+mode)
		if i == 0 {
			args = append(args, "-e", "CLUSTER_MOUNT="+at)
		}
	}
	return args, drop, nil
}

// clearMounts closes what an agent that was killed left open.
func clearMounts(root string) {
	list, _ := filepath.Glob(filepath.Join(root, "ctl-*"))
	for _, dir := range list {
		info, err := os.Lstat(dir)
		if err != nil || time.Since(info.ModTime()) < time.Hour && fileExists(filepath.Join(dir, "progress")) && !abandoned(dir) {
			continue
		}
		unmountUnder(dir)
		os.RemoveAll(dir)
	}
}

// abandoned: the agent that made the folder no longer runs.
func abandoned(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "pid"))
	pid, e := strconv.Atoi(strings.TrimSpace(string(b)))
	return err == nil && e == nil && pid != os.Getpid() && !processAlive(pid)
}
