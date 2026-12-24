package main

// Video cards of every maker. NVIDIA tells everything through nvidia-smi;
// the others are found through the system: sysfs on Linux, DXGI and the
// performance counters on Windows, system_profiler on macOS. A task names
// the makers it can use and sees only the cards it was given.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	nvidia = "nvidia"
	amd    = "amd"
	intel  = "intel"
	apple  = "apple"
	// anyVendor suits programs on Vulkan, OpenCL and the like.
	anyVendor = "any"
)

var gpuVendors = []string{nvidia, amd, intel, apple, "qualcomm", "moore"}

var vendorNames = map[string]string{nvidia: "NVIDIA", amd: "AMD", intel: "Intel", apple: "Apple", "qualcomm": "Qualcomm", "moore": "Moore Threads"}

var pciVendors = map[uint64]string{0x10de: nvidia, 0x1002: amd, 0x1022: amd, 0x8086: intel, 0x106b: apple, 0x5143: "qualcomm", 0x1ed5: "moore"}

// vendor of a card; agents before 1.9 know only NVIDIA.
func (c gpuCard) vendor() string {
	if c.Vendor == "" {
		return nvidia
	}
	return c.Vendor
}

// cleanVendors checks the makers a task names. None means NVIDIA, as it was
// when there were no others: such programs are written for CUDA.
func cleanVendors(list []string) ([]string, error) {
	var out []string
	for _, v := range list {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == anyVendor {
			return []string{anyVendor}, nil
		}
		if !slices.Contains(gpuVendors, v) {
			return nil, fmt.Errorf("неизвестный производитель видеокарты «%s»; есть %s, any", clipName(v, 30), strings.Join(gpuVendors, ", "))
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, nil
}

// takesVendor tells whether a task can use cards of a maker. A model or the
// ID of a card says enough by itself.
func (t Task) takesVendor(v string) bool {
	if len(t.GPUVendors) == 0 {
		_, err := strconv.Atoi(t.GPUIndex)
		return v == nvidia || t.GPUModel != "" || t.GPUIndex != "" && err != nil
	}
	return slices.Contains(t.GPUVendors, anyVendor) || slices.Contains(t.GPUVendors, v)
}

func (t Task) vendorText() string {
	if len(t.GPUVendors) == 0 {
		return vendorNames[nvidia]
	}
	var out []string
	for _, v := range t.GPUVendors {
		out = append(out, vendorNames[v])
	}
	return strings.Join(out, " или ")
}

// queryGPUs reads all cards of the device: NVIDIA first with their own
// numbers, then the others, those with memory of their own before those built
// into the processor. The numbers of NVIDIA cards never change because of
// the others.
func queryGPUs() ([]gpuCard, error) {
	cards, err := queryNVIDIA()
	next := 0
	for i := range cards {
		cards[i].Vendor = nvidia
		next = max(next, cards[i].Index+1)
	}
	others, why := otherCards()
	others = slices.DeleteFunc(others, func(c gpuCard) bool { return c.Vendor == nvidia }) // without its driver it is of no use
	cards = append(cards, numberCards(others, next)...)
	if len(cards) == 0 {
		if why != nil {
			err = why
		}
		return nil, err
	}
	return cards, nil
}

func numberCards(cards []gpuCard, next int) []gpuCard {
	sort.SliceStable(cards, func(i, j int) bool {
		a, b := cards[i], cards[j]
		if a.Shared != b.Shared {
			return !a.Shared
		}
		return a.Bus < b.Bus
	})
	place := map[string]int{}
	for i := range cards {
		c := &cards[i]
		c.Index = next + i
		if c.Order < 0 {
			c.Order = place[c.Vendor]
		}
		place[c.Vendor]++
		if c.UUID == "" && c.Bus != "" {
			c.UUID = "PCI-" + c.Bus
		}
	}
	return cards
}

// cardTotals describe the offered cards together. Built-in cards use the
// memory of the computer, so they count only when there is nothing else.
func cardTotals(cards []gpuCard) (name string, total, used int) {
	own := slices.ContainsFunc(cards, func(c gpuCard) bool { return !c.Shared })
	var names []string
	count := map[string]int{}
	for _, c := range cards {
		if count[c.Name]++; count[c.Name] == 1 {
			names = append(names, c.Name)
		}
		if !own || !c.Shared {
			total += c.MiB
			used += c.Used
		}
	}
	for i, n := range names {
		if count[n] > 1 {
			names[i] = fmt.Sprintf("%d × %s", count[n], n)
		}
	}
	return strings.Join(names, ", "), total, used
}

/* What a run sees */

// assigned are the cards of a run.
func assigned(j Job, n Node) []gpuCard {
	var out []gpuCard
	for _, i := range j.GPUCards {
		for _, c := range n.GPUs {
			if c.Index == i {
				out = append(out, c)
			}
		}
	}
	return out
}

// cardEnv limits a program to its cards and tells which they are. Every maker
// has a variable of its own for that; graphics programs (Vulkan, OpenGL,
// Metal) know none and find their card by the address in CLUSTER_GPU_BUS.
func cardEnv(j Job, n Node) []string {
	env := []string{"CUDA_VISIBLE_DEVICES=" + visibleCards(j, n)}
	cards := assigned(j, n)
	vendor := ""
	if j.GPU {
		if vendor = nvidia; len(cards) > 0 {
			vendor = cards[0].vendor()
		}
	}
	var orders, names, buses, ids []string
	for _, c := range cards {
		orders, names, buses, ids = append(orders, strconv.Itoa(c.Order)), append(names, c.Name), append(buses, c.Bus), append(ids, strconv.Itoa(c.Index))
	}
	list := strings.Join(orders, ",")
	switch {
	case vendor == amd && runtime.GOOS == "linux":
		// The runtime applies the list below HIP and OpenCL alike.
		env = append(env, "ROCR_VISIBLE_DEVICES="+list)
	case vendor == amd:
		env = append(env, "HIP_VISIBLE_DEVICES="+list, "GPU_DEVICE_ORDINAL="+list)
	default:
		env = append(env, "HIP_VISIBLE_DEVICES=-1", "ROCR_VISIBLE_DEVICES=-1")
	}
	if vendor == intel {
		env = append(env, "ZE_ENABLE_PCI_ID_DEVICE_ORDER=1", "ZE_AFFINITY_MASK="+list)
	} else if vendor == "" {
		env = append(env, "ONEAPI_DEVICE_SELECTOR=*:cpu")
	}
	return append(env, cardFacts(vendor, names, buses, ids)...)
}

func cardFacts(vendor string, names, buses, ids []string) []string {
	if vendor == "" {
		return nil
	}
	return []string{"CLUSTER_GPU_VENDOR=" + vendor, "CLUSTER_GPU_NAMES=" + strings.Join(names, ";"), "CLUSTER_GPU_BUS=" + strings.Join(buses, ","), "CLUSTER_GPU_INDEX=" + strings.Join(ids, ",")}
}

// boxCards gives the cards of a run to a container. NVIDIA has an option of
// Docker for it, the others are plain devices of Linux; inside only the given
// ones exist, so nothing has to be hidden.
func boxCards(j Job, n Node) []string {
	if !j.GPU {
		return nil
	}
	cards := assigned(j, n)
	if len(cards) == 0 || cards[0].vendor() == nvidia {
		which := "all"
		if len(j.GPUCards) > 0 {
			which = `"device=` + visibleCards(j, n) + `"`
		}
		return append([]string{"--gpus", which}, factArgs(nvidia, cards)...)
	}
	var args, groups []string
	give := func(p string) {
		args = append(args, "--device", p)
		if g := fileGroup(p); g != "" && !slices.Contains(groups, g) {
			groups = append(groups, g)
		}
	}
	for _, c := range cards {
		for _, p := range c.Nodes {
			give(p)
		}
	}
	if _, err := os.Stat("/dev/kfd"); err == nil && cards[0].Vendor == amd {
		give("/dev/kfd")
	}
	for _, g := range groups {
		args = append(args, "--group-add", g)
	}
	return append(args, factArgs(cards[0].Vendor, cards)...)
}

func factArgs(vendor string, cards []gpuCard) []string {
	var names, buses, ids, args []string
	for _, c := range cards {
		names, buses, ids = append(names, c.Name), append(buses, c.Bus), append(ids, strconv.Itoa(c.Index))
	}
	for _, e := range cardFacts(vendor, names, buses, ids) {
		args = append(args, "-e", e)
	}
	return args
}

/* Linux: sysfs */

var cardFolder = regexp.MustCompile(`^card\d+$`)

// sysfsCards reads the cards of AMD, Intel and others under sys (/sys). dev
// is /dev: a card nobody here may open is no use and is named in the error.
func sysfsCards(sys, dev string, ram int) ([]gpuCard, error) {
	read := func(parts ...string) string {
		b, err := os.ReadFile(filepath.Join(parts...))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	mib := func(parts ...string) int {
		n, _ := strconv.ParseInt(read(parts...), 10, 64)
		return int(n >> 20)
	}
	list, _ := os.ReadDir(filepath.Join(sys, "class/drm"))
	orders := kfdOrders(sys)
	var out []gpuCard
	var closed error
	for _, e := range list {
		if !cardFolder.MatchString(e.Name()) {
			continue // card0-HDMI-A-1 is a socket
		}
		at := filepath.Join(sys, "class/drm", e.Name(), "device")
		id, err := strconv.ParseUint(strings.TrimPrefix(read(at, "vendor"), "0x"), 16, 32)
		vendor := pciVendors[id]
		if err != nil || vendor == "" || vendor == nvidia {
			continue // also virtual cards of hypervisors
		}
		model, _ := strconv.ParseUint(strings.TrimPrefix(read(at, "device"), "0x"), 16, 32)
		c := gpuCard{Vendor: vendor, Order: -1}
		for _, l := range strings.Split(read(at, "uevent"), "\n") {
			if v, ok := strings.CutPrefix(l, "PCI_SLOT_NAME="); ok {
				c.Bus = strings.TrimSpace(v)
			}
			if v, ok := strings.CutPrefix(l, "DRIVER="); ok {
				c.Driver = strings.TrimSpace(v)
			}
		}
		nodes, _ := os.ReadDir(filepath.Join(at, "drm"))
		for _, n := range nodes {
			if strings.HasPrefix(n.Name(), "renderD") || cardFolder.MatchString(n.Name()) {
				p := filepath.Join(dev, "dri", n.Name())
				if _, err := os.Stat(p); err == nil {
					c.Nodes = append(c.Nodes, filepath.ToSlash(p))
				}
			}
		}
		if c.Name = read(at, "product_name"); c.Name == "" {
			c.Name = pciName(sys, id, model)
		}
		if c.Name == "" {
			c.Name = fmt.Sprintf("%s GPU 0x%04x", vendorNames[vendor], model)
		} else if !strings.Contains(strings.ToLower(c.Name), strings.ToLower(vendorNames[vendor])) {
			c.Name = vendorNames[vendor] + " " + c.Name
		}
		if open := slices.IndexFunc(c.Nodes, func(p string) bool { return strings.Contains(p, "renderD") }); open < 0 {
			closed = fmt.Errorf("%s: нет устройства в %s/dri; для контейнера нужен запуск с --device /dev/dri", c.Name, dev)
			continue
		} else if f, err := os.OpenFile(c.Nodes[open], os.O_RDWR, 0); err != nil {
			closed = fmt.Errorf("%s: нет доступа к %s, добавьте пользователя агента в группы render и video", c.Name, c.Nodes[open])
			continue
		} else {
			f.Close()
		}
		switch vendor {
		case amd:
			c.MiB, c.Used = mib(at, "mem_info_vram_total"), mib(at, "mem_info_vram_used")
			if o, ok := orders[c.Bus]; ok {
				c.Order = o
			}
			if c.Shared = c.MiB > 0 && c.MiB < 1024; c.Shared { // a part of the memory set aside for the screen
				c.MiB, c.Used = mib(at, "mem_info_gtt_total"), mib(at, "mem_info_gtt_used")
			}
			c.Load = sensor(read(at, "gpu_busy_percent"))
		case intel:
			c.Shared = strings.HasSuffix(c.Bus, ":00:02.0") // where processors have theirs
			for _, p := range []string{filepath.Join(at, "tile0", "physical_vram_size_bytes"), filepath.Join(at, "..", "lmem_total_bytes")} {
				if c.MiB == 0 {
					c.MiB = mib(p)
				}
			}
			if c.Shared {
				c.MiB = ram / 2
			}
		}
		temps, _ := filepath.Glob(filepath.Join(at, "hwmon", "hwmon*", "temp1_input"))
		if len(temps) > 0 {
			if t := sensor(read(temps[0])); t != nil {
				*t /= 1000
				c.Temp = t
			}
		}
		out = append(out, c)
	}
	if len(out) == 0 && closed == nil {
		closed = errors.New("видеокарты не найдены")
	}
	return out, closed
}

// kfdOrders are the numbers ROCm gives to AMD cards, by PCI address.
func kfdOrders(sys string) map[string]int {
	root := filepath.Join(sys, "class/kfd/kfd/topology/nodes")
	list, _ := os.ReadDir(root)
	sort.Slice(list, func(i, j int) bool {
		a, _ := strconv.Atoi(list[i].Name())
		b, _ := strconv.Atoi(list[j].Name())
		return a < b
	})
	out := map[string]int{}
	for _, e := range list {
		b, err := os.ReadFile(filepath.Join(root, e.Name(), "properties"))
		if err != nil {
			continue
		}
		p := map[string]uint64{}
		for _, l := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(l, " "); ok {
				p[k], _ = strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			}
		}
		if p["simd_count"] == 0 {
			continue // a processor
		}
		at := p["location_id"]
		out[fmt.Sprintf("%04x:%02x:%02x.%d", p["domain"], at>>8&0xff, at>>3&0x1f, at&7)] = len(out)
	}
	return out
}

// pciName looks a card up in the list of PCI names most systems have.
func pciName(sys string, vendor, device uint64) string {
	for _, p := range []string{"/usr/share/misc/pci.ids", "/usr/share/hwdata/pci.ids", filepath.Join(sys, "pci.ids")} {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		defer f.Close()
		in := false
		for s := bufio.NewScanner(f); s.Scan(); {
			l := s.Text()
			switch {
			case l == "" || l[0] == '#' || strings.HasPrefix(l, "\t\t"):
			case l[0] != '\t':
				if in {
					return ""
				}
				in = strings.HasPrefix(l, fmt.Sprintf("%04x ", vendor))
			case in && strings.HasPrefix(l, fmt.Sprintf("\t%04x ", device)):
				name := strings.TrimSpace(l[5:])
				// "Navi 21 [Radeon RX 6800/6800 XT / 6900 XT]": the name people know.
				if i := strings.LastIndexByte(name, '['); i >= 0 && strings.HasSuffix(name, "]") {
					name = name[i+1 : len(name)-1]
				}
				return name
			}
		}
	}
	return ""
}

/* macOS */

// profilerCards reads "system_profiler SPDisplaysDataType -json".
func profilerCards(b []byte, ram int) ([]gpuCard, error) {
	var x struct {
		Cards []map[string]any `json:"SPDisplaysDataType"`
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return nil, errors.New("system_profiler: нераспознанный ответ")
	}
	text := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	var out []gpuCard
	for i, m := range x.Cards {
		c := gpuCard{Name: text(m, "sppci_model", "_name"), Order: -1, NoDocker: true, UUID: fmt.Sprintf("MAC-%d", i)}
		maker := strings.ToLower(text(m, "spdisplays_vendor"))
		for _, v := range gpuVendors {
			if strings.Contains(maker, v) || strings.Contains(strings.ToLower(c.Name), strings.ToLower(vendorNames[v])) {
				c.Vendor = v
				break
			}
		}
		if c.Vendor == "" && strings.Contains(strings.ToLower(c.Name), "radeon") {
			c.Vendor = amd
		}
		if c.Vendor == "" || c.Name == "" {
			continue
		}
		if f := strings.Fields(text(m, "spdisplays_vram")); len(f) == 2 && c.Vendor != apple {
			n, _ := strconv.Atoi(f[0])
			if c.MiB = n; strings.EqualFold(f[1], "GB") {
				c.MiB = n << 10
			}
		} else {
			c.Shared, c.MiB = true, ram/2
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("видеокарты не найдены")
	}
	return out, nil
}
