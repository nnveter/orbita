// Cases of the acceptance audit of 24.12.2026: each failed before it was
// fixed. ORBITA_AUDIT_LONG=1 and ORBITA_AUDIT_BOUNDARY=1 add the slow ones,
// ORBITA_AUDIT_TEST_POSTGRES=1 the one that needs a disposable PostgreSQL.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A valid MP4 can hold the final frame longer than the previous ones.
// Matching the packet count and all PTS is insufficient to match the duration.
func TestAuditLastFrameDuration(t *testing.T) {
	for _, mode := range []string{"virtual", "physical", "copy"} {
		t.Run(mode, func(t *testing.T) {
			f := newFarm(t)
			file := auditVideo(t, "hold.mp4", 12, "25", 25, "-bf", "0", "-bsf:v", "setts=duration=if(eq(N\\,299)\\,26\\,1)", "-movflags", "+faststart")
			ref := filepath.Join(t.TempDir(), "single.mp4")
			ffmpeg(t, "-i", file, "-fps_mode", "passthrough", "-enc_time_base", "demux", "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", ref)
			duration := func(p string) float64 {
				d, err := strconv.ParseFloat(fmt.Sprint(streams(t, p)[0]["duration"]), 64)
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			x, y := duration(file), duration(ref)
			if math.Abs(x-13) > 0.001 || math.Abs(y-13) > 0.001 {
				t.Fatalf("fixture and reference must both last 13s: %v, %v", x, y)
			}
			src := f.store("hold.mp4", file)
			f.start(f.node("one"))
			f.start(f.node("two"))
			id := f.launch(with(map[string]any{"source": src.ID, "split": mode}, nil))
			c := auditDone(t, f, id)
			got, report := f.fetch(c)
			z := duration(got)
			t.Logf("state=%s, source=%.6fs, single=%.6fs, distributed=%.6fs, report=%v", c.State, x, y, z, report)

			if dir := os.Getenv("ORBITA_AUDIT_EXPORT"); dir != "" && mode == "virtual" {
				for name, p := range map[string]string{"source.mp4": file, "single.mp4": ref, "orbita.mp4": got} {
					data, e := os.ReadFile(p)
					if e != nil {
						t.Fatal(e)
					}
					h, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
					if e != nil {
						t.Fatal(e)
					}
					if _, e = h.Write(data); e != nil {
						h.Close()
						t.Fatal(e)
					}
					if e = h.Close(); e != nil {
						t.Fatal(e)
					}
				}
			}
			same(t, got, ref, 29)
			if math.Abs(y-z) > 0.005 {
				t.Errorf("final duration changed by %.6fs despite matching all frame timestamps", z-y)
			}
		})
	}
}

// The MP4 index is intact. The last GOP is missing at a packet boundary.
// A successful publication of a shortened stream is a failure of this test.
func TestAuditIncompleteSource(t *testing.T) {
	for _, rate := range []string{"", "25"} {
		t.Run("fps_"+rate, func(t *testing.T) {
			f := newFarm(t)
			file := auditVideo(t, "in.mp4", 12, "25", 25, "-movflags", "+faststart")
			out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pos", "-of", "csv=p=0", file).Output()
			if err != nil {
				t.Fatal(err)
			}
			pos := strings.Fields(string(out))
			if len(pos) != 300 {
				t.Fatalf("expected 300 packets, got %d", len(pos))
			}
			k, err := strconv.ParseInt(strings.TrimSuffix(pos[275], ","), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Truncate(file, k); err != nil {
				t.Fatal(err)
			}
			header := streams(t, file)[0]
			t.Logf("header frames=%v, duration=%v, readable packets=%d", header["nb_frames"], header["duration"], len(times(t, file, "v:0")))
			src := f.store("in.mp4", file)
			f.start(f.node("a"))
			f.start(f.node("b"))
			id := f.launch(with(map[string]any{"source": src.ID, "fps": rate}, nil))
			c := f.wait(id, time.Minute)
			if c.State == "failed" {
				t.Log("rejected:", c.Error)
				return
			}
			got, report := f.fetch(c)
			t.Logf("state=%s report=%v; actual output packets=%d", c.State, report, len(times(t, got, "v:0")))
			if c.State == "done" {
				t.Fatal("truncated source was published as a successful output")
			}
		})
	}
}

func TestAuditHDRProfiles(t *testing.T) {
	for _, spec := range []struct{ codec, device string }{{"h265", "cpu"}, {"h265", "gpu"}, {"av1", "cpu"}} {
		t.Run(spec.codec+"_"+spec.device, func(t *testing.T) {
			f := newFarm(t)
			n := f.node("test")
			if spec.device == "gpu" {
				cards, err := queryNVIDIA()
				if err != nil || len(cards) == 0 || len(probedMedia()["ffmpeg.hevc_nvenc.10bit"]) == 0 {
					t.Skip("requires HEVC NVENC 10bit")
				}
				n.GPUs = cards
				n.GPU, n.GPUMiB, _ = cardTotals(cards)
				for k := range probedMedia() {
					n.Tools[k] = []string{"9.1"}
				}
			}
			file := filepath.Join(t.TempDir(), "hdr.mkv")
			ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24:duration=9", "-an", "-c:v", "libx265", "-preset", "veryfast", "-crf", "16", "-vf", "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le", "-g", "24", "-x265-params", "log-level=error:pools=2:hdr10=1:repeat-headers=1:master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50):max-cll=1000,400", file)
			src := f.store("hdr.mkv", file)
			f.start(n)
			id := f.launch(with(map[string]any{"source": src.ID, "codec": spec.codec, "device": spec.device}, nil))
			c := auditDone(t, f, id)
			got, report := f.fetch(c)
			t.Logf("state=%s report=%v", c.State, report)
			meta := func(p string) string {
				data, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-read_intervals", "%+#3", "-show_frames", "-show_streams", p).Output()
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			in, out := meta(file), meta(got)
			for _, x := range []string{"pix_fmt=yuv420p10le", "color_transfer=smpte2084", "color_primaries=bt2020", "side_data_type=Mastering display metadata", "max_content=1000", "max_average=400"} {
				if !strings.Contains(in, x) {
					t.Fatal("invalid fixture: missing", x)
				}
				if !strings.Contains(out, x) {
					t.Error("missing in published result:", x)
				}
			}
		})
	}
}

func TestAuditAmbiguousRedo(t *testing.T) {
	const doc = `orbita: 1
name: Two parallel stages
stages:
  - id: split
    type: split
    task: {program: {code: split}}
  - id: left
    type: parts
    after: [split]
    task: {program: {code: left}, input: {manifest: "${{ stages.split.job }}"}, distribute: {merge: parts}}
  - id: right
    type: parts
    after: [split]
    task: {program: {code: right}, input: {manifest: "${{ stages.split.job }}"}, distribute: {merge: parts}}
  - id: join
    type: reduce
    after: [left, right]
    redo: 1
    task: {program: {code: join}, input: {from: "${{ stages.right.job }}"}}
`
	r := newRobot(t, "a", "b")
	r.answer = func(j Job) Result {
		switch j.Stage {
		case "split":
			return Result{Output: "{\"version\":1,\"parts\":[{\"id\":\"same\"}]}"}
		case "join":
			if r.count("join") == 1 {
				return Result{Error: "bad input", Redo: []string{"same"}}
			}
		}
		return Result{Output: "ok"}
	}
	id := r.launch(workRequest{Action: "launch", Text: doc}).Chain
	r.until("finish", func() bool { return r.q.chain(id).State != "running" })
	t.Logf("left=%d right=%d join=%d", r.count("left"), r.count("right"), r.count("join"))
	if r.count("left") != 1 || r.count("right") != 2 {
		t.Error("reducer reads right, different stage repeated")
	}
}

func TestAuditRoundTripSDK(t *testing.T) {
	if _, err := exec.LookPath(python()); err != nil {
		t.Skip(err)
	}
	out, err := exec.Command(python(), "-c", "import json;from sdk.orbita import Split;s=Split();[s.part('p'+str(i),v) for i,v in enumerate([None, {}, [], '1', 'true','[2]',{'x':1}])]; print(json.dumps({'version':1,'parts':s.parts}))").Output()
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseManifest(out)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := newQueue(t)
	pp, err := (&fetchedManifest{manifest: m}).plan(q, "")
	if err != nil {
		t.Fatal(err)
	}
	for i, expected := range []string{"null", "{}", "[]", "\"1\"", "\"true\"", "\"[2]\"", "{\"x\":1}"} {
		cmd := exec.Command(python(), "-c", "import json;from sdk.orbita import Split;print(json.dumps(Split.read(),separators=(',',':')))")
		cmd.Stdin = strings.NewReader(pp[i].input)
		got, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(got)) != expected {
			t.Errorf("%s -> input %q -> %s", expected, pp[i].input, strings.TrimSpace(string(got)))
		}
	}
}

func TestAuditGenericMerge(t *testing.T) {
	r := newRobot(t, "a", "b")
	src := r.put("source.txt", "text")
	r.answer = func(j Job) Result {
		if j.Stage == "split" {
			return Result{Output: "{\"version\":1,\"parts\":[{\"id\":\"A\"},{\"id\":\"B\"}]}"}
		}
		return Result{Output: "ok"}
	}
	r.files = func(j Job) map[string]string {
		if j.Stage == "work" {
			return map[string]string{"result.bin": auditPart(j)}
		}
		return nil
	}
	id := r.launch(workRequest{Action: "launch", Text: splitChain, Params: map[string]any{"source": src.ID}}).Chain
	r.until("finish", func() bool { return r.q.chain(id).State != "running" })
	c := r.q.chain(id)
	var list []partResult
	if err := json.Unmarshal([]byte(c.stage("work").Output), &list); err != nil {
		t.Fatal(err)
	}
	if c.State != "done" {
		t.Errorf("valid independent file references (%d), reducer failed: %s", len(list), c.Error)
	}
}
func auditPart(j Job) string { return fmt.Sprint("data ", j.PartID) }

// A closed GOP every 97 frames at 25 fps -> 3.88 s, off the 30 fps grid.
func TestAuditResampleBoundaries(t *testing.T) {
	for _, mode := range []string{"virtual", "physical"} {
		t.Run(mode, func(t *testing.T) {
			f := newFarm(t)
			file := auditVideo(t, "in.mp4", 12, "25", 97)
			ref := filepath.Join(t.TempDir(), "single.mp4")
			ffmpeg(t, "-i", file, "-vf", "fps=30", "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", ref)
			src := f.store("in.mp4", file)
			f.start(f.node("a"))
			f.start(f.node("b"))
			id := f.launch(with(map[string]any{"source": src.ID, "fps": "30", "split": mode}, nil))
			c := auditDone(t, f, id)
			got, report := f.fetch(c)
			t.Logf("report=%v ref packets=%d", report, len(times(t, ref, "v:0")))
			same(t, got, ref, 29)
		})
	}
}

// Use normal storage operations between analysis and assembly.
func TestAuditVersion(t *testing.T) {
	for _, op := range []string{"rename", "replace"} {
		t.Run(op, func(t *testing.T) {
			f := newFarm(t)
			src := f.store("movie.mp4", auditVideo(t, "movie.mp4", 12, "25", 25))
			var once sync.Once
			f.before = func(_ string, j Job) *Result {
				if j.Stage == "encode" {
					once.Do(func() {
						f.q.Lock()
						defer f.q.Unlock()
						if op == "rename" {
							_, err := f.q.fsAction(fsRequest{Action: "rename", IDs: []string{src.ID}, Name: "renamed.mp4"}, nil, time.Now())
							if err != nil {
								t.Errorf("rename failed: %v", err)
							}
						} else {
							f.q.Unlock()
							_, err := f.q.storeText("", "movie.mp4", []byte("different content"))
							f.q.Lock()
							if err != nil {
								t.Errorf("replace failed: %v", err)
							}
						}
					})
				}
				return nil
			}
			f.start(f.node("a"))
			f.start(f.node("b"))
			id := f.launch(with(map[string]any{"source": src.ID}, nil))
			c := auditDone(t, f, id)
			got, report := f.fetch(c)
			t.Logf("report=%v", report)
			if len(times(t, got, "v:0")) != 300 {
				t.Error("wrong version of input")
			}
		})
	}
}

func TestAuditPlanForDifferentParts(t *testing.T) {
	r := newRobot(t, "a")
	r.step()
	r.put("m.json", "{\"version\":1,\"parts\":[{\"id\":\"light\"},{\"id\":\"heavy\",\"resources\":{\"cpu\":16}}]}")
	spec := "orbita: 1\nname: capacity\ntask: {program: {code: x}, input: {manifest: m.json}, distribute: {merge: parts}, resources: {cpu: 1, memory_mib: 256}}"
	var p taskPlan
	if err := work(r.url, "admin", workRequest{Action: "launch", Check: true, Text: spec}, &p); err != nil {
		t.Fatal(err)
	}
	t.Logf("on 2 CPUs: state=%s start=%d runs=%d text=%s warnings=%v", p.State, p.Start, p.Runs, p.Text, p.Warnings)
	if p.Start > 1 || p.State == "ready" && len(p.Warnings) == 0 {
		t.Error("check did not account for 16-CPU part")
	}
}

func TestAuditMissingCodec(t *testing.T) {
	f := newFarm(t)
	src := f.store("in.mp4", auditVideo(t, "in.mp4", 8, "25", 25))
	n := f.node("cpu")
	delete(n.Tools, "ffmpeg.libx265")
	f.start(n)
	waitFor(t, "active node", func() bool { f.q.Lock(); defer f.q.Unlock(); return len(f.q.nodes) == 1 })
	id := f.launch(with(map[string]any{"source": src.ID, "device": "cpu", "codec": "h265"}, nil))
	waitFor(t, "decision", func() bool {
		f.q.Lock()
		defer f.q.Unlock()
		return f.q.chain(id).State != "running" || f.q.chain(id).stage("encode").Job != ""
	})
	f.q.Lock()
	defer f.q.Unlock()
	c := f.q.chain(id)
	if c.State == "failed" {
		t.Log(c.Error)
		return
	}
	parts := byGroup(f.q.Jobs)[c.stage("encode").Job]
	if len(parts) == 0 {
		t.Fatal("no parts")
	}
	j := parts[0]
	if no := f.q.refusal(j, n); no.Code != "" {
		t.Errorf("state=%s, tools=%v, refusal=%v", c.State, j.Tools, no)
	}
}

// The timeline of a 90-minute film with the default 45s parts, using 2 fps
// at low resolution so this checks orchestration and the 64 KiB boundary only.
func TestAuditLongTimeline(t *testing.T) {
	if os.Getenv("ORBITA_AUDIT_LONG") != "1" {
		t.Skip("set ORBITA_AUDIT_LONG=1")
	}
	f := newFarm(t)
	file := filepath.Join(t.TempDir(), "ninety.mp4")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=128x72:rate=2:duration=5400", "-an", "-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-g", "90", "-sc_threshold", "0", file)
	src := f.store("ninety.mp4", file)
	for i := range 3 {
		f.start(f.node(fmt.Sprintf("test-%d", i)))
	}
	id := f.launch(map[string]any{"source": src.ID, "cpu": 1, "preset": "veryfast", "parallel": 6, "keep": true})
	c := f.wait(id, 6*time.Minute)
	enc := c.stage("encode")
	t.Logf("state=%s error=%s groups=%d cut=%v output=%d", c.State, c.Error, len(f.starts("encode")), enc.Cut, len(enc.Output))
	if c.State != "done" {
		t.Fatal(c.Error)
	}
	got, report := f.fetch(c)
	var plan map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(c.stage("analyze").Output)), &plan); err != nil {
		t.Fatal(err)
	}
	t.Logf("analyzed seconds=%v report=%v", plan["seconds"], report)
	// How long parts are depends on the places on the devices; each runs once.
	if n := report["parts"].(float64); n < 30 || int(n) != len(f.starts("encode")) || len(times(t, got, "v:0")) != 10800 {
		t.Error("bad part/frame count")
	}
}

