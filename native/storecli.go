package main

// Command line for the storage: cluster storage ls | put | get | mv | cp |
// rm | mkdir | sync | import | link. Paths in storage are like
// logs/2026/access.log; uploads resume where they stopped, downloads too.

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const storageUsage = `cluster storage COMMAND [flags]

  ls [FOLDER] [-r]                  folders and files; -r lists everything below
  put LOCAL... [-to FOLDER]         upload files or folders; resumes after a break
  get REMOTE [LOCAL]                download a file or a folder; resumes after a break
  mv REMOTE... DEST                 move or rename
  cp REMOTE... DEST                 copy (the copy shares the chunks)
  rm REMOTE... [-purge]             to the trash; -purge deletes for good
  mkdir FOLDER
  sync LOCAL -to FOLDER [-delete]   upload new and changed files; -delete trashes the rest
  import URL [-to FOLDER] [-name NAME]   a storage device downloads the file itself
  link REMOTE [-days 7] [-password P]    a public link to a file or folder

Common flags: -server https://main (or CLUSTER_SERVER), -replicas N, -chunk MiB.
The key is CLUSTER_ADMIN_TOKEN: the administrator's or a user's key.`

// storageCLI runs a storage command.
func storageCLI(args []string) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "help" {
		fmt.Println(storageUsage)
		return
	}
	cmd := args[0]
	f := flag.NewFlagSet("storage "+cmd, flag.ExitOnError)
	f.Usage = func() { fmt.Fprintln(os.Stderr, storageUsage) }
	base := f.String("server", env("CLUSTER_SERVER", "http://127.0.0.1:8080"), "Main origin")
	to := f.String("to", "", "folder in storage")
	name := f.String("name", "", "name in storage")
	replicas := f.Int("replicas", 0, "copies on different computers (default: as the folder)")
	chunk := f.Int("chunk", 0, "part size in MiB (default: as the cluster settings)")
	recursive := f.Bool("r", false, "list everything below the folder")
	purge := f.Bool("purge", false, "delete for good instead of the trash")
	del := f.Bool("delete", false, "sync: trash files that are not in the local folder")
	days := f.Int("days", 7, "link: days the link works, 0 without an end")
	password := f.String("password", "", "link: password")
	pos := parseMixed(f, args[1:])
	u, err := url.Parse(strings.TrimRight(*base, "/"))
	if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && localHost(u.Hostname())) {
		log.Fatal("use https://host, or http:// only for this computer")
	}
	c := storeClient{base: u.String(), key: token("ADMIN"), replicas: *replicas, chunk: *chunk}
	need := func(n int, what string) {
		if len(pos) < n {
			log.Fatalf("storage %s: %s\n\n%s", cmd, what, storageUsage)
		}
	}
	switch cmd {
	case "ls":
		folder := ""
		if len(pos) > 0 {
			folder = cleanRemote(pos[0])
		}
		err = c.ls(folder, *recursive)
	case "put":
		need(1, "set files or folders to upload")
		for _, p := range pos {
			if err = c.putPath(p, cleanRemote(*to), *name); err != nil {
				break
			}
		}
	case "get":
		need(1, "set the file or folder to download")
		local := ""
		if len(pos) > 1 {
			local = pos[1]
		}
		err = c.get(cleanRemote(pos[0]), local)
	case "mv", "cp":
		need(2, "set what to move and where")
		action := map[string]string{"mv": "move", "cp": "copy"}[cmd]
		err = c.relocate(action, pos[:len(pos)-1], cleanRemote(pos[len(pos)-1]))
	case "rm":
		need(1, "set what to delete")
		err = c.remove(pos, *purge)
	case "mkdir":
		need(1, "set the folder")
		err = c.fs(fsRequest{Action: "mkdir", Path: cleanRemote(pos[0])})
	case "sync":
		need(1, "set the local folder")
		err = c.sync(pos[0], cleanRemote(*to), *del)
	case "import":
		need(1, "set the address")
		var out Job
		path := ""
		if *name != "" {
			path = strings.Trim(cleanRemote(*to)+"/"+*name, "/")
		}
		err = call(c.base, "storage/import", c.key, fsRequest{Name: pos[0], To: cleanRemote(*to), Path: path, Replicas: c.replicas}, &out)
		if err == nil {
			fmt.Printf("queued as task %s: a storage device downloads the file\n", out.ID)
		}
	case "link":
		need(1, "set the file or folder")
		err = c.link(cleanRemote(pos[0]), *days, *password)
	default:
		log.Fatalf("unknown command %q\n\n%s", cmd, storageUsage)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// parseMixed parses flags that may stand between the arguments and returns
// the arguments.
func parseMixed(f *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		f.Parse(args)
		args = f.Args()
		if len(args) == 0 {
			return pos
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func cleanRemote(p string) string {
	return strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
}

type storeClient struct {
	base, key       string
	replicas, chunk int
	listing         *storeListing
}

type storeListing struct {
	Files   []fileView
	Folders []folderView
}

func (c *storeClient) list() (*storeListing, error) {
	if c.listing == nil {
		var out storeListing
		if err := call(c.base, "storage/files", c.key, struct{}{}, &out); err != nil {
			return nil, err
		}
		c.listing = &out
	}
	return c.listing, nil
}

// file finds a live file by its path.
func (c *storeClient) file(p string) (fileView, bool) {
	l, err := c.list()
	if err != nil {
		return fileView{}, false
	}
	for _, f := range l.Files {
		if f.Deleted == 0 && f.Name == p {
			return f, true
		}
	}
	return fileView{}, false
}

// under lists live files below a folder.
func (c *storeClient) under(folder string) []fileView {
	l, err := c.list()
	if err != nil {
		return nil
	}
	var out []fileView
	for _, f := range l.Files {
		if f.Deleted == 0 && under(f.Name, folder) {
			out = append(out, f)
		}
	}
	return out
}

func (c *storeClient) isFolder(p string) bool {
	if p == "" {
		return true
	}
	if len(c.under(p)) > 0 {
		if _, isFile := c.file(p); !isFile {
			return true
		}
	}
	l, _ := c.list()
	for _, d := range l.Folders {
		if d.Path == p {
			return true
		}
	}
	return false
}

func (c *storeClient) fs(r fsRequest) error {
	var out any
	c.listing = nil
	return call(c.base, "storage/fs", c.key, r, &out)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

/* ls */

func (c *storeClient) ls(folder string, recursive bool) error {
	l, err := c.list()
	if err != nil {
		return err
	}
	if folder != "" && !c.isFolder(folder) {
		if f, ok := c.file(folder); ok {
			fmt.Printf("%-10s  %s  %d parts  copies %d/%d  %s\n", humanSize(f.Size), time.Unix(f.Created, 0).Format("2006-01-02 15:04"), f.Chunks, f.Copies, f.Replicas, f.Name)
			return nil
		}
		return fmt.Errorf("%s: no such file or folder", folder)
	}
	prefix := ""
	if folder != "" {
		prefix = folder + "/"
	}
	dirs := map[string]int64{}
	var files []fileView
	for _, f := range l.Files {
		if f.Deleted != 0 || !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(f.Name, prefix)
		if i := strings.Index(rest, "/"); i >= 0 && !recursive {
			dirs[rest[:i]] += f.Size
			continue
		}
		files = append(files, f)
	}
	for _, d := range l.Folders {
		if rest, ok := strings.CutPrefix(d.Path, prefix); ok && rest != "" && (recursive || !strings.Contains(rest, "/")) {
			if _, seen := dirs[strings.SplitN(rest, "/", 2)[0]]; !seen && !recursive {
				dirs[rest] = 0
			}
		}
	}
	names := make([]string, 0, len(dirs))
	for d := range dirs {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		fmt.Printf("%-10s  %-16s  %s/\n", humanSize(dirs[d]), "folder", d)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, f := range files {
		fmt.Printf("%-10s  %-16s  %s\n", humanSize(f.Size), time.Unix(f.Created, 0).Format("2006-01-02 15:04"), strings.TrimPrefix(f.Name, prefix))
	}
	if len(names)+len(files) == 0 {
		fmt.Println("(empty)")
	}
	return nil
}

/* put */

// putPath uploads a file, or a folder with everything in it.
func (c *storeClient) putPath(local, folder, name string) error {
	info, err := os.Stat(local)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if name == "" {
			name = filepath.Base(local)
		}
		return c.upload(local, strings.Trim(folder+"/"+name, "/"))
	}
	root := filepath.Base(filepath.Clean(local))
	if name != "" {
		root = name
	}
	return filepath.WalkDir(local, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(local, p)
		return c.upload(p, strings.Trim(folder+"/"+root+"/"+filepath.ToSlash(rel), "/"))
	})
}

// upload sends one file through a resumable session: after a broken
// connection it asks Main how much arrived and continues from there.
func (c *storeClient) upload(local, remote string) error {
	file, err := os.Open(local)
	if err != nil {
		return err
	}
	defer file.Close()
	info, _ := file.Stat()
	size := info.Size()
	var session struct{ ID string }
	if err := call(c.base, "storage/session", c.key, fsRequest{Path: remote, Size: size, Replicas: c.replicas}, &session); err != nil {
		return fmt.Errorf("%s: %w", remote, err)
	}
	var sent atomic.Int64
	var shown atomic.Bool
	start := time.Now()
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				n := sent.Load()
				shown.Store(true)
				fmt.Fprintf(os.Stderr, "\r%s: %s of %s, %.1f MiB/s   ", remote, humanSize(n), humanSize(size), float64(n)/(1<<20)/max(0.1, time.Since(start).Seconds()))
			}
		}
	}()
	for attempt := 0; ; attempt++ {
		var state struct{ Committed int64 }
		err := call(c.base, "storage/session-state", c.key, fsRequest{Name: session.ID}, &state)
		if err == nil {
			sent.Store(state.Committed)
			err = c.sendFrom(file, session.ID, state.Committed, size, &sent)
		}
		if err == nil {
			if shown.Load() {
				fmt.Fprintf(os.Stderr, "\r%s\r", strings.Repeat(" ", 80))
			}
			fmt.Printf("%-10s  %s\n", humanSize(size), remote)
			c.listing = nil
			return nil
		}
		var refused bad
		if errors.As(err, &refused) || attempt >= 8 {
			return fmt.Errorf("%s: %w", remote, err)
		}
		wait := time.Duration(min(30, 1<<attempt)) * time.Second
		fmt.Fprintf(os.Stderr, "\n%s: %v; continuing in %s\n", remote, err, wait)
		time.Sleep(wait)
	}
}

