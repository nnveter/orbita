package main

// Long texts. The state of Main keeps the first 64 KiB a program printed and
// up to 4 MiB of a merged result; the whole goes to a file in the storage, so
// nothing a program says is lost and Main's memory does not depend on it.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	fullFolder = "Полные выводы"
	cutMark    = "\n[output truncated]"
	// inlineMerge is what Main merges at once, holding its lock.
	inlineMerge = 4 << 20
)

func isCut(s string) bool { return strings.HasSuffix(s, cutMark) }

// fullPath is where the whole output of a task lies. The folder ends with the
// ID of the task: files of deleted tasks are found by it.
func fullPath(root, j Job) string {
	name := strings.NewReplacer("/", " ", "\\", " ").Replace(root.Name)
	file := "output.txt"
	if j.ID != root.ID {
		file = fmt.Sprintf("part-%04d.txt", j.Index)
		if j.Spec != "" { // a copy of a slow part must not touch its text
			file = fmt.Sprintf("part-%04d-%.6s.txt", j.Index, j.ID)
		}
	}
	return fixStorePath(fullFolder + "/" + strings.TrimSpace(name+" "+root.ID) + "/" + file)
}

/* Agent */

// spool keeps the whole output on the disk of the device once it is longer
// than what a result may carry. Called with the output locked.
func (o *limitedOutput) spool(b []byte) {
	if !o.keep || o.lost {
		return
	}
	var err error
	if o.file == nil {
		if o.file, err = os.CreateTemp(workDir("tmp"), "text-*"); err == nil {
			_, err = o.file.Write(o.buf.Bytes())
			o.size = int64(o.buf.Len())
		}
	}
	if err == nil && o.size>>26 != (o.size+int64(len(b)))>>26 {
		if free, total := freeDiskMiB(o.file.Name()); total > 0 && free < 1024 {
			err = errors.New("на диске устройства осталось менее 1 ГиБ")
		}
	}
	if err == nil {
		_, err = o.file.Write(b)
		o.size += int64(len(b))
	}
	if err != nil {
		o.lost, o.why = true, err
		o.drop()
	}
}

func (o *limitedOutput) drop() {
	if o.file != nil {
		o.file.Close()
		os.Remove(o.file.Name())
		o.file = nil
	}
}

// send stores the whole output and returns the ID of the file.
func (o *limitedOutput) send(ctx context.Context, base, key string, node Node, j Job) (string, error) {
	o.Lock()
	defer o.Unlock()
	if o.lost {
		return "", o.why
	}
	if _, err := o.file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/storage/output?said=1&job="+url.QueryEscape(j.ID), io.NopCloser(o.file))
	if err != nil {
		return "", err
	}
	req.ContentLength = o.size
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Orbita-Name", node.Name)
	req.Header.Set("X-Orbita-Session", node.Session)
	resp, err := streamClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return "", errors.New(strings.TrimSpace(string(msg)))
	}
	var out struct{ File string }
	return out.File, json.NewDecoder(resp.Body).Decode(&out)
}

/* Main: receiving */

