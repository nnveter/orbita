package main

// Isolation of programs that run without a container. The agent starts them
// through itself: "cluster isolate" takes away what a task does not need and
// becomes the program. Landlock, a part of the kernel, then lets the program
// and everything it starts
//
//   - write only to the folders of the task, the temporary folder and devices;
//   - read anything but the agent's own files, keys and private folders of
//     the user (~/.ssh and the like);
//   - look into or trace no process outside the task.
//
// An agent that runs as root also gives the program another user without any
// rights over the system.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// isolation is what "cluster isolate" receives as its first argument.
type isolation struct {
	Path     string   // the program
	Write    []string // folders of the task
	Read     []string `json:",omitempty"` // read in spite of Hide
	Hide     []string // protected folders and files
	UID, GID int      `json:",omitempty"` // 0: as the agent
	Groups   []int    `json:",omitempty"`
}

const (
	taskUID = 61234 // of programs under an agent of root, unless ORBITA_TASK_USER names one

	fsExecute  = unix.LANDLOCK_ACCESS_FS_EXECUTE
	fsReadFile = unix.LANDLOCK_ACCESS_FS_READ_FILE
	fsReadDir  = unix.LANDLOCK_ACCESS_FS_READ_DIR
	fsWriteAll = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SYM
	fsRefer    = 1 << 13 // since version 2
	fsTruncate = 1 << 14 // since version 3
	// Rights that make sense for a file; the others belong to folders.
	fsOfFile = fsExecute | fsReadFile | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | fsTruncate

	scopeAbstractSocket, scopeSignal = 1, 2 // since version 6
)

func landlockVersion() int {
	v, _, e := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if e != 0 {
		return 0
	}
	return int(v)
}

// isolating says whether programs are isolated: "on" refuses to run them
// where it is impossible, "auto" runs them as before.
var isolating struct {
	mode string
	why  string // why it does not work, "" when it does
}

// setIsolation reads ORBITA_ISOLATION and tells Main how programs run here.
func setIsolation() string {
	isolating.mode = os.Getenv("ORBITA_ISOLATION")
	if isolating.mode != "on" && isolating.mode != "auto" {
		isolating.mode = ""
		return "off"
	}
	if os.Geteuid() == 0 {
		// The user of the tasks passes through the folder of the agent to its
		// own. What lies there is hidden from it by Landlock.
		syscall.Umask(0o022)
		for _, sub := range []string{".", "tmp", "code", "tools", "build-cache", "volumes"} {
			if info, err := os.Stat(workDir(sub)); err == nil {
				os.Chmod(workDir(sub), info.Mode().Perm()|0o111)
			}
		}
	}
	if landlockVersion() < 1 {
		isolating.why = "ядро не поддерживает Landlock"
	} else if err := probeIsolation(); err != nil {
		isolating.why = err.Error()
		if os.Geteuid() == 0 && strings.Contains(isolating.why, "denied") {
			isolating.why = "рабочая папка " + realPath(workRoot) + " закрыта для пользователя задач. Укажите другую, например -work-dir /var/lib/orbita-agent"
		}
	}
	if isolating.why != "" {
		log.Printf("programs outside containers are not isolated: %s", isolating.why)
		return "failed"
	}
	log.Print("programs outside containers are isolated")
	return "on"
}

func probeIsolation() error {
	dir, err := os.MkdirTemp(workDir("tmp"), "probe-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command("sh", "-c", "echo fine > "+filepath.Join(dir, "x"))
	cmd.Env = cleanEnviron()
	if err := wrapIsolated(cmd, nil, []string{dir}); err != nil {
		return err
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, clip(strings.TrimSpace(string(out)), 300))
	}
	return nil
}

// isolate makes cmd run isolated. write are the folders it works in, read
// those of the agent it may look into.
func isolate(cmd *exec.Cmd, read []string, write ...string) error {
	if isolating.mode == "" || isolating.why != "" && isolating.mode == "auto" {
		return nil
	}
	if isolating.why != "" {
		return environmentError{errors.New("программа не запущена: изоляция недоступна на устройстве: " + isolating.why)}
	}
	return wrapIsolated(cmd, read, write)
}

// beforeIsolated lets tests open their temporary folders.
var beforeIsolated = func() {}

