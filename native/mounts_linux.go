package main

import (
	"context"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// canMount checks that FUSE is there and allowed.
func canMount(bool) (bool, string) {
	if runtime.GOOS == "android" {
		return false, "в Android папки готовятся копией"
	}
	f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		return false, "нет доступа к /dev/fuse"
	}
	f.Close()
	if os.Geteuid() != 0 {
		for _, name := range []string{"fusermount3", "fusermount"} {
			if _, err := exec.LookPath(name); err == nil {
				return true, ""
			}
		}
		return false, "не установлен fusermount3"
	}
	return true, ""
}

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func unmountUnder(dir string) {
	b, _ := os.ReadFile("/proc/self/mounts")
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 2 && strings.HasPrefix(f[2], "fuse") && strings.HasPrefix(f[1], dir+"/") {
			if syscall.Unmount(f[1], syscall.MNT_DETACH) != nil {
				exec.Command("fusermount3", "-u", "-z", f[1]).Run()
			}
		}
	}
}

const mountBlock = 1 << 20

// storeFS is a folder of the storage as it was at the start, with the changes
// this run makes.
type storeFS struct {
	api   mountAPI
	ctx   context.Context
	stage string // files being written
	mu    sync.Mutex
	cache map[blockKey][]byte
	order []blockKey
	err   error // the first failed save
}

type blockKey struct {
	id string
	n  int64
}

// block reads one block of a file through a small cache, with the next one
// read ahead by the kernel's own requests.
func (s *storeFS) block(id string, n int64) ([]byte, error) {
	k := blockKey{id, n}
	s.mu.Lock()
	if b, ok := s.cache[k]; ok {
		s.mu.Unlock()
		return b, nil
	}
	s.mu.Unlock()
	var b []byte
	var err error
	for try := range 4 {
		if b, err = s.api.read(s.ctx, id, n*mountBlock, mountBlock); err == nil || s.ctx.Err() != nil {
			break
		}
		time.Sleep(time.Duration(try+1) * 500 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.order) >= 64 {
		delete(s.cache, s.order[0])
		s.order = s.order[1:]
	}
	s.cache[k] = b
	s.order = append(s.order, k)
	return b, nil
}

type dirNode struct {
	fs.Inode
	s   *storeFS
	rel string
}

type fileNode struct {
	fs.Inode
	s    *storeFS
	mu   sync.Mutex
	rel  string
	file remoteFile
	// local is the copy being written, "" while the file is as stored.
	local string
	dirty bool
	open  int
}

var (
	_ fs.NodeCreater   = (*dirNode)(nil)
	_ fs.NodeMkdirer   = (*dirNode)(nil)
	_ fs.NodeUnlinker  = (*dirNode)(nil)
	_ fs.NodeRmdirer   = (*dirNode)(nil)
	_ fs.NodeRenamer   = (*dirNode)(nil)
	_ fs.NodeGetattrer = (*dirNode)(nil)
	_ fs.NodeSetattrer = (*dirNode)(nil)
	_ fs.NodeGetattrer = (*fileNode)(nil)
	_ fs.NodeSetattrer = (*fileNode)(nil)
	_ fs.NodeOpener    = (*fileNode)(nil)
	_ fs.NodeReader    = (*fileNode)(nil)
	_ fs.NodeWriter    = (*fileNode)(nil)
	_ fs.NodeFlusher   = (*fileNode)(nil)
	_ fs.NodeFsyncer   = (*fileNode)(nil)
	_ fs.NodeReleaser  = (*fileNode)(nil)
)

func (d *dirNode) mode() uint32 {
	if d.s.api.m.Write {
		return 0o777
	}
	return 0o555
}

func (d *dirNode) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = fuse.S_IFDIR | d.mode()
	return 0
}

func (d *dirNode) Setattr(ctx context.Context, h fs.FileHandle, _ *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	return d.Getattr(ctx, h, out)
}

func (d *dirNode) join(name string) string { return path.Join(d.rel, name) }

func (d *dirNode) newFile(ctx context.Context, name string, f remoteFile) *fs.Inode {
	return d.NewPersistentInode(ctx, &fileNode{s: d.s, rel: d.join(name), file: f}, fs.StableAttr{Mode: fuse.S_IFREG})
}

func (d *dirNode) newDir(ctx context.Context, name string) *fs.Inode {
	return d.NewPersistentInode(ctx, &dirNode{s: d.s, rel: d.join(name)}, fs.StableAttr{Mode: fuse.S_IFDIR})
}

