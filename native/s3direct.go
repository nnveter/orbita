package main

// Results straight from a device to a bucket. Main tells where the file goes
// and signs an address for every part of it, good for an hour and for that
// part only; the device sends the parts to the service itself and Main closes
// the object. When the service is out of reach the file goes through Main.

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// outputsDirect tells whether results of a run lie in a bucket devices may
// reach. Called with q locked.
func (q *queue) outputsDirect(j Job) bool {
	root := j
	if j.Parent != "" {
		root, _ = q.find(j.Parent)
	}
	stored := outputPath(root, j, "x")
	owner := j.Owner
	if owner != "" {
		owner, _ = q.ownerFor(stored, &j.Owner)
	}
	t, ok := q.bucketAt(owner, stored)
	return ok && t.Write && t.direct()
}

// directUpload is an object a device is sending.
type directUpload struct {
	place   outputPlace
	slot    bucketSlot
	size    int64
	part    int64
	upload  string // "" for one request
	session string
	at      time.Time
}

type directPlan struct {
	Token string `json:",omitempty"`
	Part  int64  `json:",omitempty"`
	// URLs of the parts from the one asked for on, a hundred at a time.
	URLs []string `json:",omitempty"`
	Tags []string `json:",omitempty"` // from the device, when all are sent
	File string   `json:",omitempty"`
}

// serveDirect plans an upload, signs more parts of it, or closes it.
func (q *queue) serveDirect(w http.ResponseWriter, r *http.Request, key string) {
	v := r.URL.Query()
	session := r.Header.Get("X-Orbita-Session")
	token := v.Get("token")
	if token == "" {
		size, err := strconv.ParseInt(v.Get("size"), 10, 64)
		if err != nil || size < 0 {
			http.Error(w, "Некорректный размер", http.StatusBadRequest)
			return
		}
		place, code, err := q.placeOutput(r, key, size)
		if err != nil {
			http.Error(w, err.Error(), code)
			return
		}
		slot, err := q.slotFor(r.Context(), place.file)
		if err != nil || place.file.Owner != "" || !slot.t.direct() || slot.fresh && size == 0 {
			if err == nil {
				q.releaseSlot(slot)
			}
			http.NotFound(w, r) // through Main then, which says what is wrong
			return
		}
		u := &directUpload{place: place, slot: slot, size: size, part: partFor(size), session: session, at: time.Now()}
		// Where nothing may be replaced even a small file goes as a part: Main
		// closes the object, and only if its name is still free.
		if size > u.part || slot.fresh {
			if u.upload, err = slot.remote.startParts(r.Context(), slot.key); err != nil {
				q.releaseSlot(slot)
				q.noteWrite(slot.t, err)
				http.NotFound(w, r)
				return
			}
		}
		token = rand.Text()
		q.Lock()
		if q.directs == nil {
			q.directs = map[string]*directUpload{}
		}
		for id, x := range q.directs { // devices that never came back
			if time.Since(x.at) > 24*time.Hour {
				q.dropDirect(id)
			}
		}
		q.directs[token] = u
		q.Unlock()
	}
	q.Lock()
	u := q.directs[token]
	if u != nil {
		u.at = time.Now()
	}
	q.Unlock()
	if u == nil || u.session != session {
		http.NotFound(w, r)
		return
	}
	var in directPlan
	if r.Body != nil {
		json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&in)
	}
	switch v.Get("do") {
	case "drop":
		q.Lock()
		q.dropDirect(token)
		q.Unlock()
		writeReply(w, true, nil)
	case "done":
		out, err := q.closeDirect(r.Context(), u, in.Tags)
		q.Lock()
		if err != nil {
			q.dropDirect(token)
		}
		delete(q.directs, token)
		if u.slot.fresh {
			delete(q.s3Claims, u.slot.id())
		}
		q.Unlock()
		if errors.Is(err, errAppeared) {
			http.NotFound(w, r) // once more through Main, under a free name
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeReply(w, directPlan{File: out.ID}, nil)
	default:
		from, _ := strconv.Atoi(v.Get("from"))
		plan := directPlan{Token: token, Part: u.part}
		for n := max(0, from); len(plan.URLs) < 100 && (n == 0 || int64(n)*u.part < u.size); n++ {
			extra := url.Values{}
			if u.upload != "" {
				extra = url.Values{"partNumber": {fmt.Sprint(n + 1)}, "uploadId": {u.upload}}
			}
			address, err := u.slot.remote.presign("PUT", u.slot.key, extra, sourceURLTime, time.Now())
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			plan.URLs = append(plan.URLs, address)
			if u.upload == "" {
				break
			}
		}
		writeReply(w, plan, nil)
	}
}

