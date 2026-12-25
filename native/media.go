package main

// What video a device can really encode and decode. The list of encoders of
// FFmpeg only says what it was built with: a driver may be missing, the card
// too old or its sessions taken. So every encoder makes a few frames, and
// what works becomes a tool a task can require, like python or docker:
//
//	ffmpeg.hevc_nvenc             encodes; .10bit, .4k, .8k and .4k.10bit are
//	                              tried apart: one does not follow from another
//	ffmpeg.decode.cuda.hevc       decodes in hardware
//	ffmpeg.nvenc.sessions         its version is how many run at once
//
// The version of the others is that of FFmpeg.

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// mediaPending stands among the tools while the encoders are being tried.
const mediaPending = "ffmpeg.checking"

const mediaEvery = 24 * time.Hour

// hardwareAPI is a family of encoders and the acceleration of FFmpeg that
// decodes on the same device.
type hardwareAPI struct {
	suffix, decode string
	systems        []string
}

var hardwareAPIs = []hardwareAPI{
	{"nvenc", "cuda", []string{"linux", "windows"}},
	{"qsv", "qsv", []string{"linux", "windows"}},
	{"amf", "d3d11va", []string{"windows", "linux"}},
	{"vaapi", "vaapi", []string{"linux"}},
	{"videotoolbox", "videotoolbox", []string{"darwin"}},
}

var softwareEncoders = []string{"libx264", "libx265", "libsvtav1", "libaom-av1", "libvpx-vp9"}

// hardwareTool tells whether a tool needs a video card.
func hardwareTool(name string) bool {
	rest, ok := strings.CutPrefix(name, "ffmpeg.")
	if !ok {
		return false
	}
	if strings.HasPrefix(rest, "decode.") || strings.HasPrefix(rest, "nvenc.") {
		return true
	}
	encoder, _, _ := strings.Cut(rest, ".")
	return slices.ContainsFunc(hardwareAPIs, func(a hardwareAPI) bool { return strings.HasSuffix(encoder, "_"+a.suffix) })
}

// usesNVENC: the run opens a session of NVENC.
func usesNVENC(j Job) bool {
	return slices.ContainsFunc(j.Tools, func(t string) bool { return strings.Contains(t, "_nvenc") })
}

// encodeSessions is how many NVENC sessions a device runs at once, -1 when
// it does not say.
func encodeSessions(n Node) int {
	if v := n.Tools["ffmpeg.nvenc.sessions"]; len(v) > 0 {
		if k, err := strconv.Atoi(v[0]); err == nil && k > 0 {
			return k
		}
	}
	return -1
}

type mediaProbe struct {
	ffmpeg, version string
	run             func(args ...string) bool // runs FFmpeg, true when it succeeds
	out             map[string][]foundTool
}

func (m *mediaProbe) found(name, version string) {
	m.out["ffmpeg."+name] = []foundTool{{version, nil}}
}

var encoderLine = regexp.MustCompile(`(?m)^ V\S* +(\S+)`)

// probeMedia tries the encoders of an FFmpeg. It takes from seconds to a
// minute.
func probeMedia(ffmpeg, version string) map[string][]foundTool {
	m := &mediaProbe{ffmpeg: ffmpeg, version: version, out: map[string][]foundTool{}}
	m.run = func(args ...string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, ffmpeg, append([]string{"-hide_banner", "-nostdin", "-v", "error"}, args...)...)
		cmd.WaitDelay = time.Second
		return runLow(cmd) == nil
	}
	list := output(20*time.Second, ffmpeg, "-hide_banner", "-encoders")
	var have []string
	for _, x := range encoderLine.FindAllStringSubmatch(list, -1) {
		have = append(have, x[1])
	}
	dir, err := os.MkdirTemp(workDir("tmp"), "media-*")
	if err != nil {
		return m.out
	}
	defer os.RemoveAll(dir)
	samples := map[string]string{}
	for _, e := range softwareEncoders {
		if !slices.Contains(have, e) {
			continue
		}
		m.encoder(e, "", "yuv420p", "yuv420p10le")
		for codec, by := range map[string]string{"h264": "libx264", "hevc": "libx265", "av1": "libsvtav1"} {
			file := filepath.Join(dir, codec+".mkv")
			if by == e && m.run("-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25", "-frames:v", "10", "-pix_fmt", "yuv420p", "-c:v", e, file) {
				samples[codec] = file
			}
		}
	}
	for _, api := range hardwareAPIs {
		if !slices.Contains(api.systems, runtime.GOOS) {
			continue
		}
		worked := ""
		if api.suffix == "vaapi" && slices.Contains(have, "h264_vaapi") {
			m.findVAAPI("h264_vaapi")
		}
		for _, codec := range []string{"h264", "hevc", "av1"} {
			if e := codec + "_" + api.suffix; slices.Contains(have, e) && m.encoder(e, api.suffix, "nv12", "p010le") {
				worked = e
			}
		}
		if worked == "" {
			continue
		}
		for codec, file := range samples {
			// Frames must really be on the card: FFmpeg falls back to the
			// processor without a word otherwise.
			if m.run("-hwaccel", api.decode, "-hwaccel_output_format", hardwareFormat(api.decode), "-i", file, "-vf", "hwdownload,format=nv12", "-f", "null", "-") {
				m.found("decode."+api.decode+"."+codec, version)
			}
		}
		if api.suffix == "nvenc" {
			m.sessions(worked)
		}
	}
	return m.out
}