func auditVideo(t *testing.T, name string, seconds int, rate string, gop int, extra ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	args := []string{"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=320x180:rate=%s:duration=%d", rate, seconds),
		"-an", "-c:v", "libx264", "-preset", "veryfast", "-crf", "17", "-pix_fmt", "yuv420p", "-g", fmt.Sprint(gop), "-sc_threshold", "0", "-bf", "3"}
	ffmpeg(t, append(append(args, extra...), file)...)
	return file
}

func auditDone(t *testing.T, f *farm, id string) ChainRun {
	t.Helper()
	c := f.wait(id, 90*time.Second)
	if c.State != "done" {
		f.q.Lock()
		defer f.q.Unlock()
		for _, j := range f.q.Jobs {
			if j.State == "failed" {
				t.Logf("%s/%s: %s", j.Stage, j.PartID, j.Error)
			}
		}
		t.Fatalf("state=%s: %s", c.State, c.Error)
	}
	return c
}

func TestAuditRedoAfterCleanup(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep_%v", keep), func(t *testing.T) {
			f := newFarm(t)
			file := f.store("in.mp4", auditVideo(t, "in.mp4", 12, "25", 25))
			f.start(f.node("a"))
			f.start(f.node("b"))
			id := f.launch(with(map[string]any{"source": file.ID, "keep": keep}, nil))
			c := auditDone(t, f, id)
			before := f.starts("encode")
			t.Logf("clean=%s before=%v", c.stage("clean").State, before)
			if len(before) < 3 {
				t.Fatal("need at least three segments")
			}
			if err := work(f.url, "admin", workRequest{Action: "chain-redo", ID: id, Stage: "encode", workMore: workMore{Parts: []string{"000002"}}}, nil); err != nil {
				t.Fatal(err)
			}
			c = auditDone(t, f, id)
			after := f.starts("encode")
			t.Logf("after=%v, join=%v", after, f.starts("join"))
			before["000002"]++
			if !reflect.DeepEqual(before, after) {
				t.Errorf("repeating 000002 should produce %v, got %v", before, after)
			}
			got, _ := f.fetch(c)
			if len(times(t, got, "v:0")) != 300 {
				t.Error("lost frames")
			}
		})
	}
}

