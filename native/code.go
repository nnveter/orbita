package main

// Programs and archives of projects of any size. They come to Main in parts
// and lie on its disk until the last one is there; memory holds a megabyte.
// POST /work/program?file=NAME&offset=N[&upload=ID][&done=1] takes the bytes
// from offset on and answers with the ID and what is kept so far; with done,
// with the module descriptions and projects refer to.

import (
	"archive/zip"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var uploadName = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// codeUpload is where the parts of a program gather. The owner is in the
// name, so nobody continues an upload of another.
func (q *queue) codeUpload(owner, id string) string {
	return q.file + ".program-" + digest([]byte("owner:" + owner))[:16] + "-" + id
}

type keptProgram struct {
	Upload       string `json:",omitempty"`
	Committed    int64  `json:",omitempty"`
	Module, File string `json:",omitempty"`
	Size         int64  `json:",omitempty"`
}

func (q *queue) receiveProgram(w http.ResponseWriter, r *http.Request, user string) {
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(time.Hour))
	rc.SetWriteDeadline(time.Now().Add(time.Hour))
	defer drainBody(r)
	v := r.URL.Query()
	id := v.Get("upload")
	offset, err := strconv.ParseInt(v.Get("offset"), 10, 64)
	if err != nil || offset < 0 || id == "" && offset != 0 || id != "" && !uploadName.MatchString(id) {
		writeReply(w, nil, bad("Некорректная часть программы"))
		return
	}
	flags := os.O_WRONLY
	if id == "" {
		id, flags = rand.Text(), os.O_WRONLY|os.O_CREATE|os.O_EXCL
	}
	name := q.codeUpload(user, id)
	defer lockEntry("program-" + id)()
	f, err := os.OpenFile(name, flags, 0o600)
	if err != nil {
		writeReply(w, nil, bad("Загрузка программы не найдена или устарела; повторите её с начала"))
		return
	}
	most := limits().ProgramMiB
	kept, err := func() (int64, error) {
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return 0, err
		}
		if offset > info.Size() {
			return 0, bad(fmt.Sprintf("Продолжите загрузку с байта %d", info.Size()))
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return 0, err
		}
		// What a broken connection left is kept: the sender goes on from there.
		n, err := io.Copy(f, io.LimitReader(r.Body, bytesOf(most)-offset+1))
		if offset+n > bytesOf(most) {
			return 0, tooLarge("Программа", most)
		}
		if offset+n < info.Size() {
			f.Truncate(offset + n)
		}
		return offset + n, err
	}()
	if err != nil {
		// A break leaves the parts for the sender to go on from. When the disk
		// is full nobody will, and the rest of Main needs the room.
		if isDiskFull(err) {
			os.Remove(name)
			err = bad("На сервере не хватает места для программы. Освободите место и повторите загрузку")
		} else if isBad(err) {
			os.Remove(name)
		}
		writeReply(w, nil, err)
		return
	}
	if v.Get("done") != "1" {
		writeReply(w, keptProgram{Upload: id, Committed: kept}, nil)
		return
	}
	defer os.Remove(name)
	if kept == 0 {
		writeReply(w, nil, bad("Файл программы пуст"))
		return
	}
	d, size, err := q.keepFile(name, user, most)
	file := cleanFile(v.Get("file"))
	if err == nil {
		q.Lock()
		err = q.holdModule(d, user, file, time.Now())
		q.Unlock()
	}
	writeReply(w, keptProgram{Module: d, File: file, Size: size}, err)
}

var errMainFull = bad("На диске сервера Main закончилось место. Освободите место и повторите попытку")

// drainBody reads what is left of a request that was refused early. A browser
// goes on sending, and closing the connection on it would lose the answer.
func drainBody(r *http.Request) {
	if r.Body != nil {
		io.Copy(io.Discard, io.LimitReader(r.Body, 4*programPart))
	}
}

// keepFile stores a program from the disk of Main.
func (q *queue) keepFile(file, owner string, mostMiB int) (string, int64, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return q.putBlob(f, owner, bytesOf(mostMiB))
}

// dropPrograms deletes uploads nobody has finished in a day.
func (q *queue) dropPrograms(now time.Time) {
	list, _ := filepath.Glob(q.file + ".program-*")
	for _, name := range list {
		if info, err := os.Stat(name); err == nil && now.Sub(info.ModTime()) > 24*time.Hour {
			os.Remove(name)
		}
	}
}