func hardwareFormat(accel string) string {
	return map[string]string{"d3d11va": "d3d11", "videotoolbox": "videotoolbox_vld"}[accel] + map[bool]string{true: accel}[accel == "cuda" || accel == "qsv" || accel == "vaapi"]
}

// vaapiNode is the device file of the card that encodes: the first one is
// often another card.
var vaapiNode = "/dev/dri/renderD128"

func (m *mediaProbe) findVAAPI(encoder string) {
	nodes, _ := filepath.Glob("/dev/dri/renderD*")
	for _, n := range nodes {
		vaapiNode = n
		if m.run(encodeArgs(encoder, "vaapi", "640x360", "nv12", 2)...) {
			return
		}
	}
}

// encodeArgs makes frames of a size and encodes them.
func encodeArgs(encoder, api, size, format string, frames int) []string {
	var args []string
	if api == "vaapi" {
		args = append(args, "-vaapi_device", vaapiNode)
	}
	args = append(args, "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=25", "-frames:v", strconv.Itoa(frames))
	if api == "vaapi" {
		args = append(args, "-vf", "format="+strings.TrimSuffix(format, "le")+",hwupload")
	} else {
		args = append(args, "-pix_fmt", format)
	}
	args = append(args, "-c:v", encoder)
	switch encoder {
	case "libaom-av1", "libvpx-vp9":
		args = append(args, "-cpu-used", "8")
	case "libx264", "libx265":
		args = append(args, "-preset", "ultrafast")
	}
	return append(args, "-f", "null", "-")
}

func (m *mediaProbe) encoder(e, api, plain, deep string) bool {
	if !m.run(encodeArgs(e, api, "640x360", plain, 5)...) {
		return false
	}
	m.found(e, m.version)
	if m.run(encodeArgs(e, api, "640x360", deep, 5)...) {
		m.found(e+".10bit", m.version)
	}
	if api == "" {
		return true // a processor takes any size, given time and memory
	}
	for _, size := range [][2]string{{".4k", "3840x2160"}, {".8k", "7680x4320"}} {
		if !m.run(encodeArgs(e, api, size[1], plain, 2)...) {
			break
		}
		m.found(e+size[0], m.version)
		if m.out["ffmpeg."+e+".10bit"] != nil && m.run(encodeArgs(e, api, size[1], deep, 2)...) {
			m.found(e+size[0]+".10bit", m.version)
		}
	}
	return true
}

// sessions finds how many encoders the driver of NVIDIA runs at once. More
// than twelve matter to nobody.
func (m *mediaProbe) sessions(encoder string) {
	for _, n := range []int{12, 8, 5, 3, 2, 1} {
		args := []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25"}
		for range n {
			args = append(args, "-map", "0:v", "-frames:v", "3", "-pix_fmt", "nv12", "-c:v", encoder, "-f", "null", "-")
		}
		if m.run(args...) {
			m.found("nvenc.sessions", strconv.Itoa(n))
			return
		}
	}
}

// media looks at the FFmpeg of the device again when it changed, or once a
// day: drivers change too. Called by look, in the background.
func (c *toolChest) media(found map[string][]foundTool) {
	c.Lock()
	list := found["ffmpeg"]
	if len(list) == 0 || runtime.GOOS == "android" {
		c.codecs = nil
		c.Unlock()
		return
	}
	version, command := list[0].version, list[0].command
	fresh := c.codecs != nil && c.codecsOf == version && time.Since(c.codecsAt) < mediaEvery
	c.Unlock()
	if fresh || len(command) == 0 {
		return
	}
	got := probeMedia(command[0], version)
	c.Lock()
	defer c.Unlock()
	c.codecs, c.codecsOf, c.codecsAt = got, version, time.Now()
	names := []string{}
	for n := range got {
		names = append(names, strings.TrimPrefix(n, "ffmpeg."))
	}
	slices.Sort(names)
	log.Printf("ffmpeg %s works with %s", version, fmt.Sprint(names))
}