func TestAuditNumericID(t *testing.T) {
	r := newRobot(t, "a")
	r.put("m.json", `{"version":1,"parts":[{"id":"2","input":"two"},{"id":"1","input":"one"}]}`)
	out := r.launch(workRequest{Action: "launch", Text: "orbita: 1\nname: numeric\ntask: {program: {code: x}, input: {manifest: m.json}, distribute: {merge: parts}, resources: {memory_mib: 256}}"})
	r.until("first completion", func() bool { j, _ := r.q.find(out.ID); return j.State == "done" })
	r.ran = nil
	if err := work(r.url, "admin", workRequest{Action: "chain-redo", ID: out.ID, workMore: workMore{Parts: []string{"1"}}}, nil); err != nil {
		t.Fatal(err)
	}
	r.until("second completion", func() bool { j, _ := r.q.find(out.ID); return j.State == "done" })
	if !reflect.DeepEqual(r.ran, []string{":one"}) {
		t.Errorf("redo id=1 ran %v", r.ran)
	}
}

func TestAuditAutoLabels(t *testing.T) {
	f := newFarm(t)
	file := f.store("in.mp4", auditVideo(t, "in.mp4", 9, "25", 25))
	cpu := f.node("cpu")
	cpu.Labels = []string{"allowed"}
	card := f.node("card", "ffmpeg.h264_nvenc")
	card.GPUs = []gpuCard{{Index: 0, Name: "RTX", Vendor: nvidia, MiB: 8192}}
	card.GPU, card.GPUMiB, _ = cardTotals(card.GPUs)
	card.Labels = []string{"other"}
	f.start(cpu)
	f.start(card)
	waitFor(t, "two nodes", func() bool { f.q.Lock(); defer f.q.Unlock(); return len(f.q.nodes) == 2 })
	id := f.launch(with(map[string]any{"source": file.ID, "labels": "allowed", "device": "auto"}, nil))
	waitFor(t, "encoder chosen", func() bool {
		f.q.Lock()
		defer f.q.Unlock()
		return f.q.chain(id).State != "running" || f.q.chain(id).stage("encode").Job != ""
	})
	f.q.Lock()
	defer f.q.Unlock()
	c := f.q.chain(id)
	if c.State == "failed" {
		t.Fatal(c.Error)
	}
	parts := byGroup(f.q.Jobs)[c.stage("encode").Job]
	if len(parts) == 0 {
		t.Fatal("no parts")
	}
	j := parts[0]
	a, b := f.q.refusal(j, cpu), f.q.refusal(j, card)
	t.Logf("tools=%v labels=%v CPU=%v card=%v", j.Tools, j.Labels, a, b)
	if a.Code != "" && b.Code != "" {
		t.Error("auto picked a profile that neither device can run")
	}
}

