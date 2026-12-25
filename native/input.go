package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Keep small UTF-8 inputs compatible with workers predating streaming stdin.
const inlineInput = 64 << 10

type source struct {
	ID    string
	Bytes int64
}

func (q *queue) inputPath(s *source) string {
	return filepath.Join(filepath.Dir(q.file), s.ID)
}
func (q *queue) removeInput(s *source) {
	if s != nil && !slices.ContainsFunc(q.Jobs, func(j Job) bool { return j.Stream != nil && j.Stream.ID == s.ID }) {
		os.Remove(q.inputPath(s))
	}
}

// removeInputs deletes the inputs of deleted tasks in one walk over those left.
// Called with q locked.
func (q *queue) removeInputs(removed []Job) {
	gone := map[string]*source{}
	for i := range removed {
		if s := removed[i].Stream; s != nil {
			gone[s.ID] = s
		}
	}
	if len(gone) == 0 {
		return
	}
	for i := range q.Jobs {
		if s := q.Jobs[i].Stream; s != nil {
			delete(gone, s.ID)
		}
	}
	for _, s := range gone {
		os.Remove(q.inputPath(s))
	}
}

func (a *request) assignInput(t *Task, i int, data string) {
	t.Input, t.Stream = data, nil
	if i < len(a.sources) {
		t.Stream = a.sources[i]
	}
}

// Stage outside the queue lock. The user-supplied filename is never used.
func (a *request) stage(q *queue, r io.Reader) error {
	if len(a.Batch) >= limits().Queue { // more would not fit into the queue anyway
		return bad(fmt.Sprintf("Число запусков превышает предел очереди: %d", limits().Queue))
	}
	b, err := io.ReadAll(io.LimitReader(r, inlineInput+1))
	if err != nil {
		return err
	}
	if len(b) <= inlineInput && utf8.Valid(b) {
		a.Batch = append(a.Batch, string(b))
		a.sources = append(a.sources, nil)
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(q.file), filepath.Base(q.file)+".stdin-*")
	if err != nil {
		return err
	}
	s := &source{ID: filepath.Base(f.Name())}
	a.sources = append(a.sources, s)
	s.Bytes, err = io.Copy(f, io.MultiReader(bytes.NewReader(b), r))
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		a.Batch = append(a.Batch, "")
	}
	return err
}
func (a *request) stageLines(q *queue, r io.Reader) error {
	in := bufio.NewReader(r)
	for {
		line, err := in.ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if strings.TrimSpace(line) != "" {
			if e := a.stage(q, strings.NewReader(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"))); e != nil {
				return e
			}
		}
		if err == io.EOF {
			break
		}
	}
	if len(a.Batch) < 2 {
		return bad("Введите не менее двух независимых строк")
	}
	return nil
}
func (a *request) readSubmit(q *queue, r *http.Request) error {
	// Large inputs are staged on Main's disk; refuse what cannot fit.
	if free, _ := freeDiskMiB(filepath.Dir(q.file)); r.ContentLength > 0 && free > 0 && r.ContentLength>>20 > int64(free)-1024 {
		return bad(fmt.Sprintf("На диске Main свободно %d МиБ, а данные займут %d МиБ. Освободите место или передайте данные иначе.", free, r.ContentLength>>20))
	}
	var mr *multipart.Reader
	var raw io.Reader = r.Body
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		var err error
		mr, err = r.MultipartReader()
		if err != nil {
			return bad("Некорректная форма")
		}
		meta, err := mr.NextPart()
		if err != nil || meta.FormName() != "task" {
			return bad("Нет параметров задачи")
		}
		raw = io.LimitReader(meta, 64<<20)
	}
	if err := json.NewDecoder(raw).Decode(a); err != nil || a.Stream != nil {
		return bad("Некорректные параметры задачи")
	}
	if mr != nil {
		part, err := mr.NextPart()
		if err != nil || part.FormName() != "input" || a.Input != "" || len(a.Batch) > 0 || !takesInput(a.Kind) {
			return bad("Ожидается один файл входных данных")
		}
		if a.Mode == "parallel" || a.Mode == "distributed" || a.Split {
			err = a.stageLines(q, part)
		} else {
			err = a.stage(q, part)
		}
		if err != nil {
			return err
		}
		if _, err = mr.NextPart(); err != io.EOF {
			return bad("Не удалось прочитать файл до конца")
		}
		return nil
	}
	if !takesInput(a.Kind) {
		if a.Input != "" || len(a.Batch) > 0 {
			return bad("Расчёт числа π не принимает входных данных")
		}
		return nil
	}
	if a.Dataset != "" {
		// The parts read a stored file: there is no input to split.
		a.Input, a.Batch = "", nil
		return nil
	}
	rows := a.Batch
	a.Batch = nil
	if len(rows) == 0 {
		data := a.Input
		a.Input = ""
		if a.Mode == "distributed" || a.Mode == "parallel" || a.Split {
			return a.stageLines(q, strings.NewReader(data))
		}
		rows = []string{data}
	}
	a.Input = ""
	for _, line := range rows {
		if err := a.stage(q, strings.NewReader(line)); err != nil {
			return err
		}
	}
	return nil
}