// receiveSaid stores the whole output of a leased task.
func (q *queue) receiveSaid(w http.ResponseWriter, r *http.Request, key string) {
	id, session := r.URL.Query().Get("job"), r.Header.Get("X-Orbita-Session")
	q.Lock()
	j, ok := q.find(id)
	if !ok || j.State != "pending" || q.leases[id].Owner != session || q.nodes[session].Key != key {
		q.Unlock()
		http.Error(w, "Задача не найдена", http.StatusForbidden)
		return
	}
	root := j
	if j.Parent != "" {
		root, _ = q.find(j.Parent)
	}
	f := q.fullFile(root, j)
	limit := q.storageLimit(f.Owner)
	q.Unlock()
	if limit <= 0 || r.ContentLength > limit {
		http.Error(w, "Превышен лимит хранилища учётной записи", http.StatusBadRequest)
		return
	}
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	out, err := q.upload(r.Context(), r.Body, f, chunkSize(r.ContentLength, 0), limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeReply(w, map[string]string{"File": out.ID}, nil)
}

// fullFile prepares the file for the text of a task and drops the text of an
// earlier attempt. Called with q locked.
func (q *queue) fullFile(root, j Job) StoredFile {
	name := fullPath(root, j)
	if i := q.liveFile(q.Files, root.Owner, name); i >= 0 {
		db := q.database
		q.dropResults(&db, map[string]bool{q.Files[i].ID: true})
		q.logErr(q.save(db))
	}
	return StoredFile{ID: randomID(), Name: name, Owner: root.Owner, Replicas: q.folderReplicas(root.Owner, name), Created: time.Now().Unix(), trial: root.Trial}
}

// checkFull accepts a file as the whole output only if the task sent it.
// Called with q locked.
func (q *queue) checkFull(r *Result, j Job) {
	if r.Full == "" {
		r.FullSize = 0
		return
	}
	f := q.storedFile(r.Full)
	if f == nil || fullOf(f.Name) != j.root() {
		r.Full, r.FullSize = "", 0
		return
	}
	r.FullSize = f.Size
}

// fullOf is the task a file of the folder of whole outputs belongs to.
func fullOf(name string) string {
	rest, ok := strings.CutPrefix(name, fullFolder+"/")
	dir, _, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 {
		return ""
	}
	return dir[strings.LastIndexByte(dir, ' ')+1:]
}

// pruneFull deletes texts of tasks that are gone or have run again. A file
// moved to another folder is the user's own. Called with q locked.
func (q *queue) pruneFull(now time.Time) {
	old := map[string]bool{}
	for i := range q.Files {
		if f := &q.Files[i]; strings.HasPrefix(f.Name, fullFolder+"/") && now.Unix()-f.Created > 600 && fullOf(f.Name) != "" {
			old[f.ID] = true
		}
	}
	if len(old) == 0 {
		return
	}
	for i := range q.Jobs {
		if q.Jobs[i].Full != "" {
			delete(old, q.Jobs[i].Full)
		}
	}
	for _, c := range q.Chains {
		for _, x := range c.Stages {
			delete(old, x.Full)
		}
	}
	if len(old) == 0 {
		return
	}
	db := q.database
	q.dropResults(&db, old)
	if len(db.Files) != len(q.Files) {
		q.logErr(q.save(db))
	}
}

/* Main: reading */

// jobText is a text to be read after q is unlocked.
type jobText struct {
	text string
	file *StoredFile
	size int64
}

// said returns the whole output of a task. Called with q locked.
func (q *queue) said(j Job) jobText {
	if j.Full != "" {
		if f := q.storedFile(j.Full); f != nil {
			c := *f
			return jobText{file: &c, size: f.Size}
		}
	}
	text := q.output(j)
	if text == "" && j.Pi != 0 {
		text = fmt.Sprintf("%.15f", j.Pi)
	}
	return jobText{text: text, size: int64(len(text))}
}

func (q *queue) openText(t jobText) io.ReadSeekCloser {
	if t.file != nil {
		return q.openFile(*t.file)
	}
	return nopSeekCloser{strings.NewReader(t.text)}
}

type nopSeekCloser struct{ io.ReadSeeker }

func (nopSeekCloser) Close() error { return nil }

/* Merging */

var errLong = errors.New("the text is too long to be merged at once")

// shortWriter refuses more than a limit. The buffer is a field, not embedded:
// its other ways to write would go past the count.
type shortWriter struct {
	b    bytes.Buffer
	left int
}

func (w *shortWriter) String() string { return w.b.String() }

func (w *shortWriter) Write(b []byte) (int, error) {
	if w.left -= len(b); w.left < 0 {
		return 0, errLong
	}
	return w.b.Write(b)
}

// mergeParts merges short results in memory; errLong means they are not.
func mergeParts(root Job, parts []Job, text func(Job) string) (Result, error) {
	w := &shortWriter{left: inlineMerge}
	r, err := writeMerged(w, root, parts, func(p Job) io.ReadSeekCloser { return nopSeekCloser{strings.NewReader(text(p))} })
	if err != nil {
		return Result{}, err
	}
	r.Output = w.String()
	return r, nil
}

// writeMerged writes the result of a group. It keeps one part in memory at
// most, and of the long ones only a buffer.
func writeMerged(w io.Writer, root Job, parts []Job, open func(Job) io.ReadSeekCloser) (Result, error) {
	var r Result
	switch root.Plan.Merge {
	case "pi", "sum":
		return mergeNumbers(w, root, parts, open)
	case "table":
		return r, writeTable(w, root, parts, open)
	case "parts":
		return r, writePartResults(w, root, parts, open)
	}
	list := root.Plan.Merge != "lines"
	if list {
		if _, err := io.WriteString(w, "["); err != nil {
			return r, err
		}
	}
	first := true
	for _, p := range parts {
		failed := p.State == "failed"
		if failed && !list {
			continue
		}
		if !first {
			sep := "\n"
			if list {
				sep = ","
			}
			if _, err := io.WriteString(w, sep); err != nil {
				return r, err
			}
		}
		first = false
		err := func() error {
			var rd io.ReadCloser = io.NopCloser(strings.NewReader(""))
			if !failed { // in a list it keeps the places of the others
				if p.Full == "" && p.Cut {
					return fmt.Errorf("Часть %d превысила лимит вывода, а полный вывод не сохранён", p.Index)
				}
				rd = open(p)
			}
			defer rd.Close()
			if list {
				return copyString(w, rd, true)
			}
			t := &tailTrimmer{w: w, cut: "\r\n"}
			_, err := io.Copy(t, rd)
			return err
		}()
		if err != nil {
			return r, err
		}
	}
	if list {
		_, err := io.WriteString(w, "]")
		return r, err
	}
	return r, nil
}

func mergeNumbers(w io.Writer, root Job, parts []Job, open func(Job) io.ReadSeekCloser) (Result, error) {
	var r Result
	var sum, compensation float64
	var total int64
	for _, p := range parts {
		if p.State == "failed" {
			continue
		}
		rd := open(p)
		b, err := io.ReadAll(io.LimitReader(rd, 4<<10))
		rd.Close()
		if err != nil {
			return r, err
		}
		v := strings.TrimSpace(string(b))
		if root.Plan.Merge == "pi" {
			x, err := strconv.ParseInt(v, 10, 64)
			if err != nil || x <= 0 || x > 400000000000000000-total {
				return r, fmt.Errorf("Некорректный вклад части %d", p.Index)
			}
			total += x
			continue
		}
		x, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
			return r, fmt.Errorf("Часть %d должна вернуть одно число", p.Index)
		}
		y := x - compensation
		next := sum + y
		compensation = (next - sum) - y
		sum = next
	}
	out := strconv.FormatFloat(sum, 'g', -1, 64)
	if root.Plan.Merge == "pi" {
		r.Pi = float64(total) / 1e17
		if r.Pi < 3 || r.Pi > 4 {
			return r, fmt.Errorf("Сумма частей π вне диапазона")
		}
		out = fmt.Sprintf("%.15f", r.Pi)
	} else if math.IsNaN(sum) || math.IsInf(sum, 0) {
		return r, fmt.Errorf("Переполнение суммы")
	}
	_, err := io.WriteString(w, out)
	return r, err
}