func TestAuditVideoVariants(t *testing.T) {
	for _, v := range []struct {
		name, file, rate string
		gop              int
		src              []string
		params           map[string]any
		ref              string
	}{
		{"physical_long_gop", "in.mp4", "25", 9999, nil, map[string]any{"split": "physical"}, ""},
		{"physical_fps", "in.mp4", "25", 50, nil, map[string]any{"split": "physical", "fps": "23.976"}, "fps=24000/1001"},
		{"virtual_fps", "in.mp4", "25", 50, nil, map[string]any{"fps": "23.976"}, "fps=24000/1001"},
		{"numeric_filename", "000001.mp4", "25", 25, nil, nil, ""},
		{"copy", "in.mp4", "25", 25, nil, map[string]any{"split": "copy"}, ""},
		{"offset", "in.mp4", "25", 50, []string{"-output_ts_offset", "2.375"}, nil, ""},
		{"fractional", "in.mp4", "30000/1001", 45, nil, map[string]any{"segment": 2.21}, ""},
		{"ts", "in.ts", "25", 25, nil, nil, ""},
		{"mkv_fps", "in.mkv", "24000/1001", 39, nil, map[string]any{"fps": "30"}, "fps=30"},
		{"vfr_mkv", "in.mkv", "60", 60, []string{"-vf", "select='not(mod(n,2))+gt(mod(n,240),180)'", "-fps_mode", "vfr"}, nil, ""},
	} {
		t.Run(v.name, func(t *testing.T) {
			f := newFarm(t)
			src := auditVideo(t, v.file, 12, v.rate, v.gop, v.src...)
			file := f.store("Кино/"+v.file, src)
			f.start(f.node("alpha"))
			f.start(f.node("beta"))
			id := f.launch(with(map[string]any{"source": file.ID}, v.params))
			c := auditDone(t, f, id)
			got, report := f.fetch(c)
			t.Logf("result=%v agents=%v", report, f.starts("encode"))
			if report["parts"].(float64) < 2 {
				t.Errorf("12 s with 4 s segments ran as one task")
			}
			ref := filepath.Join(t.TempDir(), "single.mp4")
			args := []string{"-i", src}
			if v.ref != "" {
				args = append(args, "-vf", v.ref)
			} else {
				args = append(args, "-fps_mode", "passthrough", "-enc_time_base", "demux")
			}
			args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", ref)
			ffmpeg(t, args...)
			a, b := times(t, got, "v:0"), times(t, ref, "v:0")
			if len(a) > 0 && len(b) > 0 {
				t.Logf("got=%d [%.6f..%.6f], ref=%d [%.6f..%.6f]", len(a), a[0], a[len(a)-1], len(b), b[0], b[len(b)-1])
			}
			if len(a) == len(b) {
				for i := range a {
					if math.Abs((a[i]-a[0])-(b[i]-b[0])) > 0.0021 {
						t.Logf("PTS mismatch at %d", i)
						break
					}
				}
			}
			same(t, got, ref, 29)
		})
	}
}