func (c *storeClient) sendFrom(file *os.File, session string, offset, size int64, sent *atomic.Int64) error {
	q := url.Values{"session": {session}, "offset": {strconv.FormatInt(offset, 10)}}
	if c.chunk > 0 {
		q.Set("chunk", strconv.Itoa(c.chunk))
	}
	body := &countingReader{io.NewSectionReader(file, offset, size-offset), sent}
	sent.Store(offset)
	req, err := http.NewRequest("POST", c.base+"/storage/upload?"+q.Encode(), body)
	if err != nil {
		return err
	}
	req.ContentLength = size - offset
	req.Header.Set("Authorization", "Bearer "+c.key)
	askLang(req.Header)
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode == 200:
		return nil
	case resp.StatusCode == 400 || resp.StatusCode == 403:
		return bad(strings.TrimSpace(string(msg)))
	}
	return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
}

/* get */

// get downloads a file, or a folder into a local folder of the same name.
func (c *storeClient) get(remote, local string) error {
	if f, ok := c.file(remote); ok {
		if local == "" {
			local = path.Base(remote)
		} else if st, err := os.Stat(local); err == nil && st.IsDir() {
			local = filepath.Join(local, path.Base(remote))
		}
		return c.download(f, local)
	}
	if !c.isFolder(remote) {
		return fmt.Errorf("%s: no such file or folder", remote)
	}
	if local == "" {
		local = path.Base(remote)
		if remote == "" {
			local = "storage"
		}
	}
	files := c.under(remote)
	if len(files) == 0 {
		return os.MkdirAll(local, 0o755)
	}
	for _, f := range files {
		rel := strings.TrimPrefix(strings.TrimPrefix(f.Name, remote), "/")
		if err := c.download(f, filepath.Join(local, filepath.FromSlash(rel))); err != nil {
			return err
		}
	}
	return nil
}

