package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// farm is Main with several agents that really run programs, all in this
// process.
type farm struct {
	t    *testing.T
	q    *queue
	url  string
	mu   sync.Mutex
	stop map[string]context.CancelFunc
	wg   sync.WaitGroup
	// before may change or refuse a run on a device.
	before func(agent string, j Job) *Result
	ran    []string // "agent stage part" of every run
}

var probedMedia = sync.OnceValue(func() map[string][]foundTool { return probeMedia("ffmpeg", "7.1") })

func newFarm(t *testing.T) *farm {
	t.Helper()
	needMedia(t)
	if _, err := exec.LookPath(python()); err != nil {
		t.Skip("needs Python")
	}
	old := workRoot
	workRoot = t.TempDir()
	q, url := newMain(t)
	f := &farm{t: t, q: q, url: url, stop: map[string]context.CancelFunc{}}
	ctx, cancel := context.WithCancel(context.Background())
	go q.chainLoop(ctx)
	t.Cleanup(func() {
		cancel()
		f.mu.Lock()
		for _, s := range f.stop {
			s()
		}
		f.mu.Unlock()
		f.wg.Wait()
		workRoot = old
	})
	return f
}

func (f *farm) node(name string, tools ...string) Node {
	n := node(name, 4)
	n.MiB, n.Code, n.Level, n.ReadsBlobs = 16384, true, agentLevel, true
	n.DiskMiB, n.FreeDiskMiB = 200_000, 200_000
	n.Tools = map[string][]string{"ffmpeg": {"7.1"}, "ffprobe": {"7.1"}, "python": {"3.12"}}
	for x := range probedMedia() {
		if !hardwareTool(x) {
			n.Tools[x] = []string{"7.1"}
		}
	}
	for _, x := range tools {
		n.Tools[x] = []string{"7.1"}
	}
	return n
}

// start lets a device work until it is stopped. A stopped device goes silent
// like one that lost its power: its runs end and nothing is reported.
func (f *farm) start(n Node) {
	ctx, cancel := context.WithCancel(context.Background())
	f.mu.Lock()
	f.stop[n.Name] = cancel
	f.mu.Unlock()
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		active, results := map[string]bool{}, map[string]Result{}
		var mu sync.Mutex
		var runs sync.WaitGroup
		defer runs.Wait()
		for ctx.Err() == nil {
			mu.Lock()
			p := Poll{Node: n, Results: results}
			results = map[string]Result{}
			for id := range active {
				p.Active = append(p.Active, id)
			}
			mu.Unlock()
			var jobs []Job
			if err := call(f.url, "poll", "worker", p, &jobs); err != nil {
				time.Sleep(50 * time.Millisecond)
				mu.Lock()
				for id, r := range p.Results {
					results[id] = r
				}
				mu.Unlock()
				continue
			}
			for _, j := range jobs {
				mu.Lock()
				_, over := results[j.ID] // finished while Main was answering
				known := active[j.ID] || over
				if over {
					mu.Unlock()
					continue
				}
				active[j.ID] = true
				mu.Unlock()
				if known {
					continue
				}
				f.mu.Lock()
				f.ran = append(f.ran, n.Name+" "+j.Stage+" "+j.PartID)
				before := f.before
				f.mu.Unlock()
				runs.Add(1)
				go func() {
					defer runs.Done()
					var r Result
					if before != nil {
						if x := before(n.Name, j); x != nil {
							r = *x
						}
					}
					if r.Error == "" && ctx.Err() == nil {
						r = execute(ctx, j, nil, f.url, "worker", n)
					}
					mu.Lock()
					delete(active, j.ID)
					if ctx.Err() == nil {
						results[j.ID] = r
					}
					mu.Unlock()
				}()
			}
			time.Sleep(30 * time.Millisecond)
		}
	}()
}

func (f *farm) kill(name string) {
	f.mu.Lock()
	f.stop[name]()
	f.mu.Unlock()
	f.q.Lock()
	defer f.q.Unlock()
	for id, l := range f.q.leases {
		if f.q.nodes[l.Owner].Name == name {
			l.Until = time.Now().Add(-time.Second)
			f.q.leases[id] = l
		}
	}
	for id, p := range f.q.nodes {
		if p.Name == name {
			p.Seen = time.Now().Add(-time.Hour)
			f.q.nodes[id] = p
		}
	}
}

func (f *farm) store(name, file string) StoredFile {
	f.t.Helper()
	in, err := os.Open(file)
	if err != nil {
		f.t.Fatal(err)
	}
	defer in.Close()
	s, err := f.q.upload(context.Background(), in, StoredFile{ID: randomID(), Name: name, Replicas: 1, Created: time.Now().Unix()}, 1<<20, 1<<40)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *farm) launch(params map[string]any) string {
	f.t.Helper()
	var out started
	if err := work(f.url, "admin", workRequest{Action: "launch", Template: builtinID + "video-distributed", Params: params}, &out); err != nil {
		f.t.Fatal(err)
	}
	return out.Chain
}

func (f *farm) run(id string) ChainRun {
	f.q.Lock()
	defer f.q.Unlock()
	return *f.q.chain(id)
}

func (f *farm) wait(id string, limit time.Duration) ChainRun {
	f.t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if c := f.run(id); c.State != "running" {
			return c
		}
	}
	c := f.run(id)
	f.t.Fatalf("the chain does not end: %+v", c.Stages)
	return c
}

