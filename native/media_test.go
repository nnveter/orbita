package main

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// needMedia skips tests of real video where FFmpeg is missing.
func needMedia(t *testing.T) {
	t.Helper()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip("needs " + name)
		}
	}
}

func TestProbeMedia(t *testing.T) {
	needMedia(t)
	got := probeMedia("ffmpeg", "7.1")
	names := []string{}
	for n, v := range got {
		names = append(names, n+"="+v[0].version)
		if !validTool(n) {
			t.Error("cannot be required:", n)
		}
	}
	slices.Sort(names)
	t.Log(strings.Join(names, " "))
	if got["ffmpeg.libx264"] == nil || got["ffmpeg.libx264.10bit"] == nil {
		t.Fatal(names)
	}
	// An encoder this system cannot have is never reported.
	for n := range got {
		if strings.Contains(n, "videotoolbox") != (osName() == "darwin" && strings.Contains(n, "videotoolbox")) {
			t.Error(n)
		}
	}
}

// Main sends a run only where its encoder was seen to work, and never more
// NVENC runs than the driver allows.
func TestEncodersArePlaced(t *testing.T) {
	card := func(tools map[string][]string) Node {
		n := node("pc", 16)
		n.Level, n.Code, n.ReadsBlobs, n.Tools = agentLevel, true, true, tools
		n.GPUs = []gpuCard{{Index: 0, Name: "RTX", Vendor: nvidia, MiB: 24000}}
		n.GPU, _, _ = cardTotals(n.GPUs)
		return n
	}
	q, _ := newQueue(t)
	x := Task{TaskExtra: TaskExtra{Tools: []string{"ffmpeg.hevc_nvenc.10bit|ffmpeg.hevc_amf.10bit"}}, GPU: true, GPUMiB: 500, Kind: "program", Resources: Resources{1, 256}}
	if why := q.refusal(Job{Task: x}, card(map[string][]string{"ffmpeg": {"7.1"}, "ffmpeg.hevc_nvenc": {"7.1"}})); why.Code != "tools" {
		t.Fatalf("a card without 10 bit was taken: %+v", why)
	}
	n := card(map[string][]string{"ffmpeg": {"7.1"}, "ffmpeg.hevc_nvenc.10bit": {"7.1"}, "ffmpeg.nvenc.sessions": {"2"}})
	if why := q.refusal(Job{Task: x}, n); why.Code != "" {
		t.Fatalf("%+v", why)
	}
	room := newGPURoom(n, 0)
	for i := range 3 {
		if got := room.fits(Job{Task: x}); got != (i < 2) {
			t.Fatalf("run %d fits: %v", i+1, got)
		}
		room.take(Job{Task: x}, true)
	}
	// Other work of the card is not bound by the sessions of the encoder.
	x.Tools = nil
	if !room.fits(Job{Task: x}) {
		t.Fatal("a run without NVENC does not fit")
	}
}