func wrapIsolated(cmd *exec.Cmd, read, write []string) error {
	beforeIsolated()
	if cmd.Err != nil {
		return nil // the start itself will tell
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	x := isolation{Path: cmd.Path, Hide: hiddenPaths(self)}
	if !filepath.IsAbs(x.Path) { // relative to the folder of the program
		if x.Path, err = filepath.Abs(filepath.Join(cmd.Dir, x.Path)); err != nil {
			return err
		}
	}
	for _, d := range write {
		if d == "" {
			continue
		}
		if d, err = filepath.Abs(d); err != nil {
			return err
		}
		if real, e := filepath.EvalSymlinks(d); e == nil {
			d = real
		}
		x.Write = append(x.Write, d)
	}
	for _, d := range append([]string{filepath.Join(workRoot, "tools")}, read...) {
		if d != "" {
			x.Read = append(x.Read, realPath(d))
		}
	}
	if os.Geteuid() == 0 {
		x.UID, x.GID, x.Groups = taskUser()
		for _, d := range x.Write {
			if err := giveTo(d, x.UID, x.GID); err != nil {
				return err
			}
		}
	}
	b, err := json.Marshal(x)
	if err != nil {
		return err
	}
	cmd.Args = append([]string{self, "isolate", string(b), "--"}, cmd.Args...)
	cmd.Path = self
	return nil
}

func realPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// hiddenPaths are what a program must not read: the files of the agent and
// keys the user keeps in the home folder.
func hiddenPaths(self string) []string {
	hide := []string{realPath(workRoot), "/etc/orbita", "/root", self + ".trial"}
	for _, n := range []string{"run.sh", "start.sh", "agent.env", "agent.log", "agent.log.1"} { // of the installer, with the key
		hide = append(hide, filepath.Join(filepath.Dir(self), n))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "/" && home != "/root" {
		for _, n := range []string{".ssh", ".gnupg", ".aws", ".azure", ".config", ".docker", ".kube", ".netrc", ".git-credentials", ".npmrc", ".pypirc", ".orbita", ".orbita-agent", ".bash_history", ".mozilla", ".password-store"} {
			hide = append(hide, filepath.Join(realPath(home), n))
		}
	}
	for _, p := range filepath.SplitList(os.Getenv("ORBITA_ISOLATION_HIDE")) {
		if p != "" {
			hide = append(hide, realPath(p))
		}
	}
	return slices.DeleteFunc(hide, func(p string) bool { _, err := os.Lstat(p); return err != nil })
}

func taskUser() (uid, gid int, groups []int) {
	uid, gid = taskUID, taskUID
	if name := os.Getenv("ORBITA_TASK_USER"); name != "" {
		if u, err := user.Lookup(name); err == nil {
			a, _ := strconv.Atoi(u.Uid)
			b, _ := strconv.Atoi(u.Gid)
			if a != 0 {
				uid, gid = a, b
			}
		} else {
			log.Printf("ORBITA_TASK_USER: %v", err)
		}
	}
	for _, name := range []string{"video", "render"} { // video cards
		if g, err := user.LookupGroup(name); err == nil {
			if n, err := strconv.Atoi(g.Gid); err == nil && n != 0 {
				groups = append(groups, n)
			}
		}
	}
	return uid, gid, groups
}

// giveTo makes a folder of the task belong to its user. Links are not
// followed, so a task cannot have the files of others given to it, and a
// folder that is his already is not walked again.
func giveTo(dir string, uid, gid int) error {
	var device uint64
	if st, err := os.Lstat(dir); err == nil {
		if s, ok := st.Sys().(*syscall.Stat_t); ok {
			if int(s.Uid) == uid {
				return nil
			}
			device = uint64(s.Dev)
		}
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil // the last, as a mark that all is done
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if s, ok := info.Sys().(*syscall.Stat_t); ok {
			if d.IsDir() && uint64(s.Dev) != device {
				return filepath.SkipDir // a mounted folder of the storage
			}
			if s.Nlink > 1 && !d.IsDir() {
				return nil // a file shared with the cache of the agent
			}
		}
		return os.Lchown(p, uid, gid)
	})
	if err != nil {
		return err
	}
	return os.Lchown(dir, uid, gid)
}

/* The program that becomes the task */

func isolateCLI(args []string) {
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "orbita: isolation:", err)
		os.Exit(126)
	}
	if len(args) < 3 || args[1] != "--" {
		fail(errors.New("for the agent only"))
	}
	var x isolation
	if err := json.Unmarshal([]byte(args[0]), &x); err != nil {
		fail(err)
	}
	// Landlock and capabilities belong to a thread, and the thread that
	// starts the program passes its own on.
	runtime.LockOSThread()
	if err := x.enter(); err != nil {
		fail(err)
	}
	if err := syscall.Exec(x.Path, args[2:], os.Environ()); err != nil {
		if errors.Is(err, syscall.ENOEXEC) { // a script without a first line
			err = syscall.Exec("/bin/sh", append([]string{"sh", x.Path}, args[3:]...), os.Environ())
		}
		fmt.Fprintf(os.Stderr, "orbita: %s: %v\n", x.Path, err)
		os.Exit(127)
	}
}