func TestAuditDefaultsInManifest(t *testing.T) {
	r := newRobot(t, "a")
	r.put("m.json", `{"version":1,"parts":[{"id":"A","resources":{"timeout":900,"disk_mib":2048}},{"id":"B"}]}`)
	out := r.launch(workRequest{Action: "launch", Text: "orbita: 1\nname: defaults\ntask: {program: {code: x}, input: {manifest: m.json}, distribute: {merge: parts}, resources: {cpu: 1, memory_mib: 256, disk_mib: 32, timeout: 15}}"})
	r.q.Lock()
	defer r.q.Unlock()
	for _, p := range byGroup(r.q.Jobs)[out.ID] {
		t.Logf("id=%s timeout=%d disk=%d", p.PartID, p.Timeout, p.DiskMiB)
		if p.PartID == "B" && (p.Timeout != 15 || p.DiskMiB != 32) {
			t.Error("B inherited the overrides of A")
		}
	}
}

func TestAuditManifestTrailingData(t *testing.T) {
	for _, ending := range []string{"]", "}", "\n] trailing"} {
		if _, err := parseManifest([]byte(`{"version":1,"parts":[{"id":"x"}]}` + ending)); err == nil {
			t.Errorf("accepted trailing %q", strings.TrimSpace(ending))
		}
	}
}