func (q *queue) serveInput(w http.ResponseWriter, r *http.Request, p Poll, key string) {
	id := r.URL.Query().Get("id")
	var f *os.File
	// Called with q locked. Release before streaming the body.
	var from jobText
	if n := q.nodes[p.Session]; n.Name == p.Name && n.Key == key && q.leases[id].Owner == p.Session {
		for at := range q.Jobs {
			j := &q.Jobs[at]
			if j.ID == id && j.Stream != nil && j.State == "pending" {
				f, _ = os.Open(q.inputPath(j.Stream))
				break
			}
			if j.ID == id && j.InputFrom != "" && j.State == "pending" {
				if d, ok := q.find(j.InputFrom); ok {
					from = q.said(d)
					f = nil
				}
				id = "" // marks the result as found
				break
			}
		}
	}
	q.Unlock()
	if id == "" {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(from.size))
		http.NewResponseController(w).SetWriteDeadline(time.Time{})
		rd := q.openText(from)
		defer rd.Close()
		io.Copy(w, rd)
		return
	}
	if f == nil {
		http.Error(w, "Нет активного задания", http.StatusForbidden)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "Не удалось открыть вход", 500)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(info.Size()))
	io.Copy(w, f)
}

var streamClient = &http.Client{CheckRedirect: client.CheckRedirect}

func openInput(ctx context.Context, base, key string, n Node, j Job, run *runner) (io.ReadCloser, error) {
	if j.Slice != nil {
		return openSlice(ctx, base, key, n, j, run)
	}
	if j.Blob != "" {
		mode := ""
		if !j.BlobRelay {
			if f, ok := openLocalBlob(j.Blob); ok {
				return agentDecryptor(j, f), nil
			}
			if n.Peer && j.BlobKey != "" {
				mode = "direct"
			}
		}
		b, err := json.Marshal(Poll{Node: n})
		if err != nil {
			return nil, err
		}
		var suspectSize int64
		for {
			path := base + "/storage/blob?id=" + j.ID
			if mode != "" {
				path += "&peer=" + mode
			}
			req, err := http.NewRequestWithContext(ctx, "POST", path, bytes.NewReader(b))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
			resp, err := streamClient.Do(req)
			if err != nil {
				return nil, err
			}
			if resp.StatusCode != 200 {
				msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
				resp.Body.Close()
				return nil, fmt.Errorf("кусок файла недоступен: %s", strings.TrimSpace(string(msg)))
			}
			// Older Main versions simply stream the chunk, ignoring the query.
			if mode == "" || resp.Header.Get("Content-Type") != peerContentType {
				// Main might select the same damaged holder again.
				if suspectSize > 0 {
					defer resp.Body.Close()
					f, err := verifiedPeerFile(workDir("tmp"), resp.Body, j.Blob, suspectSize)
					if err != nil {
						return nil, err
					}
					return agentDecryptor(j, &peerInput{f}), nil
				}
				return agentDecryptor(j, resp.Body), nil
			}
			var route peerRoute
			err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&route)
			resp.Body.Close()
			if err != nil || route.Digest != j.Blob {
				return nil, fmt.Errorf("неверный маршрут части файла")
			}
			f, err := route.receive(ctx, workDir("tmp"))
			if err == nil {
				return agentDecryptor(j, &peerInput{f}), nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err == errPeerChecksum {
				suspectSize = route.Size
			}
			if mode == "direct" && !route.Relay {
				mode = "relay"
			} else {
				mode = ""
			}
		}
	}
	if j.Stream == nil && j.InputFrom == "" {
		return io.NopCloser(strings.NewReader(j.Input)), nil
	}
	b, err := json.Marshal(Poll{Node: n})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/input?id="+j.ID, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 || j.Stream != nil && resp.ContentLength >= 0 && resp.ContentLength != j.Stream.Bytes {
		resp.Body.Close()
		return nil, fmt.Errorf("входные данные недоступны: %s", resp.Status)
	}
	return resp.Body, nil
}

// Stream CLI uploads without encoding the file as JSON or loading it into RAM.
func submitFile(base, key string, payload any, path string, out any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	meta, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var front bytes.Buffer
	mw := multipart.NewWriter(&front)
	if err = mw.WriteField("task", string(meta)); err != nil {
		return err
	}
	if _, err = mw.CreateFormFile("input", "stdin"); err != nil {
		return err
	}
	offset := front.Len()
	if err = mw.Close(); err != nil {
		return err
	}
	body := io.MultiReader(bytes.NewReader(front.Bytes()[:offset]), f, bytes.NewReader(front.Bytes()[offset:]))
	req, err := http.NewRequest("POST", base+"/submit", body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("submit: %s %s", resp.Status, msg)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// takesInput reports kinds that read data from stdin.
func takesInput(kind string) bool {
	return kind == "local" || kind == "wasm" || kind == "program" || kind == "grep" || kind == "image"
}