// writeTable writes a CSV with the values of every run next to its result, so
// nothing has to be matched by hand; failed runs keep their rows.
func writeTable(w io.Writer, root Job, parts []Job, open func(Job) io.ReadSeekCloser) error {
	c := csv.NewWriter(w)
	head := append([]string{"run"}, root.Plan.Columns...)
	if len(root.Plan.Columns) == 0 {
		head = append(head, "input")
	}
	c.Write(append(head, "state", "output"))
	for _, p := range parts {
		row := []string{strconv.Itoa(p.Index)}
		if len(root.Plan.Columns) == 0 {
			row = append(row, p.Input)
		}
		for _, name := range root.Plan.Columns {
			row = append(row, p.Vars[name])
		}
		row = append(row, p.State)
		if p.State != "failed" && p.Full != "" {
			var b bytes.Buffer
			line := csv.NewWriter(&b)
			line.Write(row)
			line.Flush()
			c.Flush()
			if _, err := io.WriteString(w, strings.TrimSuffix(b.String(), "\n")+`,"`); err != nil {
				return err
			}
			rd := open(p)
			t := &tailTrimmer{w: &quoteDoubler{w}, cut: " \t\r\n"}
			_, err := io.Copy(t, skipSpace(rd))
			rd.Close()
			if err == nil {
				_, err = io.WriteString(w, "\"\n")
			}
			if err != nil {
				return err
			}
			continue
		}
		out := p.Error
		if p.State != "failed" {
			b, err := readAll(open(p))
			if err != nil {
				return err
			}
			out = strings.TrimSpace(string(b))
		}
		if err := c.Write(append(row, out)); err != nil {
			return err
		}
	}
	c.Flush()
	return c.Error()
}