func TestAuditS3Range(t *testing.T) {
	_, base := newMain(t)
	var k map[string]string
	if err := call(base, "storage/s3-key-create", "admin", map[string]string{"Name": "review"}, &k); err != nil {
		t.Fatal(err)
	}
	c := s3Client{t, base, k["ID"], k["Secret"]}
	if code, out := c.do("PUT", "/data", nil, sha256Hex(nil), nil); code != 200 {
		t.Fatal(code, out)
	}
	content := make([]byte, 192*1024+53)
	for i := range content {
		content[i] = byte((i*37 + i/193) % 251)
	}
	if code, out := c.do("PUT", "/data/video.bin", bytes.NewReader(content), sha256Hex(content), nil); code != 200 {
		t.Fatal(code, out)
	}
	for _, v := range []struct {
		header   string
		status   int
		expected []byte
	}{
		{"bytes=0-0", 206, content[:1]},
		{"bytes=65532-65600", 206, content[65532:65601]},
		{"bytes=131071-", 206, content[131071:]},
		{"bytes=-453", 206, content[len(content)-453:]},
		{"bytes=196608-999999", 206, content[196608:]},
		{"bytes=196661-", 416, nil},
	} {
		code, out := c.do("GET", "/data/video.bin", nil, "UNSIGNED-PAYLOAD", map[string]string{"Range": v.header})
		t.Logf("%s -> HTTP %d, %d bytes", v.header, code, len(out))
		if code != v.status || code == 206 && out != string(v.expected) {
			t.Errorf("%s, expected %d and %d bytes", v.header, v.status, len(v.expected))
		}
	}
}

// Explicit opt-in. Use only a disposable PostgreSQL instance; never a production DSN.
func TestAuditPostgresVideoRestart(t *testing.T) {
	if os.Getenv("ORBITA_AUDIT_TEST_POSTGRES") != "1" {
		t.Skip("requires a disposable PostgreSQL instance")
	}
	needMedia(t)
	if _, err := exec.LookPath(python()); err != nil {
		t.Skip(err)
	}
	dsn := postgresTestURL(t)
	old := workRoot
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot = old })
	file := filepath.Join(t.TempDir(), "jobs.json")
	start := func() (*farm, func()) {
		q, err := openQueueWithDatabase(file, dsn)
		if err != nil {
			t.Fatal(err)
		}
		q.adoptBuffered()
		f := &farm{t: t, q: q, url: newMainFor(t, q), stop: map[string]context.CancelFunc{}}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); q.chainLoop(ctx) }()
		closeAll := sync.OnceFunc(func() {
			f.mu.Lock()
			for _, s := range f.stop {
				s()
			}
			f.mu.Unlock()
			f.wg.Wait()
			cancel()
			<-done
			q.pg.close()
		})
		t.Cleanup(closeAll)
		return f, closeAll
	}
	f, stop := start()
	src := f.store("test.mp4", auditVideo(t, "test.mp4", 24, "25", 25))
	a := f.node("first")
	a.CPU = 2
	f.start(a)
	id := f.launch(with(map[string]any{"source": src.ID, "segment": 2, "parallel": 1, "keep": true}, nil))
	finished := func() map[string]string {
		m := map[string]string{}
		f.q.Lock()
		defer f.q.Unlock()
		for _, j := range f.q.Jobs {
			if j.Stage == "encode" && j.PartID != "" && j.State == "done" {
				m[j.PartID] = j.ID
			}
		}
		return m
	}
	waitFor(t, "two finished parts", func() bool { return len(finished()) >= 2 })
	f.kill("first")
	f.wg.Wait()
	before := finished()
	stop()
	f2, _ := start()
	f2.start(f2.node("second"))
	c := auditDone(t, f2, id)
	got, report := f2.fetch(c)
	after := f2.starts("encode")
	t.Logf("done before restart=%d, encoded afterward=%d, result=%v", len(before), len(after), report)
	for p := range before {
		if after[p] != 0 {
			t.Errorf("repeated finished part %s", p)
		}
	}
	if len(before) == 0 || len(after) == 0 || len(before)+len(after) != 12 || len(times(t, got, "v:0")) != 600 || len(f2.starts("analyze")) != 0 {
		t.Error("wrong set of runs after restart")
	}
}