// dropDirect gives an upload up. Called with q locked.
func (q *queue) dropDirect(token string) {
	if u := q.directs[token]; u != nil {
		if u.upload != "" {
			go u.slot.remote.dropParts(u.slot.key, u.upload)
		}
		if u.slot.fresh {
			delete(q.s3Claims, u.slot.id())
		}
	}
	delete(q.directs, token)
}

func (q *queue) closeDirect(ctx context.Context, u *directUpload, tags []string) (StoredFile, error) {
	want := int((u.size + u.part - 1) / u.part)
	if want == 0 {
		want = 1
	}
	if len(tags) != want {
		return StoredFile{}, errors.New("Отправлены не все части файла")
	}
	tag := cleanETag(tags[0])
	var err error
	if u.upload != "" {
		if tag, err = u.slot.remote.finishParts(ctx, u.slot.key, u.upload, tags, u.slot.fresh); err != nil {
			return StoredFile{}, q.noteSlot(u.slot, err)
		}
	}
	// A device is not taken at its word where the bucket can be asked.
	if u.slot.t.Read {
		got, size, ok, err := u.slot.remote.stat(ctx, u.slot.key)
		if err != nil {
			return StoredFile{}, q.noteWrite(u.slot.t, err)
		}
		if !ok || size != u.size {
			return StoredFile{}, errors.New("Файл в S3 не совпадает с отправленным")
		}
		tag = got
	}
	if tag == "" {
		return StoredFile{}, errors.New("S3 не подтвердил загрузку файла")
	}
	out, err := q.commitObject(u.place.file, u.slot, tag, u.size)
	if err != nil {
		return out, err
	}
	q.Lock()
	q.stats.Direct++
	q.Unlock()
	return out, q.addOutput(u.place, out)
}

/* Agent */

// sendToBucket sends a file of the result to its bucket. done is false when
// it should go through Main instead.
func sendToBucket(ctx context.Context, base, key string, node Node, job, name string, f io.ReaderAt, size int64) (done bool, err error) {
	ask := func(v url.Values, in directPlan) (out directPlan, code int, err error) {
		b, _ := json.Marshal(in)
		req, err := http.NewRequestWithContext(ctx, "POST", base+"/storage/direct?"+v.Encode(), strings.NewReader(string(b)))
		if err != nil {
			return out, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Orbita-Name", node.Name)
		req.Header.Set("X-Orbita-Session", node.Session)
		resp, err := streamClient.Do(req)
		if err != nil {
			return out, 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			return out, resp.StatusCode, errors.New(strings.TrimSpace(string(msg)))
		}
		return out, 200, json.NewDecoder(resp.Body).Decode(&out)
	}
	plan, _, err := ask(url.Values{"job": {job}, "name": {name}, "size": {fmt.Sprint(size)}}, directPlan{})
	if err != nil || len(plan.URLs) == 0 || plan.Part <= 0 {
		return false, nil
	}
	token := url.Values{"token": {plan.Token}}
	drop := func() (bool, error) {
		ask(url.Values{"token": {plan.Token}, "do": {"drop"}}, directPlan{})
		return ctx.Err() != nil, ctx.Err()
	}
	var tags []string
	urls := plan.URLs
	for at := int64(0); at < size || len(tags) == 0; at += plan.Part {
		n := min(plan.Part, size-at)
		piece := io.NewSectionReader(f, at, n)
		h := md5.New()
		if _, err := io.Copy(h, piece); err != nil {
			drop()
			return true, err
		}
		sum := base64.StdEncoding.EncodeToString(h.Sum(nil))
		tag := ""
		for try := 0; tag == ""; try++ {
			if len(urls) == 0 || try > 0 { // more addresses, or fresh ones
				v := url.Values{"token": token["token"], "from": {fmt.Sprint(len(tags))}}
				more, _, err := ask(v, directPlan{})
				if err != nil || len(more.URLs) == 0 {
					return drop()
				}
				urls = more.URLs
			}
			if tag, err = putPart(ctx, urls[0], io.NewSectionReader(f, at, n), n, sum); err != nil {
				if try >= 3 || ctx.Err() != nil {
					return drop()
				}
				select {
				case <-ctx.Done():
				case <-time.After(time.Duration(1+try) * time.Second):
				}
			}
		}
		urls = urls[1:]
		tags = append(tags, tag)
	}
	if _, code, err := ask(url.Values{"token": token["token"], "do": {"done"}}, directPlan{Tags: tags}); err != nil {
		return code != http.StatusNotFound, err // Main may have restarted: then once more
	}
	return true, nil
}

func putPart(ctx context.Context, address string, body io.Reader, size int64, sum string) (string, error) {
	if size == 0 {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", address, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	req.Header.Set("Content-Md5", sum)
	resp, err := bucketHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if tag := cleanETag(resp.Header.Get("ETag")); resp.StatusCode == 200 && tag != "" {
		return tag, nil
	}
	return "", fmt.Errorf("S3: %s", resp.Status)
}