func readAll(rd io.ReadCloser) ([]byte, error) {
	defer rd.Close()
	return io.ReadAll(rd)
}

func skipSpace(rd io.Reader) *bufio.Reader {
	b := bufio.NewReader(rd)
	for {
		c, err := b.ReadByte()
		if err != nil {
			return b
		}
		if !strings.ContainsRune(" \t\r\n", rune(c)) {
			b.UnreadByte()
			return b
		}
	}
}

// tailTrimmer holds back bytes of cut until others follow.
type tailTrimmer struct {
	w    io.Writer
	cut  string
	held []byte
}

func (t *tailTrimmer) Write(b []byte) (int, error) {
	keep := bytes.TrimRight(b, t.cut)
	if len(keep) > 0 {
		if len(t.held) > 0 {
			if _, err := t.w.Write(t.held); err != nil {
				return 0, err
			}
			t.held = t.held[:0]
		}
		if _, err := t.w.Write(keep); err != nil {
			return 0, err
		}
	}
	t.held = append(t.held, b[len(keep):]...)
	return len(b), nil
}

type quoteDoubler struct{ w io.Writer }

func (d *quoteDoubler) Write(b []byte) (int, error) {
	_, err := d.w.Write(bytes.ReplaceAll(b, []byte(`"`), []byte(`""`)))
	return len(b), err
}