func (d *dirNode) Create(ctx context.Context, name string, flags, _ uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if !d.s.api.m.Write {
		return nil, nil, 0, syscall.EROFS
	}
	if _, ok := cleanStorePath(d.join(name)); !ok {
		return nil, nil, 0, syscall.EINVAL
	}
	n := d.newFile(ctx, name, remoteFile{})
	f := n.Operations().(*fileNode)
	if e := f.edit(true); e != 0 {
		return nil, nil, 0, e
	}
	f.dirty, f.open = true, 1 // an empty file is a file too
	d.AddChild(name, n, true)
	f.attr(&out.Attr)
	return n, nil, fuse.FOPEN_DIRECT_IO, 0
}

func (d *dirNode) Mkdir(ctx context.Context, name string, _ uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if !d.s.api.m.Write {
		return nil, syscall.EROFS
	}
	out.Mode = fuse.S_IFDIR | 0o777
	return d.newDir(ctx, name), 0 // the storage knows folders by their files
}

func (d *dirNode) Rmdir(_ context.Context, name string) syscall.Errno {
	if !d.s.api.m.Write {
		return syscall.EROFS
	}
	if c := d.GetChild(name); c != nil && len(c.Children()) > 0 {
		return syscall.ENOTEMPTY
	}
	return 0
}

func (d *dirNode) Unlink(_ context.Context, name string) syscall.Errno {
	if !d.s.api.m.Write {
		return syscall.EROFS
	}
	c := d.GetChild(name)
	if c == nil {
		return syscall.ENOENT
	}
	f, ok := c.Operations().(*fileNode)
	if !ok {
		return syscall.EISDIR
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.file.ID != "" {
		resp, err := d.s.api.call(d.s.ctx, "POST", "remove", map[string][]string{"file": {f.file.ID}}, nil, 0, "")
		if err != nil {
			return syscall.EIO
		}
		resp.Body.Close()
	}
	f.dirty, f.file = false, remoteFile{}
	return 0
}

func (d *dirNode) Rename(_ context.Context, name string, to fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	if !d.s.api.m.Write {
		return syscall.EROFS
	}
	dest, ok := to.(*dirNode)
	c := d.GetChild(name)
	if !ok || c == nil || flags != 0 {
		return syscall.EINVAL
	}
	f, ok := c.Operations().(*fileNode)
	if !ok {
		return syscall.EXDEV // programs then copy and delete
	}
	rel := dest.join(newName)
	if _, ok := cleanStorePath(rel); !ok {
		return syscall.EINVAL
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.file.ID != "" {
		resp, err := d.s.api.call(d.s.ctx, "POST", "move", map[string][]string{"file": {f.file.ID}, "path": {rel}}, nil, 0, "")
		if err != nil {
			return syscall.EIO
		}
		resp.Body.Close()
	}
	f.rel = rel
	return 0
}

func (f *fileNode) attr(a *fuse.Attr) {
	a.Mode = fuse.S_IFREG | 0o444
	if f.s.api.m.Write {
		a.Mode = fuse.S_IFREG | 0o666
	}
	a.Size, a.Mtime = uint64(f.file.Size), uint64(f.file.Modified)
	if f.local != "" {
		if info, err := os.Stat(f.local); err == nil {
			a.Size, a.Mtime = uint64(info.Size()), uint64(info.ModTime().Unix())
		}
	}
	a.Blocks = (a.Size + 511) / 512
}

func (f *fileNode) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attr(&out.Attr)
	return 0
}

func (f *fileNode) Setattr(_ context.Context, _ fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	f.mu.Lock()
	defer f.mu.Unlock()
	if size, ok := in.GetSize(); ok {
		if !f.s.api.m.Write {
			return syscall.EROFS
		}
		if e := f.edit(size == 0); e != 0 {
			return e
		}
		if os.Truncate(f.local, int64(size)) != nil {
			return syscall.EIO
		}
		f.dirty = true
		if f.open == 0 {
			if e := f.save(); e != 0 {
				return e
			}
		}
	}
	f.attr(&out.Attr)
	return 0
}

// edit makes a local copy to write into.
func (f *fileNode) edit(empty bool) syscall.Errno {
	if f.local != "" {
		return 0
	}
	t, err := os.CreateTemp(f.s.stage, "file-*")
	if err != nil {
		return syscall.EIO
	}
	t.Close()
	if !empty && f.file.ID != "" {
		api := f.s.api
		if err := api.fetch(f.s.ctx, f.file, t.Name()); err != nil {
			os.Remove(t.Name())
			return syscall.EIO
		}
	}
	f.local = t.Name()
	return 0
}

func (f *fileNode) Open(_ context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 {
		if !f.s.api.m.Write {
			return nil, 0, syscall.EROFS
		}
		if e := f.edit(flags&syscall.O_TRUNC != 0); e != 0 {
			return nil, 0, e
		}
		if flags&syscall.O_TRUNC != 0 {
			os.Truncate(f.local, 0)
			f.dirty = true
		}
	}
	f.open++
	if f.local == "" {
		return nil, fuse.FOPEN_KEEP_CACHE, 0
	}
	return nil, fuse.FOPEN_DIRECT_IO, 0
}

func (f *fileNode) Read(_ context.Context, _ fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	f.mu.Lock()
	local, file := f.local, f.file
	f.mu.Unlock()
	if local != "" {
		h, err := os.Open(local)
		if err != nil {
			return nil, syscall.EIO
		}
		defer h.Close()
		n, _ := h.ReadAt(dest, off)
		return fuse.ReadResultData(dest[:n]), 0
	}
	n := 0
	for n < len(dest) && off < file.Size {
		b, err := f.s.block(file.ID, off/mountBlock)
		if err != nil {
			f.s.api.r.sys("Чтение %s прервано: %v", f.rel, err)
			return nil, syscall.EIO
		}
		at := off % mountBlock
		if at >= int64(len(b)) {
			break
		}
		k := copy(dest[n:], b[at:])
		n += k
		off += int64(k)
	}
	return fuse.ReadResultData(dest[:n]), 0
}

func (f *fileNode) Write(_ context.Context, _ fs.FileHandle, data []byte, off int64) (uint32, syscall.Errno) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.local == "" {
		return 0, syscall.EBADF
	}
	h, err := os.OpenFile(f.local, os.O_WRONLY, 0)
	if err != nil {
		return 0, syscall.EIO
	}
	defer h.Close()
	n, err := h.WriteAt(data, off)
	f.dirty = true
	if err != nil {
		return uint32(n), syscall.ENOSPC
	}
	return uint32(n), 0
}

