package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A program larger than one request arrives in parts, goes on after a broken
// one, belongs to its sender and runs.
func TestProgramInParts(t *testing.T) {
	a := newRealAgent(t)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("main.py")
	io.WriteString(w, "import os\nprint(os.path.getsize('data.bin'))\n")
	w, _ = z.CreateHeader(&zip.FileHeader{Name: "data.bin", Method: zip.Store})
	io.CopyN(w, rand.Reader, 40<<20)
	z.Close()
	breaks := 0
	send := func(key string) func(string, io.Reader, int64, any) error {
		return func(query string, body io.Reader, size int64, out any) error {
			if breaks++; breaks == 2 { // half a part arrives, no answer comes
				io.CopyN(io.Discard, body, size/2)
				return errors.New("broken")
			}
			req, _ := http.NewRequest("POST", a.url+"/work/program?"+query, body)
			req.ContentLength = size
			req.Header.Set("Authorization", "Bearer "+key)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				msg, _ := io.ReadAll(resp.Body)
				return refusal{errors.New(string(msg))}
			}
			return json.NewDecoder(resp.Body).Decode(out)
		}
	}
	kept, err := sendProgram(send("admin"), "project.zip", bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil || kept.Module != digest(b.Bytes()) || kept.Size != int64(b.Len()) || breaks < 4 {
		t.Fatal(err, kept, breaks)
	}
	j := a.launch("orbita: 1\nname: big\ntask:\n  program: {module: " + kept.Module + ", file: project.zip, command: python main.py}\n  resources: {memory_mib: 256}\n")
	a.run(t.Context())
	a.q.Lock()
	out := strings.TrimSpace(a.q.output(a.q.Jobs[a.q.position(j.ID)]))
	a.q.Unlock()
	if out != "41943040" {
		t.Fatalf("%q %s", out, a.job(j.ID).Error)
	}
	old := currentLimits.Load()
	small := limits()
	small.ProgramMiB = 1
	currentLimits.Store(&small)
	defer currentLimits.Store(old)
	if _, err := sendProgram(send("admin"), "x.zip", bytes.NewReader(b.Bytes()), int64(b.Len())); err == nil || !strings.Contains(err.Error(), "больше 1 МиБ") {
		t.Fatal(err)
	}
	if _, err := sendProgram(send("wrong"), "x.zip", bytes.NewReader([]byte("x")), 1); err == nil {
		t.Fatal("a stranger may not send programs")
	}
}