// download fetches a file into local through a ".part" file, continuing a
// partial one with a range request.
func (c *storeClient) download(f fileView, local string) error {
	if st, err := os.Stat(local); err == nil && st.Size() == f.Size {
		fmt.Printf("%-10s  %s (already here)\n", humanSize(f.Size), local)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return err
	}
	part := local + ".part"
	for attempt := 0; ; attempt++ {
		var link struct{ URL string }
		if err := call(c.base, "storage/link", c.key, fsRequest{IDs: []string{f.ID}}, &link); err != nil {
			return err
		}
		err := c.fetch(c.base+link.URL, part, f.Size)
		if err == nil {
			if err := os.Rename(part, local); err != nil {
				return err
			}
			fmt.Printf("%-10s  %s\n", humanSize(f.Size), local)
			return nil
		}
		if attempt >= 8 {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		wait := time.Duration(min(30, 1<<attempt)) * time.Second
		fmt.Fprintf(os.Stderr, "%s: %v; continuing in %s\n", f.Name, err, wait)
		time.Sleep(wait)
	}
}

func (c *storeClient) fetch(address, part string, size int64) error {
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	have, _ := out.Seek(0, io.SeekEnd)
	if have > size {
		out.Truncate(0)
		have, _ = out.Seek(0, io.SeekStart)
	}
	if have == size {
		return nil
	}
	req, err := http.NewRequest("GET", address, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		out.Truncate(0)
		out.Seek(0, io.SeekStart)
	default:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(msg))
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		return err
	}
	if st, _ := out.Stat(); st.Size() != size {
		return fmt.Errorf("received %s of %s", humanSize(st.Size()), humanSize(size))
	}
	return nil
}

/* mv, cp, rm */