// save sends a changed file to the storage. The program learns about a
// failure from close, as with a network drive.
func (f *fileNode) save() syscall.Errno {
	if !f.dirty {
		return 0
	}
	out, err := f.s.api.put(f.s.ctx, f.rel, f.local)
	if err != nil {
		f.s.api.r.sys("Файл %s не сохранён: %v", f.rel, err)
		f.s.mu.Lock()
		if f.s.err == nil {
			f.s.err = err
		}
		f.s.mu.Unlock()
		return syscall.EIO
	}
	f.file, f.dirty = out, false
	return 0
}

func (f *fileNode) Flush(context.Context, fs.FileHandle) syscall.Errno {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.save()
}
func (f *fileNode) Fsync(context.Context, fs.FileHandle, uint32) syscall.Errno { return 0 }

func (f *fileNode) Release(context.Context, fs.FileHandle) syscall.Errno {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open--; f.open <= 0 {
		f.open = 0
		if e := f.save(); e != 0 {
			return e
		}
		if f.local != "" && !f.dirty {
			os.Remove(f.local)
			f.local = ""
		}
	}
	return 0
}

// mount opens the folder at dir until the returned function is called.
func (a mountAPI) mount(ctx context.Context, dir string) (func(bool) error, error) {
	list, err := a.list(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	stage, err := os.MkdirTemp(a.r.dir, "stage-*")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &storeFS{api: a, ctx: ctx, stage: stage, cache: map[blockKey][]byte{}}
	root := &dirNode{s: s}
	second := time.Second
	server, err := fs.Mount(dir, root, &fs.Options{EntryTimeout: &second, AttrTimeout: &second, MountOptions: fuse.MountOptions{
		AllowOther: os.Geteuid() == 0, FsName: "orbita", Name: "orbita", MaxReadAhead: 4 << 20, DirectMountStrict: false, DirectMount: os.Geteuid() == 0,
		Options: map[bool][]string{true: nil, false: {"ro"}}[a.m.Write]},
		OnAdd: func(ctx context.Context) {
			for _, f := range list {
				at := root
				parts := strings.Split(f.Path, "/")
				for _, p := range parts[:len(parts)-1] {
					c := at.GetChild(p)
					if c == nil {
						c = at.newDir(ctx, p)
						at.AddChild(p, c, false)
					}
					next, ok := c.Operations().(*dirNode)
					if !ok {
						break // a file and a folder of one name
					}
					at = next
				}
				name := parts[len(parts)-1]
				at.AddChild(name, at.newFile(ctx, name, f), true)
			}
		}})
	if err != nil {
		cancel()
		return nil, err
	}
	return func(ok bool) error {
		err := server.Unmount()
		if err != nil { // a process still sits there; let go of it anyway
			unmountUnder(filepath.Dir(dir))
		}
		cancel()
		os.RemoveAll(stage)
		s.mu.Lock()
		defer s.mu.Unlock()
		if ok && s.err != nil {
			return s.err
		}
		return nil
	}, nil
}