func TestAuditCachedRange(t *testing.T) {
	// Simulate a read error on disk that does not change the block length.
	old := workRoot
	workRoot = t.TempDir()
	t.Cleanup(func() { workRoot = old })
	source := bytes.Repeat([]byte{1, 2, 3, 4}, 8192)
	reads := 0
	open := func() *rangeFile {
		return &rangeFile{ctx: t.Context(), id: "test-source", size: int64(len(source)), net: &moved{}, whole: func(ctx context.Context, off, n int64) ([]byte, error) {
			reads++
			return bytes.Clone(source[off : off+n]), nil
		}}
	}
	block, err := open().block(0)
	if err != nil || !bytes.Equal(block, source) {
		t.Fatal("initial read failed", err)
	}
	name := rangeKey{"test-source", 0}.path()
	cached, err := os.ReadFile(name)
	if err != nil {
		t.Skip("no disk cache", err)
	}
	cached[100] ^= 1
	if err := os.WriteFile(name, cached, 0600); err != nil {
		t.Fatal(err)
	}
	next, err := open().block(0)
	t.Logf("source reads=%d, cached data equal to original=%v, error=%v", reads, bytes.Equal(next, source), err)
	if err == nil && !bytes.Equal(next, source) {
		t.Error("a damaged cache block was served as a correct input")
	}
}

// Deliberately opt in. This test needs a device with real 4K HEVC NVENC.
func TestAudit4KNVENC(t *testing.T) {
	if os.Getenv("ORBITA_AUDIT_LONG") != "1" {
		t.Skip("set ORBITA_AUDIT_LONG=1")
	}
	f := newFarm(t)
	cards, err := queryNVIDIA()
	capabilities := probedMedia()
	if err != nil || len(cards) == 0 || len(capabilities["ffmpeg.hevc_nvenc.4k"]) == 0 || len(capabilities["ffmpeg.hevc_nvenc.10bit"]) == 0 {
		t.Skip("requires HEVC NVENC 4K and 10 bit")
	}
	n := f.node("nv")
	n.GPUs = cards
	n.GPU, n.GPUMiB, _ = cardTotals(cards)
	for k, v := range capabilities {
		if len(v) > 0 {
			n.Tools[k] = []string{v[0].version}
		}
	}
	t.Logf("device=%s, sessions=%d", n.GPU, encodeSessions(n))
	if n.GPUMiB < 2500 {
		t.Skip("requires at least 2500 MiB of GPU memory")
	}
	path := filepath.Join(t.TempDir(), "big.mp4")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=3840x2160:rate=24:duration=12", "-an", "-c:v", "libx264", "-preset", "ultrafast", "-threads", "4", "-crf", "23", "-pix_fmt", "yuv420p", "-g", "48", "-bf", "2", "-sc_threshold", "0", path)
	src := f.store("big.mp4", path)
	f.start(n)
	id := f.launch(with(map[string]any{"source": src.ID, "codec": "h265", "depth": "10", "device": "gpu", "parallel": 2, "cpu": 2}, nil))
	c := f.wait(id, 3*time.Minute)
	if c.State != "done" {
		t.Fatal(c.State, c.Error)
	}
	got, report := f.fetch(c)
	v := streams(t, got)[0]
	t.Logf("result=%v, profile=%v depth=%v width=%v height=%v duration=%v", report, v["profile"], v["pix_fmt"], v["width"], v["height"], v["duration"])
	if fmt.Sprint(report["encoder"]) != "[hevc_nvenc]" || report["parts"] != float64(3) || v["codec_name"] != "hevc" || v["width"] != float64(3840) || v["height"] != float64(2160) || v["pix_fmt"] != "yuv420p10le" {
		t.Error("wrong output profile")
	}
	pts := times(t, got, "v:0")
	if len(pts) != 288 {
		t.Fatal("got frames", len(pts))
	}
	for i, x := range pts {
		if math.Abs(x-float64(i)/24) > 0.001 {
			t.Fatal("wrong timestamp", i, x)
		}
	}
	if b, err := exec.Command("ffmpeg", "-v", "error", "-nostdin", "-xerror", "-threads", "4", "-i", got, "-map", "0:v:0", "-f", "null", "-").CombinedOutput(); err != nil || len(b) != 0 {
		t.Errorf("decode: %v %s", err, b)
	}
}