// copyString writes a text as one JSON string.
func copyString(w io.Writer, rd io.Reader, html bool) error {
	if _, err := io.WriteString(w, `"`); err != nil {
		return err
	}
	buf := make([]byte, 0, 64<<10)
	for {
		n, err := io.ReadFull(rd, buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		end := len(buf)
		if err == nil { // a character may go on in the next piece
			for back := 1; back < utf8.UTFMax && back <= len(buf); back++ {
				if c := buf[len(buf)-back]; utf8.RuneStart(c) {
					if !utf8.FullRune(buf[len(buf)-back:]) {
						end -= back
					}
					break
				}
			}
		}
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(html)
		if e := e.Encode(string(buf[:end])); e != nil {
			return e
		}
		if _, e := w.Write(b.Bytes()[1 : b.Len()-2]); e != nil {
			return e
		}
		buf = buf[:copy(buf, buf[end:])]
		if err != nil {
			_, err = io.WriteString(w, `"`)
			return err
		}
	}
}

// oneJSON tells whether a text is a single JSON value.
func oneJSON(rd io.Reader) bool {
	d := json.NewDecoder(rd)
	d.UseNumber()
	depth := 0
	for {
		t, err := d.Token()
		if err != nil {
			return false
		}
		if c, ok := t.(json.Delim); ok {
			if c == '[' || c == '{' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			_, err = d.Token()
			return err == io.EOF
		}
	}
}

// writePartResults lists the parts with their results and files, for a
// reducer to read.
func writePartResults(w io.Writer, root Job, parts []Job, open func(Job) io.ReadSeekCloser) error {
	files := map[int][]partResultFile{}
	for _, o := range root.Outputs {
		files[o.Part] = append(files[o.Part], partResultFile{o.Name, o.File, o.Size})
	}
	sep := "["
	for _, p := range parts {
		x := partResult{ID: p.partID(), Index: p.Index, State: p.State, Error: p.Error, Files: files[p.Index], Worker: p.Worker, Attempts: max(1, len(p.Tries)), DurationMS: p.DurationMS}
		long := p.State == "done" && p.Full != ""
		if p.State == "done" && !long {
			b, err := readAll(open(p))
			if err != nil {
				return err
			}
			if s := strings.TrimSpace(string(b)); s != "" {
				d := json.NewDecoder(strings.NewReader(s))
				d.UseNumber()
				if x.Output = nil; d.Decode(&x.Output) != nil || d.More() {
					x.Output = s
				}
			}
		}
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(x); err != nil {
			return err
		}
		text := strings.TrimSpace(b.String())
		if long {
			text = strings.TrimSuffix(text, "}") + `,"output":`
		}
		if _, err := io.WriteString(w, sep+text); err != nil {
			return err
		}
		sep = ","
		if long {
			if err := copyValue(w, open(p)); err != nil {
				return err
			}
			if _, err := io.WriteString(w, "}"); err != nil {
				return err
			}
		}
	}
	if len(parts) == 0 {
		sep = "[]"
	} else {
		sep = "]"
	}
	_, err := io.WriteString(w, sep)
	return err
}

// copyValue writes a long text as the JSON it is, or as a string.
func copyValue(w io.Writer, rd io.ReadSeekCloser) error {
	defer rd.Close()
	raw := oneJSON(bufio.NewReader(rd))
	if _, err := rd.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if raw {
		_, err := io.Copy(w, rd)
		return err
	}
	pr, pw := io.Pipe()
	go func() {
		_, err := io.Copy(&tailTrimmer{w: pw, cut: " \t\r\n"}, skipSpace(rd))
		pw.CloseWithError(err)
	}()
	err := copyString(w, pr, false)
	pr.CloseWithError(errors.New("stopped"))
	return err
}

/* Merging in the background */

type mergeState struct {
	mark   uint64
	done   bool
	result Result
	err    error
}

// partsMark changes when any part of a group runs again.
func partsMark(parts []Job) uint64 {
	h := fnv.New64a()
	for i := range parts {
		p := &parts[i]
		fmt.Fprintf(h, "%s %s %d %d\n", p.ID, p.State, p.Finished, len(p.Tries))
	}
	return h.Sum64()
}

// mergedSize guesses how long the result of a group will be.
func mergedSize(root Job, parts []Job) int64 {
	size := int64(0)
	for i := range parts {
		p := &parts[i]
		size += int64(len(p.Output)) + max(p.OutBytes, p.FullSize)
		if root.Plan.Merge == "table" || root.Plan.Merge == "parts" {
			size += 200
		}
	}
	return size
}

// mergeGroup merges the results of the parts, at once when they are short.
// Long ones are written to a file without the lock: ready is false until
// then, and the group is finished by finishMerge. Called with q locked.
func (q *queue) mergeGroup(root Job, parts []Job) (r Result, ready bool, err error) {
	mark := partsMark(parts)
	if m := q.merging[root.ID]; m != nil && m.mark == mark {
		if !m.done {
			return r, false, nil
		}
		delete(q.merging, root.ID)
		return m.result, true, m.err
	}
	if numeric := root.Plan.Merge == "sum" || root.Plan.Merge == "pi"; numeric || mergedSize(root, parts) <= inlineMerge && !slices.ContainsFunc(parts, func(p Job) bool { return p.Full != "" }) {
		if r, err = mergeParts(root, parts, q.output); err != errLong {
			return r, true, err
		}
	}
	if q.merging == nil {
		q.merging = map[string]*mergeState{}
	}
	m := &mergeState{mark: mark}
	q.merging[root.ID] = m
	texts := map[string]jobText{}
	for _, p := range parts {
		if p.Full != "" {
			texts[p.ID] = q.said(p)
		}
	}
	go q.mergeLong(m, root, slices.Clone(parts), texts)
	return r, false, nil
}

func (q *queue) mergeLong(m *mergeState, root Job, parts []Job, texts map[string]jobText) {
	var r Result
	var err error
	for try := range 4 {
		time.Sleep(time.Duration(try*try) * 10 * time.Second)
		if r, err = q.mergeToFile(root, parts, texts); err == nil {
			break
		}
		q.Lock()
		current := q.merging[root.ID] == m
		j, ok := q.find(root.ID)
		q.Unlock()
		if !current || !ok || j.State != "pending" {
			break
		}
		log.Printf("merging the results of %s: %v", root.ID, err)
	}
	if err != nil {
		err = fmt.Errorf("Объединённый результат не сохранён в хранилище: %w", err)
	}
	q.finishMerge(m, root.ID, r, err)
}

func (q *queue) mergeToFile(root Job, parts []Job, texts map[string]jobText) (Result, error) {
	q.Lock()
	f := q.fullFile(root, root)
	limit := q.storageLimit(f.Owner)
	q.Unlock()
	if limit <= 0 {
		return Result{}, errors.New("превышен лимит хранилища учётной записи")
	}
	pr, pw := io.Pipe()
	head := &headWriter{left: maxOutput}
	var r Result
	go func() {
		w := bufio.NewWriterSize(io.MultiWriter(head, pw), 256<<10)
		var err error
		r, err = writeMerged(w, root, parts, func(p Job) io.ReadSeekCloser {
			if t, ok := texts[p.ID]; ok {
				return q.openText(t)
			}
			return nopSeekCloser{strings.NewReader(q.output(p))}
		})
		if err == nil {
			err = w.Flush()
		}
		pw.CloseWithError(err)
	}()
	out, err := q.upload(context.Background(), pr, f, chunkSize(mergedSize(root, parts), 0), limit)
	pr.CloseWithError(errors.New("stopped"))
	if err != nil {
		return Result{}, err
	}
	r.Output = strings.ToValidUTF8(head.String(), "")
	if head.over {
		r.Output += cutMark
		r.Cut = true
	}
	r.Full, r.FullSize = out.ID, out.Size
	return r, nil
}

// headWriter keeps the beginning of a text.
type headWriter struct {
	bytes.Buffer
	left int
	over bool
}

func (w *headWriter) Write(b []byte) (int, error) {
	n := min(len(b), w.left)
	w.over = w.over || n < len(b)
	w.left -= n
	w.Buffer.Write(b[:n])
	return len(b), nil
}

func (q *queue) finishMerge(m *mergeState, id string, r Result, err error) {
	q.Lock()
	defer q.Unlock()
	if q.merging[id] != m {
		return // the parts have run again meanwhile
	}
	m.done, m.result, m.err = true, r, err
	i := q.position(id)
	if i < 0 || q.Jobs[i].State != "pending" {
		delete(q.merging, id)
		return
	}
	db := q.edit()
	var parts []Job
	for _, p := range q.partsOf(id) {
		parts = append(parts, *p)
	}
	db.touch(i)
	q.finishGroup(&db, i, parts, time.Now())
	if err := q.save(db); err != nil {
		log.Print(err)
		return
	}
	q.kickChains()
}

// resumeMerges finishes groups whose results were being merged when Main
// stopped. Called with q locked.
func (q *queue) resumeMerges(now time.Time) {
	idx := q.index()
	if !slices.ContainsFunc(idx.pending, func(i int) bool {
		j := &q.Jobs[i]
		g := idx.parts[j.ID]
		return j.Plan != nil && g != nil && g.done+g.failed >= j.Plan.Parts && q.merging[j.ID] == nil
	}) {
		return
	}
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	q.finishGroups(&db, now)
	q.logErr(q.save(db))
}

/* Merging stages of a chain */

// stageSaid is what a stage said: one text, or a list of the texts of its
// separate tasks.
type stageSaid struct {
	texts []jobText
	list  bool
}

// wholeText is the whole output of a finished task; part of it will not do
// for a merge. Called with q locked.
func (q *queue) wholeText(j Job) (jobText, error) {
	t := q.said(j)
	if t.file == nil && (j.Full != "" || j.Cut) {
		return t, errors.New("полный вывод задачи «" + jobTitle(j) + "» не сохранён или удалён")
	}
	return t, nil
}

// mergeStages joins the outputs of the stages before. The texts are read and
// written as streams, so their size does not matter to Main.
func (q *queue) mergeStages(run ChainRun, s Stage, finish func(func(*StageRun)) error) error {
	var parts []stageSaid
	var files []OutputFile
	about := int64(0)
	collect := func() error {
		q.Lock()
		defer q.Unlock()
		for _, a := range s.After {
			id, branch := afterStage(a)
			x := run.stage(id)
			if x == nil || x.State != "done" || branch != "" {
				continue
			}
			files = append(files, x.Files...)
			p := stageSaid{}
			switch {
			case !x.Cut:
				p.texts = []jobText{{text: x.Output, size: int64(len(x.Output))}}
			case x.Full != "":
				f := q.storedFile(x.Full)
				if f == nil {
					return errors.New("файл с полным выводом этапа «" + x.ID + "» удалён")
				}
				c := *f
				p.texts = []jobText{{file: &c, size: f.Size}}
			default:
				p.list = len(x.Jobs) > 0
				for _, id := range x.jobs() {
					j, ok := q.find(id)
					if !ok {
						return errors.New("задача этапа «" + x.ID + "» удалена")
					}
					t, err := q.wholeText(j)
					if err != nil {
						return err
					}
					p.texts = append(p.texts, t)
				}
			}
			for _, t := range p.texts {
				about += t.size
			}
			parts = append(parts, p)
		}
		return nil
	}
	if err := collect(); err != nil {
		return err
	}
	to, own := "", s.Merge.To != ""
	if own {
		name, ok := cleanStorePath(strings.TrimPrefix(s.Merge.To, "folder:"))
		if !ok || name == "" {
			return errors.New("некорректный путь " + clipName(s.Merge.To, 100))
		}
		to = name
	} else {
		to = fullPath(Job{Task: Task{Name: run.Name + " " + s.title()}, ID: run.ID}, Job{ID: run.ID})
		to = parentOf(to) + "/" + s.ID + ".txt"
	}
	head := &headWriter{left: maxStageOutput}
	var saved StoredFile
	if about <= inlineMerge {
		var b bytes.Buffer
		if err := q.writeStages(&b, parts, s.Merge.How); err != nil {
			return err
		}
		head.Write(b.Bytes())
		if own || head.over {
			var err error
			if saved, err = q.storeText(run.Owner, to, b.Bytes()); err != nil {
				return err
			}
		}
	} else {
		pr, pw := io.Pipe()
		go func() {
			w := bufio.NewWriterSize(io.MultiWriter(head, pw), 256<<10)
			err := q.writeStages(w, parts, s.Merge.How)
			if err == nil {
				err = w.Flush()
			}
			pw.CloseWithError(err)
		}()
		var err error
		saved, err = q.storeStream(run.Owner, to, pr, about)
		pr.CloseWithError(errors.New("stopped"))
		if err != nil {
			return err
		}
	}
	if own {
		files = append(files, OutputFile{Name: path.Base(to), File: saved.ID, Size: saved.Size})
	}
	q.Lock()
	defer q.Unlock()
	return finish(func(x *StageRun) {
		x.setOutput(strings.ToValidUTF8(head.String(), ""))
		x.Files, x.Folder = files, ""
		if x.Cut = head.over; x.Cut {
			x.Full = saved.ID
		}
	})
}

// writeStages writes the texts of stages one after another as lines, as a
// JSON list, or their sum.
func (q *queue) writeStages(w io.Writer, parts []stageSaid, how string) error {
	if how == "sum" {
		total := 0.0
		for i, p := range parts {
			ok := !p.list && len(p.texts) == 1
			if ok {
				rd := q.openText(p.texts[0])
				b, err := io.ReadAll(io.LimitReader(rd, 4<<10))
				rd.Close()
				if err != nil {
					return err
				}
				var x float64
				x, ok = asNumber(string(b))
				total += x
			}
			if !ok {
				return fmt.Errorf("результат %d — не число", i+1)
			}
		}
		_, err := io.WriteString(w, plainText(total))
		return err
	}
	sep, end := "", ""
	if how == "json" {
		sep, end = "[", "]"
		if len(parts) == 0 {
			end = "[]"
		}
	}
	for _, p := range parts {
		if _, err := io.WriteString(w, sep); err != nil {
			return err
		}
		if sep = "\n"; how == "json" {
			sep = ","
		}
		if err := q.writeStage(w, p, how); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, end)
	return err
}

func (q *queue) writeStage(w io.Writer, p stageSaid, how string) error {
	copyTrimmed := func(w io.Writer, t jobText) error {
		rd := q.openText(t)
		defer rd.Close()
		_, err := io.Copy(&tailTrimmer{w: w, cut: "\r\n"}, rd)
		return err
	}
	switch {
	case p.list:
		sep := "["
		for _, t := range p.texts {
			if _, err := io.WriteString(w, sep); err != nil {
				return err
			}
			sep = ","
			pr, pw := io.Pipe()
			go func() { pw.CloseWithError(copyTrimmed(pw, t)) }()
			err := copyString(w, pr, false)
			pr.CloseWithError(errors.New("stopped"))
			if err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "]")
		return err
	case how != "json":
		for _, t := range p.texts {
			if err := copyTrimmed(w, t); err != nil {
				return err
			}
		}
		return nil
	}
	for _, t := range p.texts {
		if t.file != nil {
			return copyValue(w, q.openText(t))
		}
		b := []byte(t.text)
		if json.Valid(b) {
			var c bytes.Buffer
			json.Compact(&c, b)
			b = c.Bytes()
		} else {
			b, _ = json.Marshal(t.text)
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	return nil
}