func (x *isolation) enter() error {
	rules, err := x.rules()
	if err != nil {
		return err
	}
	defer unix.Close(rules)
	if x.UID != 0 {
		if err := syscall.Setgroups(x.Groups); err != nil {
			return fmt.Errorf("groups: %w", err)
		}
		if err := syscall.Setresgid(x.GID, x.GID, x.GID); err != nil {
			return fmt.Errorf("group: %w", err)
		}
		if err := syscall.Setresuid(x.UID, x.UID, x.UID); err != nil { // the capabilities go with it
			return fmt.Errorf("user: %w", err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if _, _, e := syscall.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rules), 0, 0); e != 0 {
		return fmt.Errorf("landlock: %w", e)
	}
	return nil
}

// rules are made while the folders can still be opened.
func (x *isolation) rules() (int, error) {
	version := landlockVersion()
	if version < 1 {
		return 0, errors.New("the kernel has no Landlock")
	}
	read := uint64(fsExecute | fsReadFile | fsReadDir)
	all := read | fsWriteAll
	if version >= 2 {
		all |= fsRefer
	}
	if version >= 3 {
		all |= fsTruncate
	}
	attr := struct{ fs, net, scoped uint64 }{fs: all}
	size := unsafe.Sizeof(attr.fs)
	if version >= 6 {
		attr.scoped, size = scopeAbstractSocket|scopeSignal, unsafe.Sizeof(attr)
	}
	fd, _, e := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if e != 0 {
		return 0, fmt.Errorf("landlock: %w", e)
	}
	allow := func(path string, access uint64) error {
		f, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil // gone or closed to us: then to the program too
		}
		defer unix.Close(f)
		var st unix.Stat_t
		if unix.Fstat(f, &st) == nil && st.Mode&unix.S_IFMT != unix.S_IFDIR {
			access &= fsOfFile
		}
		// The kernel's structure is packed: 8 bytes, then 4.
		var rule [12]byte
		*(*uint64)(unsafe.Pointer(&rule[0])) = access & all
		*(*int32)(unsafe.Pointer(&rule[8])) = int32(f)
		if _, _, e := syscall.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); e != 0 {
			return fmt.Errorf("landlock %s: %w", path, e)
		}
		return nil
	}
	// Names may be seen anywhere: programs look around on their way.
	if err := allow("/", fsReadDir); err != nil {
		return 0, err
	}
	for _, p := range visible("/", x.Hide) {
		if err := allow(p, read); err != nil {
			return 0, err
		}
	}
	for _, p := range x.Read {
		if err := allow(p, read); err != nil {
			return 0, err
		}
	}
	for _, root := range []string{"/dev", "/proc", "/tmp", "/var/tmp"} {
		for _, p := range visible(root, x.Hide) {
			if err := allow(p, all); err != nil {
				return 0, err
			}
		}
	}
	for _, p := range x.Write {
		if err := allow(p, all); err != nil {
			return 0, err
		}
	}
	return int(fd), nil
}

func within(p, folder string) bool { return folder == "/" || under(p, folder) }

// visible covers root without the hidden paths: root itself when nothing is
// hidden below, else its entries one by one.
func visible(root string, hide []string) []string {
	if slices.ContainsFunc(hide, func(h string) bool { return within(root, h) }) {
		return nil
	}
	if !slices.ContainsFunc(hide, func(h string) bool { return within(h, root) }) {
		return []string{root}
	}
	list, _ := os.ReadDir(root)
	var out []string
	for _, e := range list {
		p := filepath.Join(root, e.Name())
		if e.Type()&fs.ModeSymlink != 0 {
			continue // what it leads to has a rule of its own
		}
		out = append(out, visible(p, hide)...)
	}
	return out
}