func TestAuditDefaultWeight(t *testing.T) {
	r := newRobot(t, "a")
	r.put("weights.json", `{"version":1,"parts":[{"id":"heavy","weight":3},{"id":"normal"}]}`)
	o := r.launch(workRequest{Action: "launch", Text: "orbita: 1\nname: weights\ntask: {program: {code: x}, input: {manifest: weights.json}, distribute: {merge: parts}, resources: {cpu: 1, memory_mib: 256}}"})
	r.q.Lock()
	defer r.q.Unlock()
	jobs := append([]Job(nil), byGroup(r.q.Jobs)[o.ID]...)
	if len(jobs) != 2 {
		t.Fatal(len(jobs))
	}
	for i := range jobs {
		if jobs[i].PartID == "heavy" {
			jobs[i].State = "done"
		} else {
			jobs[i].State = "pending"
		}
	}
	p := r.q.workShare(pointers(jobs))
	if p == nil {
		t.Fatal("absent share")
	}
	t.Logf("one of two completed, weights 3 and unspecified, share=%.2f", *p)
	if math.Abs(*p-0.75) > .0001 {
		t.Errorf("want 0.75 according to the default weight of 1 in manifestPart")
	}
}

func TestAuditFUSESeek(t *testing.T) {
	if ok, why := canMount(true); !ok {
		t.Skip(why)
	}
	a := newRealAgent(t)
	a.n.CanMount = true
	data := make([]byte, 34<<20+53)
	for i := range data {
		data[i] = byte((i*37 + i/193) % 251)
	}
	src, err := a.q.upload(t.Context(), bytes.NewReader(data), StoredFile{ID: randomID(), Name: "Media/data.bin", Replicas: 1, Created: time.Now().Unix()}, 9<<20, 1<<40)
	if err != nil || len(src.Chunks) < 4 {
		t.Fatalf("chunks=%v, error=%v", len(src.Chunks), err)
	}
	a.launch(`orbita: 1
name: FUSE arbitrary offsets
task:
  program:
    language: py
    code: |
      import os
      with open(os.path.join(os.environ["CLUSTER_MOUNT"], "data.bin"), "rb", buffering=0) as f:
          size = f.seek(0, 2)
          assert size == (34 << 20) + 53
          for i in [size-69, 0, (9<<20)-25, (18<<20)-60, (1<<20)-21, (27<<20)-111, 1341, (9<<20)-25]:
              f.seek(i)
              result = f.read(13000)
              assert result == bytes((j*37+j//193)%251 for j in range(i,min(size, i+13000)))
          print("checked 8 seeks")
  environment:
    mounts: [{folder: Media, write: false, mode: mount}]
  resources: {memory_mib: 256}
`)
	r := a.run(t.Context())
	if len(r) != 1 || r[0].Error != "" || !strings.Contains(r[0].Output, "checked 8 seeks") {
		t.Fatalf("%+v", r)
	}
	t.Logf("bytes=%d stored chunks=%d, %s", len(data), len(src.Chunks), r[0].Output)
}

// Test only the first stage of a 33m20s closed-GOP video, including its real
// output uploader. Running 1000 independent probes is intentionally opt-in.
func TestAuditPhysicalFileLimit(t *testing.T) {
	if os.Getenv("ORBITA_AUDIT_BOUNDARY") != "1" {
		t.Skip("requires ORBITA_AUDIT_BOUNDARY=1")
	}
	f := newFarm(t)
	file := filepath.Join(t.TempDir(), "thousand.mp4")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=128x72:rate=2:duration=2000", "-an", "-c:v", "libx264", "-preset", "veryfast", "-threads", "2", "-pix_fmt", "yuv420p", "-g", "4", "-bf", "0", "-sc_threshold", "0", file)
	src := f.store("thousand.mp4", file)
	n := f.node("test")
	a := &realAgent{t, f.q, f.url, n}
	a.poll(nil)
	id := f.launch(with(map[string]any{"source": src.ID, "segment": 2, "split": "physical"}, nil))
	var jobs []Job
	waitFor(t, "analyze assigned", func() bool { jobs = a.poll(nil); return len(jobs) > 0 })
	if len(jobs) != 1 || jobs[0].Stage != "analyze" || jobs[0].Chain != id {
		t.Fatal("unexpected job")
	}
	j := jobs[0]
	done := make(chan Result, 1)
	go func() { done <- execute(t.Context(), j, nil, f.url, "worker", n) }()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			var other []Job
			if err := call(f.url, "poll", "worker", Poll{Node: n, Active: []string{j.ID}}, &other); err != nil {
				t.Fatal(err)
			}
		case r := <-done:
			t.Logf("analyze error=%q output=%s", r.Error, r.Output)
			if r.Error != "" {
				t.Fatal("analyze could not return segments and manifest together")
			}
			return
		}
	}
}

func pointers(jobs []Job) []*Job {
	out := make([]*Job, len(jobs))
	for i := range jobs {
		out[i] = &jobs[i]
	}
	return out
}
