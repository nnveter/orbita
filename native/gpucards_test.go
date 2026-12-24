package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// A computer with two Radeon cards, a Ryzen with graphics of its own, an Arc,
// a card nobody may open and the usual rubbish of /sys/class/drm.
func TestCardsOfLinux(t *testing.T) {
	sys, dev := t.TempDir(), t.TempDir()
	put := func(root, name, text string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	card := func(n, vendor, device, bus, render string, more map[string]string) {
		at := "class/drm/card" + n + "/device/"
		put(sys, at+"vendor", vendor)
		put(sys, at+"device", device)
		put(sys, at+"uevent", "DRIVER=amdgpu\nPCI_ID=x\nPCI_SLOT_NAME="+bus)
		put(sys, at+"drm/card"+n+"/dev", "")
		if render != "" {
			put(sys, at+"drm/"+render+"/dev", "")
			put(dev, "dri/"+render, "")
			put(dev, "dri/card"+n, "")
		}
		for k, v := range more {
			put(sys, at+k, v)
		}
	}
	card("0", "0x1002", "0x73bf", "0000:0b:00.0", "renderD128", map[string]string{"mem_info_vram_total": "17163091968", "mem_info_vram_used": "1073741824", "gpu_busy_percent": "0", "hwmon/hwmon3/temp1_input": "51000"})
	card("1", "0x1002", "0x744c", "0000:03:00.0", "renderD129", map[string]string{"mem_info_vram_total": "25753026560", "mem_info_vram_used": "0", "product_name": "Radeon RX 7900 XTX"})
	card("2", "0x1002", "0x1638", "0000:0c:00.0", "renderD130", map[string]string{"mem_info_vram_total": "536870912", "mem_info_gtt_total": "16777216000", "mem_info_gtt_used": "104857600"})
	card("3", "0x8086", "0x56a0", "0000:05:00.0", "renderD131", nil)
	card("4", "0x8086", "0x4680", "0000:00:02.0", "renderD132", nil)
	card("5", "0x1002", "0x73bf", "0000:0d:00.0", "", nil)
	card("6", "0x10de", "0x2504", "0000:01:00.0", "renderD133", nil)
	card("7", "0x1af4", "0x1050", "0000:06:00.0", "renderD134", nil)
	put(sys, "class/drm/card0-HDMI-A-1/status", "connected")
	put(sys, "pci.ids", "1002  Advanced Micro Devices, Inc. [AMD/ATI]\n\t1638  Cezanne [Radeon Vega Series]\n\t73bf  Navi 21 [Radeon RX 6800/6800 XT / 6900 XT]\n\t\t1002 0e3a  Other\n8086  Intel Corporation\n\t56a0  DG2 [Arc A770]")
	// ROCm counts from the processor and in an order of its own.
	put(sys, "class/kfd/kfd/topology/nodes/0/properties", "cpu_cores_count 16\nsimd_count 0\nlocation_id 0\ndomain 0")
	put(sys, "class/kfd/kfd/topology/nodes/1/properties", "simd_count 160\nlocation_id 2816\ndomain 0")
	put(sys, "class/kfd/kfd/topology/nodes/10/properties", "simd_count 16\nlocation_id 3072\ndomain 0")
	put(sys, "class/kfd/kfd/topology/nodes/2/properties", "simd_count 192\nlocation_id 768\ndomain 0")
	cards, _ := sysfsCards(sys, dev, 32000)
	cards = numberCards(cards, 1)
	var got []string
	for _, c := range cards {
		got = append(got, strings.Join([]string{c.Vendor, c.Name, c.Bus, c.UUID, map[bool]string{true: "shared"}[c.Shared]}, "|"))
	}
	want := []string{
		"amd|AMD Radeon RX 7900 XTX|0000:03:00.0|PCI-0000:03:00.0|",
		"intel|Intel Arc A770|0000:05:00.0|PCI-0000:05:00.0|",
		"amd|AMD Radeon RX 6800/6800 XT / 6900 XT|0000:0b:00.0|PCI-0000:0b:00.0|",
		"intel|Intel GPU 0x4680|0000:00:02.0|PCI-0000:00:02.0|shared",
		"amd|AMD Radeon Vega Series|0000:0c:00.0|PCI-0000:0c:00.0|shared",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	x, navi, vega := cards[0], cards[2], cards[4]
	if x.Index != 1 || x.MiB != 24560 || x.Order != 1 || x.Load != nil || x.Temp != nil {
		t.Errorf("%+v", x)
	}
	if navi.Order != 0 || navi.Used != 1024 || navi.Load == nil || *navi.Load != 0 || navi.Temp == nil || *navi.Temp != 51 || len(navi.Nodes) != 2 {
		t.Errorf("%+v", navi)
	}
	if vega.Order != 2 || vega.MiB != 16000 || vega.Used != 100 || cards[3].MiB != 16000 || cards[1].MiB != 0 {
		t.Errorf("%+v %+v", vega, cards)
	}
	only := t.TempDir()
	os.CopyFS(filepath.Join(only, "class/drm/card5"), os.DirFS(filepath.Join(sys, "class/drm/card5")))
	if c, err := sysfsCards(only, dev, 0); len(c) != 0 || err == nil || !strings.Contains(err.Error(), "--device /dev/dri") {
		t.Error("a card without a device file:", c, err)
	}
}

func TestCardsOfMac(t *testing.T) {
	cards, err := profilerCards([]byte(`{"SPDisplaysDataType":[{"_name":"Apple M2 Pro","sppci_model":"Apple M2 Pro","spdisplays_vendor":"sppci_vendor_Apple","sppci_cores":"19"}]}`), 32768)
	if err != nil || len(cards) != 1 || cards[0].Vendor != apple || !cards[0].Shared || cards[0].MiB != 16384 {
		t.Fatalf("%v %+v", err, cards)
	}
	cards, err = profilerCards([]byte(`{"SPDisplaysDataType":[{"sppci_model":"Intel UHD Graphics 630","spdisplays_vendor":"Intel","spdisplays_vram_shared":"1536 MB"},{"sppci_model":"AMD Radeon Pro 5500M","spdisplays_vendor":"sppci_vendor_amd","spdisplays_vram":"8 GB"}]}`), 16384)
	if err != nil {
		t.Fatal(err)
	}
	if cards = numberCards(cards, 0); cards[0].Vendor != amd || cards[0].MiB != 8192 || cards[0].Shared || cards[1].Vendor != intel || !cards[1].Shared {
		t.Fatalf("%+v", cards)
	}
}

// mixed is a device with cards of three makers.
func mixed() []gpuCard {
	return []gpuCard{
		{Index: 0, UUID: "GPU-n", Name: "NVIDIA RTX 4090", Vendor: nvidia, MiB: 24000, Bus: "0000:01:00.0"},
		{Index: 1, UUID: "PCI-a", Name: "AMD Radeon RX 7900 XTX", Vendor: amd, MiB: 24000, Order: 1, Bus: "0000:03:00.0", Nodes: []string{"/dev/dri/renderD129"}},
		{Index: 2, UUID: "PCI-b", Name: "AMD Radeon RX 6800", Vendor: amd, MiB: 16000, Order: 0, Bus: "0000:0b:00.0", Nodes: []string{"/dev/dri/renderD128"}},
		{Index: 3, UUID: "PCI-c", Name: "Intel UHD Graphics 770", Vendor: intel, MiB: 16000, Shared: true, Bus: "0000:00:02.0"},
	}
}

func TestTasksChooseMakers(t *testing.T) {
	cards := mixed()
	place := func(offered []gpuCard, x Task) (refused, []int) {
		t.Helper()
		q, _ := newQueue(t)
		n := node("pc", 8)
		n.Level, n.GPUs, n.Code, n.ReadsBlobs, n.Builders = agentLevel, offered, true, true, []string{"image"}
		n.GPU, _, _ = cardTotals(offered)
		x.GPU, x.Resources = true, Resources{1, 256}
		if x.Kind == "" {
			x.Kind, x.Profile = "local", "stats"
		}
		add(t, q, x)
		jobs, err := q.poll(Poll{Node: n}, time.Now(), "worker")
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 0 {
			return q.refusal(q.Jobs[0], n), nil
		}
		return refused{}, jobs[0].GPUCards
	}
	with := func(vendors ...string) Task { return Task{TaskExtra: TaskExtra{GPUVendors: vendors}} }
	two := func(x Task) Task { x.GPUCount = 2; return x }
	amdOnly := cards[1:3]
	for name, c := range map[string]struct {
		cards []gpuCard
		task  Task
		want  []int
		code  string
	}{
		"silence means NVIDIA":            {cards, with(), []int{0}, ""},
		"silence without NVIDIA":          {amdOnly, with(), nil, "gpu-vendor"},
		"AMD":                             {cards, with("amd"), []int{2}, ""},
		"AMD or Intel, own memory first":  {cards, with("intel", "amd"), []int{2}, ""},
		"Intel":                           {cards, with("intel"), []int{3}, ""},
		"Apple":                           {cards, with("apple"), nil, "gpu-vendor"},
		"any of the built-in one":         {cards[3:], with("any"), []int{3}, ""},
		"two of one maker":                {cards, two(with("any")), []int{2, 1}, ""},
		"two of NVIDIA":                   {cards, two(with("nvidia")), nil, "gpu-cards"},
		"no mixture":                      {[]gpuCard{cards[0], cards[1]}, two(with("nvidia", "amd")), nil, "gpu-cards"},
		"a model names the maker":         {cards, Task{TaskExtra: TaskExtra{GPUModel: "7900"}}, []int{1}, ""},
		"an address names the card":       {cards, Task{TaskExtra: TaskExtra{GPUIndex: "PCI-b"}}, []int{2}, ""},
		"a bare number is one of NVIDIA":  {amdOnly, Task{TaskExtra: TaskExtra{GPUIndex: "1"}}, nil, "gpu-vendor"},
		"memory of the chosen maker only": {cards, Task{GPUMiB: 20000, TaskExtra: TaskExtra{GPUVendors: []string{"intel"}}}, nil, "gpu-memory"},
		"an old agent":                    {[]gpuCard{{Name: "RTX", MiB: 8000}}, with("nvidia"), []int{0}, ""},
		"an old agent has no AMD":         {[]gpuCard{{Name: "RTX", MiB: 8000}}, with("amd"), nil, "gpu-vendor"},
		"a container of Docker Desktop":   {[]gpuCard{{Index: 0, Name: "AMD", Vendor: amd, MiB: 8000, NoDocker: true}}, Task{Kind: "image", Image: "x", TaskExtra: TaskExtra{GPUVendors: []string{"amd"}}}, nil, "gpu-docker"},
	} {
		why, got := place(c.cards, c.task)
		if !slices.Equal(got, c.want) || why.Code != c.code {
			t.Errorf("%s: cards %v, refused %q (%s)", name, got, why.Code, why.Text)
		}
	}
}

func TestMakersAreChecked(t *testing.T) {
	q, url := newMain(t)
	launch := func(gpu string) (Task, error) {
		err := work(url, "admin", workRequest{Action: "launch", Text: "orbita: 1\ntask:\n  program: {code: x}\n  resources: {gpu: " + gpu + "}\n"}, nil)
		if err != nil {
			return Task{}, err
		}
		return q.Jobs[len(q.Jobs)-1].Task, nil
	}
	for text, want := range map[string][]string{"{vendors: amd}": {"amd"}, "{vendors: [AMD, intel, amd]}": {"amd", "intel"}, "{vendors: [amd, any]}": {"any"}, "{memory_mib: 4096}": nil} {
		if x, err := launch(text); err != nil || !slices.Equal(x.GPUVendors, want) || !x.GPU {
			t.Errorf("%s: %v %v", text, x.GPUVendors, err)
		}
	}
	if _, err := launch("{vendors: [voodoo]}"); err == nil || !strings.Contains(err.Error(), "voodoo") {
		t.Error("an unknown maker:", err)
	}
	var j Job
	plain := request{Task: Task{Kind: "local", Profile: "render", Resources: Resources{1, 256}, GPU: true, TaskExtra: TaskExtra{GPUVendors: []string{" AMD "}}}}
	if err := call(url, "submit", "admin", plain, &j); err != nil || !slices.Equal(j.GPUVendors, []string{"amd"}) {
		t.Error("the plain submission:", err, j.GPUVendors)
	}
	plain.GPU = false
	if err := call(url, "submit", "admin", plain, &j); err == nil {
		t.Error("a maker without a card was accepted")
	}
	q.Lock()
	for i := range q.Jobs {
		q.Jobs[i].Doc = ""
	}
	id, vendors := q.Jobs[0].ID, q.Jobs[0].GPUVendors
	q.Unlock()
	var x struct{ Text string }
	if err := work(url, "admin", workRequest{Action: "export", ID: id}, &x); err != nil {
		t.Fatal(err)
	}
	if err := work(url, "admin", workRequest{Action: "launch", Text: x.Text}, nil); err != nil || !slices.Equal(q.Jobs[len(q.Jobs)-1].GPUVendors, vendors) {
		t.Error("lost in the export:", err, x.Text)
	}
}

// A program sees only the cards it was given.
func TestProgramsSeeTheirCards(t *testing.T) {
	n := Node{GPU: "x", GPUs: mixed()}
	env := func(cards ...int) map[string]string {
		out := map[string]string{}
		for _, e := range cardEnv(Job{Task: Task{GPU: len(cards) > 0, TaskExtra: TaskExtra{GPUCards: cards}}}, n) {
			k, v, _ := strings.Cut(e, "=")
			out[k] = v
		}
		return out
	}
	rocm := "ROCR_VISIBLE_DEVICES"
	if runtime.GOOS != "linux" {
		rocm = "HIP_VISIBLE_DEVICES"
	}
	if e := env(); e["CUDA_VISIBLE_DEVICES"] != "-1" || e["HIP_VISIBLE_DEVICES"] != "-1" || e["ONEAPI_DEVICE_SELECTOR"] != "*:cpu" || e["CLUSTER_GPU_VENDOR"] != "" {
		t.Error("no cards:", e)
	}
	if e := env(0); e["CUDA_VISIBLE_DEVICES"] != "GPU-n" || e["HIP_VISIBLE_DEVICES"] != "-1" || e["CLUSTER_GPU_VENDOR"] != nvidia {
		t.Error("NVIDIA:", e)
	}
	if e := env(1, 2); e["CUDA_VISIBLE_DEVICES"] != "-1" || e[rocm] != "1,0" || e["CLUSTER_GPU_VENDOR"] != amd || e["CLUSTER_GPU_BUS"] != "0000:03:00.0,0000:0b:00.0" || e["CLUSTER_GPU_INDEX"] != "1,2" {
		t.Error("AMD:", e)
	}
	if e := env(3); e["ZE_AFFINITY_MASK"] != "0" || e["CUDA_VISIBLE_DEVICES"] != "-1" || e["ONEAPI_DEVICE_SELECTOR"] != "" {
		t.Error("Intel:", e)
	}
	box := func(cards ...int) string {
		return strings.Join(boxCards(Job{Task: Task{GPU: true, TaskExtra: TaskExtra{GPUCards: cards}}}, n), " ")
	}
	if s := box(0); !strings.HasPrefix(s, `--gpus "device=GPU-n"`) {
		t.Error(s)
	}
	if s := box(2); strings.Contains(s, "--gpus") || !strings.Contains(s, "--device /dev/dri/renderD128") || strings.Contains(s, "renderD129") || !strings.Contains(s, "CLUSTER_GPU_VENDOR=amd") {
		t.Error(s)
	}
}

func TestOfferedCards(t *testing.T) {
	cards := mixed()
	for which, want := range map[string][]int{"0": {0}, "all": {0, 1, 2, 3}, "amd": {1, 2}, "AMD,intel": {1, 2, 3}, "discrete": {0, 1, 2}, "discrete,amd,3": {0, 1, 2, 3}} {
		got, err := pickCards(cards, which)
		var at []int
		for _, c := range got {
			at = append(at, c.Index)
		}
		if err != nil || !slices.Equal(at, want) {
			t.Error(which, at, err)
		}
	}
	for _, bad := range []string{"apple", "9", "amd,1,1", "radeon"} {
		if _, err := pickCards(cards, bad); err == nil {
			t.Error("accepted", bad)
		}
	}
	if name, total, _ := cardTotals(cards[1:]); name != "AMD Radeon RX 7900 XTX, AMD Radeon RX 6800, Intel UHD Graphics 770" || total != 40000 {
		t.Error(name, total)
	}
	if _, total, _ := cardTotals(cards[3:]); total != 16000 {
		t.Error("the only card counts:", total)
	}
}