// relocate moves or copies sources. Into an existing folder they keep their
// names; a single source to a new path is also renamed.
func (c *storeClient) relocate(action string, sources []string, dest string) error {
	into := c.isFolder(dest) || len(sources) > 1
	for _, s := range sources {
		src := cleanRemote(s)
		folder, base := dest, ""
		if !into {
			folder, base = parentOf(dest), path.Base(dest)
		}
		if base == path.Base(src) {
			base = ""
		}
		f, isFile := c.file(src)
		if !isFile && !c.isFolder(src) {
			return fmt.Errorf("%s: no such file or folder", src)
		}
		if !isFile && action == "copy" && parentOf(src) == folder {
			return fmt.Errorf("%s: copy a folder into another folder", src)
		}
		before := map[string]bool{}
		for _, x := range c.under(folder) {
			before[x.ID] = true
		}
		r := fsRequest{Action: action, To: folder}
		if isFile {
			r.IDs = []string{f.ID}
		} else {
			r.Folders = []string{src}
		}
		if parentOf(src) != folder || action == "copy" {
			if err := c.fs(r); err != nil {
				return err
			}
		}
		if base != "" {
			// The name changes too. A moved file keeps its ID; a copy is
			// the file that was not there before.
			target := ""
			if isFile && action == "move" {
				target = f.ID
			} else if isFile {
				for _, x := range c.under(folder) {
					if !before[x.ID] && parentOf(x.Name) == folder {
						target = x.ID
					}
				}
			}
			var err error
			if target != "" {
				err = c.fs(fsRequest{Action: "rename", IDs: []string{target}, Name: base})
			} else if !isFile {
				err = c.fs(fsRequest{Action: "rename", Folders: []string{strings.Trim(folder+"/"+path.Base(src), "/")}, Name: base})
			}
			if err != nil {
				return err
			}
		}
		final := path.Base(src)
		if base != "" {
			final = base
		}
		fmt.Printf("%s -> %s\n", src, strings.Trim(folder+"/"+final, "/"))
	}
	return nil
}

func (c *storeClient) remove(paths []string, purge bool) error {
	var ids, folders []string
	for _, p := range paths {
		p = cleanRemote(p)
		if f, ok := c.file(p); ok {
			ids = append(ids, f.ID)
		} else if p != "" && c.isFolder(p) {
			folders = append(folders, p)
			for _, f := range c.under(p) {
				ids = append(ids, f.ID)
			}
		} else {
			return fmt.Errorf("%s: no such file or folder", p)
		}
	}
	if err := c.fs(fsRequest{Action: "delete", IDs: ids, Folders: folders}); err != nil {
		return err
	}
	if purge && len(ids) > 0 {
		if err := c.fs(fsRequest{Action: "purge", IDs: ids}); err != nil {
			return err
		}
	}
	verb := "moved to the trash"
	if purge {
		verb = "deleted"
	}
	fmt.Printf("%d files %s\n", len(ids), verb)
	return nil
}

/* sync */

// sync uploads files that are missing or differ in size and, with del,
// trashes files the local folder no longer has.
func (c *storeClient) sync(local, folder string, del bool) error {
	remote := map[string]fileView{}
	for _, f := range c.under(folder) {
		remote[strings.TrimPrefix(strings.TrimPrefix(f.Name, folder), "/")] = f
	}
	seen := map[string]bool{}
	uploaded := 0
	err := filepath.WalkDir(local, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(local, p)
		rel = filepath.ToSlash(rel)
		seen[rel] = true
		info, err := d.Info()
		if err != nil {
			return err
		}
		if f, ok := remote[rel]; ok && f.Size == info.Size() {
			return nil
		}
		uploaded++
		return c.upload(p, strings.Trim(folder+"/"+rel, "/"))
	})
	if err != nil {
		return err
	}
	var gone []string
	for rel := range remote {
		if !seen[rel] {
			gone = append(gone, strings.Trim(folder+"/"+rel, "/"))
		}
	}
	sort.Strings(gone)
	if del && len(gone) > 0 {
		if err := c.remove(gone, false); err != nil {
			return err
		}
	}
	fmt.Printf("uploaded %d, unchanged %d", uploaded, len(seen)-uploaded)
	if len(gone) > 0 {
		if del {
			fmt.Printf(", trashed %d", len(gone))
		} else {
			fmt.Printf(", %d only in storage (use -delete to trash them)", len(gone))
		}
	}
	fmt.Println()
	return nil
}

/* link */

func (c *storeClient) link(remote string, days int, password string) error {
	r := fsRequest{Replicas: days, Name: password}
	if f, ok := c.file(remote); ok {
		r.IDs = []string{f.ID}
	} else if c.isFolder(remote) {
		r.Folder = remote
	} else {
		return fmt.Errorf("%s: no such file or folder", remote)
	}
	var out struct{ URL string }
	if err := call(c.base, "storage/share-create", c.key, r, &out); err != nil {
		return err
	}
	fmt.Println(c.base + out.URL)
	return nil
}