func (f *farm) done(id string) ChainRun {
	f.t.Helper()
	c := f.wait(id, 3*time.Minute)
	if c.State != "done" {
		for _, s := range c.Stages {
			f.t.Logf("%s: %s %s", s.ID, s.State, s.Error)
		}
		f.t.Fatal(c.Error)
	}
	return c
}

// fetch saves the finished video and returns its path and the report of the
// assembly.
func (f *farm) fetch(c ChainRun) (string, map[string]any) {
	f.t.Helper()
	s := c.stage("join")
	if len(s.Files) != 1 {
		f.t.Fatalf("files of the assembly: %+v", s.Files)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(s.Output), &report); err != nil {
		f.t.Fatal(err, s.Output)
	}
	f.q.Lock()
	file := *f.q.storedFile(s.Files[0].File)
	f.q.Unlock()
	path := filepath.Join(f.t.TempDir(), baseName(file.Name))
	out, err := os.Create(path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer out.Close()
	rd := f.q.openFile(file)
	defer rd.Close()
	if _, err := io.Copy(out, rd); err != nil {
		f.t.Fatal(err)
	}
	return path, report
}

func ffmpeg(t *testing.T, args ...string) {
	t.Helper()
	if b, err := exec.Command("ffmpeg", append([]string{"-hide_banner", "-nostdin", "-y", "-v", "error"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, b)
	}
}

// times are the time stamps of a stream in seconds, in order.
func times(t *testing.T, file, stream string) []float64 {
	t.Helper()
	b, err := exec.Command("ffprobe", "-v", "error", "-select_streams", stream, "-show_entries", "packet=pts_time,flags", "-of", "csv=p=0", file).Output()
	if err != nil {
		t.Fatal(file, err)
	}
	var out []float64
	for _, l := range strings.Fields(string(b)) {
		v := strings.Split(l, ",")
		if x, err := strconv.ParseFloat(v[0], 64); err == nil && !strings.Contains(v[1], "D") {
			out = append(out, x)
		}
	}
	slices.Sort(out)
	return out
}

func streams(t *testing.T, file string) []map[string]any {
	t.Helper()
	b, err := exec.Command("ffprobe", "-v", "error", "-show_streams", "-of", "json", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Streams []map[string]any }
	json.Unmarshal(b, &out)
	return out.Streams
}

// same compares a distributed result with one made by a single FFmpeg: the
// frames, their times and their contents.
func same(t *testing.T, got, want string, psnr float64) {
	t.Helper()
	a, b := times(t, got, "v:0"), times(t, want, "v:0")
	if len(a) != len(b) {
		t.Fatalf("%d frames, a single device makes %d", len(a), len(b))
	}
	for i := range a {
		if math.Abs((a[i]-a[0])-(b[i]-b[0])) > 0.0021 {
			t.Fatalf("frame %d is shown at %.4f, not %.4f", i, a[i]-a[0], b[i]-b[0])
		}
	}
	if math.Abs(a[0]-b[0]) > 0.05 {
		t.Errorf("the video starts at %.3f, not %.3f", a[0], b[0])
	}
	// Every frame against the one of the same number: a wrong order shows.
	out, err := exec.Command("ffmpeg", "-hide_banner", "-nostdin", "-v", "error", "-i", got, "-i", want, "-lavfi", "[0:v]settb=1/1000,setpts=N[a];[1:v]settb=1/1000,setpts=N[b];[a][b]psnr=stats_file=-", "-an", "-f", "null", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, l := range strings.Split(string(out), "\n") {
		_, x, ok := strings.Cut(l, "psnr_avg:")
		x, _, _ = strings.Cut(x, " ")
		if v, err := strconv.ParseFloat(x, 64); ok && x != "inf" && (err != nil || v < psnr) {
			n, _, _ := strings.Cut(l, " ")
			bad = append(bad, n+"="+x)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("%d frames of %d differ: %s", len(bad), len(a), clipName(strings.Join(bad, " "), 900))
	}
}

// The video of the tests: moving, with a number in every frame, sound that
// changes, so a wrong frame or a shift would show.
func sampleVideo(t *testing.T, name string, seconds int, rate string, encode ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	args := []string{"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=320x180:rate=%s:duration=%d", rate, seconds), "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:beep_factor=4:duration=%d", seconds), "-map", "0:v", "-map", "1:a"}
	ffmpeg(t, append(append(args, encode...), path)...)
	return path
}

var x264 = []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "18", "-pix_fmt", "yuv420p", "-c:a", "aac"}

func with(base map[string]any, more map[string]any) map[string]any {
	out := map[string]any{"segment": 4, "cpu": 1, "preset": "veryfast", "quality": 20}
	for _, m := range []map[string]any{base, more} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func TestDistributedVideo(t *testing.T) {
	for _, c := range []struct {
		name    string
		source  func(t *testing.T) string
		params  map[string]any
		filter  string   // of the reference
		encode  []string // of the reference
		psnr    float64
		parts   int // at least
		outcome func(t *testing.T, file string, report map[string]any)
	}{
		{name: "B-frames and closed groups", psnr: 30, parts: 4,
			source: func(t *testing.T) string {
				return sampleVideo(t, "in.mp4", 18, "25", append(x264, "-g", "30", "-bf", "3")...)
			}, encode: x264},
		{name: "open groups of H.265, MKV", psnr: 30, parts: 3, params: map[string]any{"container": "mkv", "codec": "h265"},
			source: func(t *testing.T) string {
				return sampleVideo(t, "in.mkv", 16, "30000/1001", "-c:v", "libx265", "-preset", "veryfast", "-crf", "18", "-pix_fmt", "yuv420p", "-x265-params", "log-level=error:open-gop=1:keyint=48:min-keyint=48:bframes=4", "-c:a", "aac")
			}, encode: []string{"-c:v", "libx265", "-preset", "veryfast", "-crf", "20", "-x265-params", "log-level=error"}},
		{name: "variable frame rate", psnr: 30, parts: 3, params: map[string]any{"codec": "h264"},
			source: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "vfr.mp4")
				ffmpeg(t, append([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=60:duration=16", "-vf", "select='not(mod(n,2))+gt(mod(n,240),180)'", "-fps_mode", "vfr", "-enc_time_base", "1:60000", "-video_track_timescale", "60000", "-g", "50"}, append(x264[:len(x264)-2:len(x264)-2], path)...)...)
				return path
			}, encode: append([]string{"-fps_mode", "passthrough", "-enc_time_base", "1:60000", "-video_track_timescale", "60000"}, x264...)},
		{name: "one key frame, another rate and size, AV1", psnr: 25, parts: 3, params: map[string]any{"codec": "av1", "fps": "23.976", "height": 120, "quality": 25},
			source: func(t *testing.T) string {
				return sampleVideo(t, "long.mp4", 15, "25", append(x264, "-g", "9999", "-sc_threshold", "0")...)
			}, filter: "fps=24000/1001,scale=214:120:flags=lanczos", encode: []string{"-c:v", "libsvtav1", "-preset", "10", "-crf", "25", "-pix_fmt", "yuv420p"}},
		{name: "10 bit HDR", psnr: 30, parts: 3, params: map[string]any{"codec": "h265"},
			source: func(t *testing.T) string {
				return sampleVideo(t, "hdr.mkv", 13, "24", "-c:v", "libx265", "-preset", "veryfast", "-crf", "16", "-vf", "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc:range=tv,format=yuv420p10le", "-g", "24",
					"-x265-params", "log-level=error:hdr10=1:repeat-headers=1:master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50):max-cll=1000,400", "-c:a", "aac")
			}, encode: []string{"-c:v", "libx265", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p10le", "-x265-params", "log-level=error"},
			outcome: func(t *testing.T, file string, _ map[string]any) {
				b, _ := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-read_intervals", "%+#1", "-show_frames", "-show_streams", file).Output()
				for _, x := range []string{"pix_fmt=yuv420p10le", "color_transfer=smpte2084", "color_primaries=bt2020", "side_data_type=Mastering display metadata", "max_luminance=10000000/10000", "max_content=1000"} {
					if !strings.Contains(string(b), x) {
						t.Errorf("no %s in\n%s", x, b)
					}
				}
			}},
		{name: "cut without encoding", psnr: 30, parts: 4, params: map[string]any{"split": "physical", "keep": true},
			source: func(t *testing.T) string {
				return sampleVideo(t, "in.mp4", 18, "30000/1001", append(x264, "-g", "30", "-bf", "2")...)
			}, encode: x264, outcome: func(t *testing.T, _ string, report map[string]any) {
				if report["mode"] != "physical" {
					t.Error(report["mode"], report["notes"])
				}
			}},
		{name: "a stream that cannot be cut, whole copies", psnr: 30, parts: 3, params: map[string]any{"split": "physical", "bitrate": 900},
			source: func(t *testing.T) string {
				return sampleVideo(t, "in.mp4", 14, "25", append(x264, "-x264-params", "open-gop=1:keyint=25:bframes=3")...)
			}, encode: append(slices.Clone(x264), "-b:v", "900k"), outcome: func(t *testing.T, _ string, report map[string]any) {
				if report["mode"] != "virtual" || !strings.Contains(fmt.Sprint(report["notes"]), "небезопасно") {
					t.Error(report["mode"], report["notes"])
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFarm(t)
			src := c.source(t)
			file := f.store("Кино/"+filepath.Base(src), src)
			for _, n := range []string{"a", "b", "c"} {
				f.start(f.node(n))
			}
			id := f.launch(with(map[string]any{"source": file.ID}, c.params))
			run := f.done(id)
			got, report := f.fetch(run)
			if n := int(report["parts"].(float64)); n < c.parts {
				t.Errorf("only %d parts", n)
			}
			want := filepath.Join(t.TempDir(), "reference.mkv")
			filter := c.filter
			if filter == "" {
				filter = "null"
			}
			if strings.Contains(strings.Join(c.encode, " "), "video_track_timescale") {
				want = strings.TrimSuffix(want, "mkv") + "mp4"
			}
			ffmpeg(t, append(append([]string{"-i", src, "-vf", filter}, c.encode...), want)...)
			same(t, got, want, c.psnr)
			if x, y := times(t, src, "a:0"), times(t, got, "a:0"); len(x) != len(y) || len(x) > 0 && (math.Abs(x[0]-y[0]) > 0.03 || math.Abs(x[len(x)-1]-y[len(y)-1]) > 0.03) {
				t.Errorf("sound: %d packets, was %d", len(y), len(x))
			}
			if c.outcome != nil {
				c.outcome(t, got, report)
			}
		})
	}
}

// Everything besides the picture survives: tracks, languages, subtitles,
// chapters and tags, in both containers.
func TestDistributedVideoKeepsTracks(t *testing.T) {
	for _, container := range []string{"mkv", "mp4"} {
		t.Run(container, func(t *testing.T) {
			f := newFarm(t)
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "s.srt"), []byte("1\n00:00:01,000 --> 00:00:03,000\nПервая\n\n2\n00:00:09,000 --> 00:00:11,500\nВторая\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "m.txt"), []byte(";FFMETADATA1\ntitle=Проба\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=6000\ntitle=Раз\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=6000\nEND=13000\ntitle=Два\n"), 0o644)
			src := filepath.Join(dir, "фильм с пробелом.mkv")
			ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=13", "-f", "lavfi", "-i", "sine=440:duration=13", "-f", "lavfi", "-i", "sine=880:duration=13", "-i", filepath.Join(dir, "s.srt"), "-i", filepath.Join(dir, "m.txt"),
				"-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:s", "-map_metadata", "4", "-map_chapters", "4", "-c:v", "libx264", "-preset", "veryfast", "-g", "50", "-pix_fmt", "yuv420p", "-c:a:0", "aac", "-c:a:1", "libvorbis", "-c:s", "srt",
				"-metadata:s:a:0", "language=rus", "-metadata:s:a:1", "language=eng", "-metadata:s:s:0", "language=rus", src)
			file := f.store("Кино/"+filepath.Base(src), src)
			f.start(f.node("a"))
			f.start(f.node("b"))
			got, _ := f.fetch(f.done(f.launch(with(map[string]any{"source": file.Name, "container": container}, nil))))
			var kinds []string
			for _, s := range streams(t, got) {
				if s["codec_type"] == "data" {
					continue // how older FFmpeg shows the chapters of MP4
				}
				tags, _ := s["tags"].(map[string]any)
				kinds = append(kinds, fmt.Sprint(s["codec_type"], " ", s["codec_name"], " ", tags["language"]))
			}
			want := map[string][]string{"mkv": {"audio aac rus", "audio vorbis eng", "subtitle subrip rus"}, "mp4": {"audio aac rus", "audio aac eng", "subtitle mov_text rus"}}[container]
			if len(kinds) != 4 || !slices.Equal(kinds[1:], want) {
				t.Error(kinds)
			}
			b, _ := exec.Command("ffprobe", "-v", "error", "-show_chapters", "-show_format", got).Output()
			for _, x := range []string{"title=Раз", "title=Два", "title=Проба"} {
				if !strings.Contains(string(b), x) {
					t.Errorf("no %s in %s", x, b)
				}
			}
			if s := times(t, got, "s:0"); !slices.ContainsFunc(s, func(x float64) bool { return math.Abs(x-1) < 0.03 }) || !slices.ContainsFunc(s, func(x float64) bool { return math.Abs(x-9) < 0.03 }) {
				t.Error("subtitles at", s)
			}
			f.q.Lock()
			defer f.q.Unlock()
			for _, x := range f.q.Files {
				if x.live() && strings.HasPrefix(x.Name, "Цепочки/") {
					t.Error("left after the assembly:", x.Name)
				}
			}
		})
	}
}

// longer is a video of many parts for the tests of failures.
func longer(t *testing.T) string {
	return sampleVideo(t, "in.mp4", 24, "25", append(x264, "-g", "25")...)
}

func (f *farm) starts(stage string) map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for _, x := range f.ran {
		if v := strings.Fields(x); v[1] == stage && len(v) == 3 {
			out[v[2]]++
		} else if v[1] == stage {
			out[""]++
		}
	}
	return out
}

// A device goes away in the middle, and its parts alone run again; a slow
// one does not hold the rest.
func TestVideoSurvivesLostAndSlowDevices(t *testing.T) {
	f := newFarm(t)
	src := longer(t)
	file := f.store("in.mp4", src)
	lost := make(chan string, 1)
	f.before = func(agent string, j Job) *Result {
		if agent == "slow" && j.Stage == "encode" {
			time.Sleep(1500 * time.Millisecond)
		}
		if agent == "dies" && j.Stage == "encode" {
			select {
			case lost <- j.PartID:
			default:
			}
			time.Sleep(700 * time.Millisecond) // killed meanwhile
		}
		return nil
	}
	for _, n := range []string{"good", "slow"} {
		x := f.node(n)
		x.CPU = 2
		f.start(x)
	}
	dies := f.node("dies")
	dies.CPU = 1 // too small for the analysis and the assembly
	f.start(dies)
	id := f.launch(with(map[string]any{"source": file.ID, "segment": 2}, nil))
	var part string
	select {
	case part = <-lost:
	case <-time.After(2 * time.Minute):
		t.Fatal("the device got no part")
	}
	f.kill("dies")
	c := f.done(id)
	got, report := f.fetch(c)
	if len(times(t, got, "v:0")) != 600 || report["parts"].(float64) < 10 {
		t.Fatal(report)
	}
	runs := f.starts("encode")
	extra := 0
	for _, n := range runs {
		extra += n - 1
	}
	if runs[part] < 2 || extra > 2 {
		t.Errorf("part %s was lost, runs: %v", part, runs)
	}
	if f.starts("analyze")[""] != 1 {
		t.Error("the analysis ran again")
	}
}

// Main restarts while parts run: nothing that is done runs again.
func TestVideoSurvivesRestartOfMain(t *testing.T) {
	f := newFarm(t)
	file := f.store("in.mp4", longer(t))
	n := f.node("a")
	n.CPU = 2
	f.start(n)
	id := f.launch(with(map[string]any{"source": file.ID, "segment": 2}, nil))
	waitFor(t, "some parts", func() bool {
		f.q.Lock()
		defer f.q.Unlock()
		done := 0
		for _, j := range f.q.Jobs {
			if j.PartID != "" && j.State == "done" {
				done++
			}
		}
		return done >= 3
	})
	f.kill("a")
	f.wg.Wait()
	f.q.Lock()
	ready := map[string]bool{}
	for _, j := range f.q.Jobs {
		if j.PartID != "" && j.State == "done" {
			ready[j.PartID] = true
		}
	}
	f.q.Unlock()
	was := f.starts("encode")
	q2, err := openQueue(f.q.file)
	if err != nil {
		t.Fatal(err)
	}
	q2.adoptBuffered()
	f.q, f.url = q2, newMainFor(t, q2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q2.chainLoop(ctx)
	f.start(f.node("b"))
	c := f.done(id)
	got, report := f.fetch(c)
	if len(times(t, got, "v:0")) != 600 {
		t.Fatal(report)
	}
	// Part by part: a part under way may need a second attempt on a busy
	// computer, one that was done must not start at all.
	for p, n := range f.starts("encode") {
		if again := n - was[p]; ready[p] && again != 0 || !ready[p] && again < 1 {
			t.Errorf("part %s, done before the restart: %t, ran %d times after it", p, ready[p], again)
		}
	}
	if t.Failed() {
		f.q.Lock()
		defer f.q.Unlock()
		for _, j := range f.q.Jobs {
			if j.PartID != "" {
				t.Logf("part %s: %s, attempts %+v", j.PartID, j.State, j.Tries)
			}
		}
	}
}

// A damaged part is found before the assembly, made again alone, and the
// result is whole. A part can also be repeated by hand, even when the parts
// were tidied away.
func TestVideoRepairsDamagedParts(t *testing.T) {
	f := newFarm(t)
	file := f.store("in.mp4", longer(t))
	spoiled := false
	f.before = func(_ string, j Job) *Result {
		if j.Stage != "join" || spoiled {
			return nil
		}
		spoiled = true
		var size int64
		f.q.Lock()
		for _, x := range f.q.Files {
			if strings.HasSuffix(x.Name, "/000003.mp4") {
				size = x.Size
			}
		}
		f.q.Unlock()
		path := filepath.Join(f.t.TempDir(), "junk")
		os.WriteFile(path, make([]byte, size), 0o644)
		junk := f.store("junk", path)
		f.q.Lock()
		defer f.q.Unlock()
		db := f.q.database
		db.Files = slices.Clone(f.q.Files)
		for i := range db.Files {
			if strings.HasSuffix(db.Files[i].Name, "/000003.mp4") {
				db.Files[i].Chunks, db.Files[i].Sizes = junk.Chunks, junk.Sizes // of the same size: only the sum tells
			}
		}
		f.q.logErr(f.q.save(db))
		return nil
	}
	f.start(f.node("a"))
	f.start(f.node("b"))
	id := f.launch(with(map[string]any{"source": file.ID, "segment": 4}, nil))
	c := f.wait(id, 2*time.Minute)
	if c.State != "done" {
		t.Fatal(c.Error)
	}
	got, _ := f.fetch(c)
	if len(times(t, got, "v:0")) != 600 || c.stage("join").Redone != 1 {
		t.Fatalf("%+v", c.stage("join"))
	}
	for p, n := range f.starts("encode") {
		if (n == 2) != (p == "000003") {
			f.q.Lock()
			for _, j := range f.q.Jobs {
				if j.PartID == p {
					t.Errorf("part %s ran %d times: %+v %s", p, n, j.Tries, j.LastError)
				}
			}
			f.q.Unlock()
		}
	}
}

// Nothing is published when the devices or the storage cannot do it, and the
// reason is said.
func TestVideoFailsClearly(t *testing.T) {
	f := newFarm(t)
	src := sampleVideo(t, "in.mp4", 6, "25", x264...)
	file := f.store("in.mp4", src)
	text := filepath.Join(t.TempDir(), "not.mp4")
	os.WriteFile(text, []byte(strings.Repeat("это не видео\n", 1000)), 0o644)
	junk := f.store("not.mp4", text)
	f.start(f.node("a"))
	fails := func(what string, params map[string]any, want string) {
		t.Helper()
		c := f.wait(f.launch(with(params, nil)), time.Minute)
		if c.State != "failed" || !strings.Contains(c.Error, want) {
			t.Errorf("%s: %s %s", what, c.State, c.Error)
		}
		f.q.Lock()
		defer f.q.Unlock()
		for _, x := range f.q.Files {
			if strings.HasPrefix(x.Name, "Видео/") {
				t.Errorf("%s: published %s", what, x.Name)
			}
		}
	}
	fails("no card", map[string]any{"source": file.ID, "device": "gpu", "codec": "h265"}, "видеокартой")
	fails("not a video", map[string]any{"source": junk.ID}, "видео")
	fails("wrong rate", map[string]any{"source": file.ID, "fps": "25,scale=1:1"}, "Частота кадров")
	// The storage is full: the parts cannot be saved.
	key := addUser(t, f.q, "u", true)
	f.q.Lock()
	f.q.Shared["a"] = true
	for i := range f.q.Tenants {
		f.q.Tenants[i].StorageMiB, f.q.Tenants[i].Tasks, f.q.Tenants[i].CPU, f.q.Tenants[i].MiB, f.q.Tenants[i].DiskMiB = 1, Unlimited, Unlimited, Unlimited, Unlimited
	}
	f.q.Unlock()
	in, _ := os.Open(src)
	defer in.Close()
	mine, err := f.q.upload(t.Context(), in, StoredFile{ID: randomID(), Name: "мой.mp4", Owner: "u", Replicas: 1}, 64<<20, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	f.q.Lock()
	f.q.Tenants[0].StorageMiB = 0
	f.q.Unlock()
	var out started
	if err := work(f.url, key, workRequest{Action: "launch", Template: builtinID + "video-distributed", Params: with(map[string]any{"source": mine.ID}, nil)}, &out); err != nil {
		t.Fatal(err)
	}
	if c := f.wait(out.Chain, time.Minute); c.State != "failed" || !strings.Contains(c.Error, "лимит хранилища") {
		t.Errorf("a full storage: %s %s", c.State, c.Error)
	}
}

// Real cards: every part by the same encoder, only where it was seen to
// work.
func TestDistributedVideoOnGPU(t *testing.T) {
	f := newFarm(t)
	var tools []string
	for x := range probedMedia() {
		if hardwareTool(x) {
			tools = append(tools, x)
		}
	}
	if !slices.Contains(tools, "ffmpeg.hevc_nvenc") {
		t.Skip("needs a card of NVIDIA that encodes H.265")
	}
	cards, err := queryNVIDIA()
	if err != nil {
		t.Skip(err)
	}
	src := longer(t)
	file := f.store("in.mp4", src)
	f.start(f.node("plain"))
	g := f.node("card", tools...)
	g.GPUs = cards
	g.GPU, g.GPUMiB, _ = cardTotals(cards)
	f.start(g)
	c := f.done(f.launch(with(map[string]any{"source": file.ID, "device": "auto", "codec": "h265"}, nil)))
	got, report := f.fetch(c)
	if fmt.Sprint(report["encoder"]) != "[hevc_nvenc]" {
		t.Error(report)
	}
	f.q.Lock()
	for _, j := range f.q.Jobs {
		if j.PartID != "" && j.Worker != "card" {
			t.Errorf("part %s ran on %s", j.PartID, j.Worker)
		}
	}
	f.q.Unlock()
	want := filepath.Join(t.TempDir(), "ref.mp4")
	ffmpeg(t, "-i", src, "-c:v", "hevc_nvenc", "-cq", "20", "-b:v", "0", want)
	same(t, got, want, 28)
}

// The example of the documentation works on real agents: split work is not
// about video.
func TestSplitExample(t *testing.T) {
	f := newFarm(t)
	text, err := os.ReadFile("examples/split.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(t.TempDir(), "журнал.txt")
	os.WriteFile(data, []byte(strings.Repeat("строка журнала\n", 200_000)), 0o644)
	f.store("Данные/журнал.txt", data)
	f.start(f.node("a"))
	f.start(f.node("b"))
	var out started
	if err := work(f.url, "admin", workRequest{Action: "launch", Text: string(text), Params: map[string]any{"file": "Данные/журнал.txt", "size": 1}}, &out); err != nil {
		t.Fatal(err)
	}
	c := f.done(out.Chain)
	if got := strings.TrimSpace(c.stage("total").Output); got != "200000" || len(f.starts("count")) != 6 {
		t.Fatal(got, f.starts("count"))
	}
}

// Sound that starts late, is silent at both ends or ends before or after the
// picture stays where it was.
func TestVideoKeepsSoundInPlace(t *testing.T) {
	f := newFarm(t)
	f.start(f.node("a"))
	f.start(f.node("b"))
	for name, c := range map[string]struct {
		sound []string
		audio string
	}{
		"late and short":   {[]string{"-itsoffset", "1.5", "-f", "lavfi", "-i", "sine=440:duration=5"}, "auto"},
		"longer":           {[]string{"-f", "lavfi", "-i", "sine=440:duration=14"}, "aac"},
		"silence at edges": {[]string{"-f", "lavfi", "-i", "aevalsrc='if(between(t,3,7),sin(2000*t),0)':d=11"}, "opus"},
	} {
		src := filepath.Join(t.TempDir(), "in.mp4")
		ffmpeg(t, append(append([]string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=11"}, c.sound...), "-map", "0:v", "-map", "1:a", "-c:v", "libx264", "-preset", "veryfast", "-g", "50", "-pix_fmt", "yuv420p", "-c:a", "aac", src)...)
		file := f.store(name+".mp4", src)
		got, _ := f.fetch(f.done(f.launch(with(map[string]any{"source": file.ID, "audio": c.audio}, nil))))
		x, y := times(t, src, "a:0"), times(t, got, "a:0")
		v, w := times(t, src, "v:0"), times(t, got, "v:0")
		if len(w) != 275 || math.Abs((x[0]-v[0])-(y[0]-w[0])) > 0.05 || math.Abs((x[len(x)-1]-v[0])-(y[len(y)-1]-w[0])) > 0.1 {
			t.Errorf("%s: sound %.3f..%.3f of %.3f became %.3f..%.3f of %.3f", name, x[0], x[len(x)-1], v[0], y[0], y[len(y)-1], w[0])
		}
	}
}

// A file that breaks off is refused in every container that says how long it
// should be; one whose last frame stands long is not.
func TestVideoEnds(t *testing.T) {
	f := newFarm(t)
	f.start(f.node("a"))
	f.start(f.node("b"))
	whole := sampleVideo(t, "in.mkv", 14, "25", append(x264, "-g", "25")...)
	b, _ := os.ReadFile(whole)
	cut := filepath.Join(t.TempDir(), "cut.mkv")
	os.WriteFile(cut, b[:len(b)*8/10], 0o644)
	if c := f.wait(f.launch(with(map[string]any{"source": f.store("cut.mkv", cut).ID}, nil)), time.Minute); c.State != "failed" || !strings.Contains(c.Error, "неполный") {
		t.Errorf("a broken MKV: %s %s", c.State, c.Error)
	}
	hold := filepath.Join(t.TempDir(), "hold.mkv")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=10", "-c:v", "libx264", "-preset", "veryfast", "-g", "25", "-bf", "3", "-pix_fmt", "yuv420p", "-bsf:v", `setts=pts=PTS:dts=DTS:duration=if(gte(PTS\,249)\,51\,1)`, hold)
	file := f.store("hold.mkv", hold)
	for _, container := range []string{"mp4", "mkv"} {
		for _, codec := range []string{"h264", "h265"} {
			got, report := f.fetch(f.done(f.launch(with(map[string]any{"source": file.ID, "container": container, "codec": codec}, nil))))
			if s := report["seconds"].(float64); math.Abs(s-12) > 0.005 || len(times(t, got, "v:0")) != 250 {
				t.Errorf("%s %s lasts %v", container, codec, s)
			}
		}
	}
}

// The three programs of the template share their first lines; one that is
// changed alone would count time its own way.
func TestVideoProgramsAgree(t *testing.T) {
	text, _ := builtinFiles.ReadFile("templates/video-distributed.yaml")
	parts := strings.Split(string(text), "          import json, os, re, subprocess, sys\n")
	if len(parts) != 4 {
		t.Fatal(len(parts))
	}
	common := func(s string) string { head, _, _ := strings.Cut(s, "          def report("); return head }
	if common(parts[1]) != common(parts[2]) || common(parts[1]) != common(parts[3]) {
		t.Error("the common functions differ")
	}
}

// dolbyFrames describes the Dolby Vision metadata of every frame, in the
// order they are shown.
func dolbyFrames(t *testing.T, path string) []string {
	t.Helper()
	b, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_frames", "-of", "json", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var x struct {
		Frames []struct {
			Side []map[string]any `json:"side_data_list"`
		}
	}
	if err := json.Unmarshal(b, &x); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(x.Frames))
	for i, f := range x.Frames {
		for _, d := range f.Side {
			if d["side_data_type"] == "Dolby Vision Metadata" {
				b, _ := json.Marshal(d)
				out[i] = string(b)
			}
		}
	}
	return out
}

// Dolby Vision passes through parts frame by frame. ORBITA_TEST_DOVI is a
// folder with dovi-p5.mp4, dovi-p81.mp4 (mov) and dv84.mov (hevc) from
// https://fate-suite.ffmpeg.org: nothing else makes such files here.
func TestVideoKeepsDolbyVision(t *testing.T) {
	folder := os.Getenv("ORBITA_TEST_DOVI")
	if folder == "" {
		t.Skip("needs ORBITA_TEST_DOVI")
	}
	f := newFarm(t)
	for _, n := range []string{"a", "b"} {
		f.start(f.node(n))
	}
	source := func(name string, loops int) StoredFile {
		out := filepath.Join(t.TempDir(), name)
		ffmpeg(t, "-stream_loop", strconv.Itoa(loops), "-i", filepath.Join(folder, name), "-map", "0:v:0", "-c", "copy", "-strict", "unofficial", out)
		return f.store(name, out)
	}
	five, eight, phone := source("dovi-p5.mp4", 19), source("dovi-p81.mp4", 19), source("dv84.mov", 0)
	for _, c := range []struct {
		name    string
		file    StoredFile
		params  map[string]any
		profile float64
		tag     string
	}{
		{"p5", five, map[string]any{"codec": "h265"}, 5, "dvh1"},
		{"p5 smaller mkv", five, map[string]any{"codec": "h265", "height": 360, "container": "mkv"}, 5, ""},
		{"p81", eight, map[string]any{"codec": "h265", "split": "physical"}, 8, "hvc1"},
		{"p81 av1", eight, map[string]any{"codec": "av1", "device": "auto"}, 10, "av01"},
		{"p84", phone, map[string]any{"codec": "h265", "segment": 2}, 8, "hvc1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := f.done(f.launch(with(map[string]any{"source": c.file.ID, "quality": 30}, c.params)))
			got, report := f.fetch(run)
			if n := int(report["parts"].(float64)); n < 2 || !strings.Contains(fmt.Sprint(report["notes"]), "Dolby Vision сохранены") {
				t.Error(n, report["notes"])
			}
			b, _ := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_streams", "-of", "json", got).Output()
			var x struct {
				Streams []struct {
					Tag  string           `json:"codec_tag_string"`
					Side []map[string]any `json:"side_data_list"`
				}
			}
			json.Unmarshal(b, &x)
			i := slices.IndexFunc(x.Streams[0].Side, func(d map[string]any) bool { return d["dv_profile"] != nil })
			if i < 0 || x.Streams[0].Side[i]["dv_profile"] != c.profile || c.tag != "" && x.Streams[0].Tag != c.tag {
				t.Error(string(b))
			}
			rd, _ := os.Create(filepath.Join(t.TempDir(), c.file.Name))
			in := f.q.openFile(c.file)
			io.Copy(rd, in)
			in.Close()
			rd.Close()
			want, have := dolbyFrames(t, rd.Name()), dolbyFrames(t, got)
			if len(want) != len(have) || want[0] == "" {
				t.Fatal(len(want), len(have))
			}
			for i := range want {
				if want[i] != have[i] {
					t.Fatalf("frame %d:\n%s\n%s", i, want[i], have[i])
				}
			}
		})
	}
	fails := f.wait(f.launch(with(map[string]any{"source": five.ID, "codec": "h264"}, nil)), time.Minute)
	if fails.State != "failed" || !strings.Contains(fails.Error, "профиля 5") {
		t.Error(fails.State, fails.Error)
	}
	// Eight bits and H.264 leave the compatible picture alone.
	plain := f.launch(with(map[string]any{"source": phone.ID, "codec": "h265", "segment": 2}, nil))
	f.done(plain)
}

// Without a length of a part the template shares the video out among the
// devices that can encode it.
func TestVideoChoosesLength(t *testing.T) {
	f := newFarm(t)
	src := sampleVideo(t, "in.mp4", 36, "25", append(x264, "-g", "25")...)
	file := f.store("in.mp4", src)
	for _, name := range []string{"a", "b", "c"} {
		n := f.node(name)
		n.CPU = 2
		f.start(n)
	}
	waitFor(t, "three devices", func() bool {
		f.q.Lock()
		defer f.q.Unlock()
		return f.q.clusterFacts("")["devices"] == 3
	})
	for _, c := range []struct {
		params map[string]any
		parts  float64
		length float64
		auto   bool
	}{
		{map[string]any{"segment": 0, "cpu": 2}, 3, 12, true},                // one each
		{map[string]any{"segment": 0, "cpu": 2, "parallel": 1}, 2, 18, true}, // one after another
		{map[string]any{"segment": 0, "cpu": 1}, 4, 10, true},                // six places, no shorter than 10 s
		{map[string]any{"segment": 9, "cpu": 2}, 4, 9, false},
	} {
		run := f.done(f.launch(with(map[string]any{"source": file.ID}, c.params)))
		var plan struct {
			Parts, Segment float64
			Auto           bool
		}
		if err := json.Unmarshal([]byte(run.stage("analyze").Output), &plan); err != nil {
			t.Fatal(err)
		}
		if plan.Parts != c.parts || plan.Segment != c.length || plan.Auto != c.auto {
			t.Errorf("%v: %+v", c.params, plan)
		}
		if got, _ := f.fetch(run); len(times(t, got, "v:0")) != 900 {
			t.Errorf("%v: frames are lost", c.params)
		}
	}
	if c := f.wait(f.launch(with(map[string]any{"source": file.ID, "segment": 1}, nil)), time.Minute); c.State != "failed" {
		t.Error("a part of one second was taken")
	}
}

// A video may be asked for before any device is there, and an analysis that
// was put into the queue then holds what was known of the devices.
func TestVideoWaitsForFirstDevice(t *testing.T) {
	f := newFarm(t)
	file := f.store("in.mp4", sampleVideo(t, "in.mp4", 4, "25", append(x264, "-g", "25")...))
	id := f.launch(map[string]any{"source": file.ID, "cpu": 2, "preset": "veryfast"})
	waitFor(t, "the analysis in the queue", func() bool { c := f.run(id); return c.stage("analyze").Job != "" })
	n := f.node("late")
	n.CPU = 2
	f.start(n)
	if got, _ := f.fetch(f.done(id)); len(times(t, got, "v:0")) != 100 {
		t.Error("frames are lost")
	}
}

func TestClusterRoom(t *testing.T) {
	q, _ := newQueue(t)
	q.Lock()
	defer q.Unlock()
	if got := q.clusterFacts("")["room"]; got != `{"tools":[],"devices":[]}` {
		t.Error(got)
	}
	add := func(name string, cpu int, tools ...string) {
		n := Node{Name: name, Code: true, Resources: Resources{cpu, 4096}, Tools: map[string][]string{}}
		for _, x := range tools {
			n.Tools[x] = []string{"1"}
		}
		q.nodes[name] = presence{Node: n}
	}
	add("a", 4, "ffmpeg", "python")
	add("b", 4, "python", "ffmpeg")
	add("closed", 8, "python")
	q.Shared = map[string]bool{"a": true, "b": true}
	q.Tenants = []Tenant{{ID: "u", Quota: Quota{CPU: 3}}}
	if got := q.clusterFacts("u")["room"]; got != `{"cpu":3,"tools":["ffmpeg","python"],"devices":[{"count":2,"cpu":4,"memory_mib":4096,"tools":[0,1]}]}` {
		t.Error(got)
	}
	// Names of devices stay out, and the text fits a variable.
	for i := range 3000 {
		add(fmt.Sprint("secret-", i), i+1, "python")
	}
	got := q.clusterFacts("")["room"].(string)
	if len(got) > maxRoom || strings.Contains(got, "secret") || !strings.Contains(got, `"cpu":3000,`) || !json.Valid([]byte(got)) {
		t.Error(len(got), clipName(got, 200))
	}
	// Neither do names of programs crowd the devices out; common ones stay.
	clear(q.nodes)
	for i := range 100 {
		tools := []string{"python"}
		for k := range 15 {
			tools = append(tools, fmt.Sprintf("a-rare-program-%d-%d", i, k))
		}
		add(fmt.Sprint("n", i), 4, tools...)
	}
	var room struct {
		Tools   []string
		Devices []roomDevice
	}
	got = q.clusterFacts("")["room"].(string)
	if err := json.Unmarshal([]byte(got), &room); err != nil || len(got) > maxRoom || len(room.Devices) == 0 || !slices.Contains(room.Tools, "python") {
		t.Error(err, len(got), len(room.Devices))
	}
}