// takeCode gives the digest of a program that came inside a request, or was
// uploaded before by the same person. Called without the lock.
func (q *queue) takeCode(binary []byte, module, user string) (string, error) {
	if module != "" {
		q.Lock()
		defer q.Unlock()
		if !q.hasModule(module) || user != "" && !q.knowsModule(module, user) {
			return "", bad("Загруженный архив не найден; загрузите его заново")
		}
		return module, nil
	}
	if len(binary) > maxInline {
		return "", bad("Архив больше 32 МиБ передаётся частями; обновите страницу или клиент")
	}
	q.Lock()
	defer q.Unlock()
	return digest(binary), q.keepModule(binary)
}

// openZip gives a stored program as an archive: it goes to the disk first,
// for an archive is read from its end.
func (q *queue) openZip(module string) (*zip.Reader, func(), error) {
	rd, _, err := q.openModule(module)
	if err != nil {
		return nil, nil, err
	}
	defer rd.Close()
	f, err := os.CreateTemp(filepath.Dir(q.file), filepath.Base(q.file)+".zip-*")
	if err != nil {
		return nil, nil, err
	}
	drop := func() { f.Close(); os.Remove(f.Name()) }
	size, err := io.Copy(f, rd)
	if err != nil {
		drop()
		return nil, nil, err
	}
	z, err := zip.NewReader(f, size)
	if err != nil {
		drop()
		return nil, nil, err
	}
	return z, drop, nil
}

/* Repositories */

// limitedFile refuses what goes past a limit.
type limitedFile struct {
	f     *os.File
	left  int64
	limit int
}

func (l *limitedFile) Write(p []byte) (int, error) {
	if l.left -= int64(len(p)); l.left < 0 {
		return 0, tooLarge("Репозиторий", l.limit)
	}
	return l.f.Write(p)
}

// repoArchive downloads a repository to the disk of Main and keeps it as a
// module. With strip the folder GitHub wraps it in goes, so paths in commands
// are those of the repository.
func (q *queue) repoArchive(repo, sha, token, owner string, strip bool) (string, error) {
	most := limits().RepoMiB
	tmp := func() (*os.File, error) {
		return os.CreateTemp(filepath.Dir(q.file), filepath.Base(q.file)+".zip-*")
	}
	f, err := tmp()
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	err = q.gh.archive(repo, sha, token, &limitedFile{f, bytesOf(most), most})
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	name := f.Name()
	if strip {
		out, err := tmp()
		if err != nil {
			return "", err
		}
		defer os.Remove(out.Name())
		err = stripArchive(name, out)
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			return "", err
		}
		name = out.Name()
	}
	d, _, err := q.keepFile(name, owner, 2*most)
	return d, err
}

func stripArchive(file string, to io.Writer) error {
	r, err := zip.OpenReader(file)
	if err != nil {
		return fmt.Errorf("архив репозитория повреждён: %w", err)
	}
	defer r.Close()
	top := commonTop(r.File)
	w := zip.NewWriter(to)
	for _, f := range r.File {
		name := strings.TrimPrefix(f.Name, top)
		if name == "" {
			continue
		}
		h := f.FileHeader
		h.Name = name
		h.Modified = time.Time{}
		h.Extra = nil
		out, err := w.CreateRaw(&h)
		if err != nil {
			return err
		}
		in, err := f.OpenRaw()
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			return err
		}
	}
	return w.Close()
}

/* Sending */

const programPart = 16 << 20

// refusal is an answer that another try would not change.
type refusal struct{ error }

func isRefusal(err error) bool { return errors.As(err, new(refusal)) }

// sendProgram uploads a program in parts and goes on after a break.
func sendProgram(send func(query string, body io.Reader, size int64, out any) error, file string, r io.ReaderAt, size int64) (keptProgram, error) {
	var kept keptProgram
	at, fails := int64(0), 0
	for {
		n := min(programPart, size-at)
		query := "offset=" + strconv.FormatInt(at, 10) + "&file=" + url.QueryEscape(file)
		if kept.Upload != "" {
			query += "&upload=" + kept.Upload
		}
		last := at+n >= size
		if last {
			query += "&done=1"
		}
		var out keptProgram
		if err := send(query, io.NewSectionReader(r, at, n), n, &out); err != nil {
			if fails++; fails > 5 || isRefusal(err) {
				return kept, err
			}
			time.Sleep(time.Duration(fails) * time.Second)
			continue
		}
		if last {
			return out, nil
		}
		kept, at, fails = out, out.Committed, 0
	}
}
