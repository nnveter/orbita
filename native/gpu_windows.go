package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	createDXGI     = windows.NewLazySystemDLL("dxgi.dll").NewProc("CreateDXGIFactory1")
	gdi32          = windows.NewLazySystemDLL("gdi32.dll")
	kmtOpen        = gdi32.NewProc("D3DKMTOpenAdapterFromLuid")
	kmtQuery       = gdi32.NewProc("D3DKMTQueryAdapterInfo")
	kmtClose       = gdi32.NewProc("D3DKMTCloseAdapter")
	pdh            = windows.NewLazySystemDLL("pdh.dll")
	pdhOpenQuery   = pdh.NewProc("PdhOpenQueryW")
	pdhAdd         = pdh.NewProc("PdhAddEnglishCounterW")
	pdhCollect     = pdh.NewProc("PdhCollectQueryData")
	pdhArray       = pdh.NewProc("PdhGetFormattedCounterArrayW")
	dxgiFactory1ID = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
)

func fileGroup(string) string { return "" }

type luid struct {
	low  uint32
	high int32
}

// key is how the performance counters name an adapter.
func (l luid) key() string { return fmt.Sprintf("luid_0x%08x_0x%08x", uint32(l.high), l.low) }

type adapterDesc struct {
	name                               [128]uint16
	vendor, device, subsys, revision   uint32
	ownMemory, ownSystem, sharedMemory uintptr
	id                                 luid
	flags                              uint32
}

// method calls a method of a COM object by its place in the table.
func method(obj unsafe.Pointer, i int, args ...uintptr) uintptr {
	table := *(**[32]uintptr)(obj)
	r, _, _ := syscall.SyscallN(table[i], append([]uintptr{uintptr(obj)}, args...)...)
	return r
}

type winCard struct {
	gpuCard
	id luid
}

// adapters asks Windows for its video adapters, without those drawn by the
// processor or by a remote desktop.
func adapters() ([]winCard, error) {
	var factory unsafe.Pointer
	if createDXGI.Find() != nil {
		return nil, errors.New("DXGI недоступен")
	}
	if hr, _, _ := createDXGI.Call(uintptr(unsafe.Pointer(&dxgiFactory1ID)), uintptr(unsafe.Pointer(&factory))); int32(hr) < 0 || factory == nil {
		return nil, fmt.Errorf("DXGI: ошибка 0x%08x", uint32(hr))
	}
	defer method(factory, 2) // Release
	var out []winCard
	for i := range 64 {
		var a unsafe.Pointer
		if hr := method(factory, 12, uintptr(i), uintptr(unsafe.Pointer(&a))); int32(hr) < 0 || a == nil { // EnumAdapters1
			break
		}
		var d adapterDesc
		hr := method(a, 10, uintptr(unsafe.Pointer(&d))) // GetDesc1
		method(a, 2)
		vendor := pciVendors[uint64(d.vendor)]
		if int32(hr) < 0 || d.flags&3 != 0 || vendor == "" {
			continue
		}
		c := winCard{gpuCard{Vendor: vendor, Name: strings.TrimSpace(windows.UTF16ToString(d.name[:])), MiB: int(d.ownMemory >> 20), Order: -1, NoDocker: true}, d.id}
		if c.Shared = c.MiB < 1024; c.Shared { // built in: Windows lends it up to half of the memory
			c.MiB = int(d.sharedMemory >> 20)
		}
		bus, temp := adapterFacts(d.id)
		c.Bus, c.Temp = bus, temp
		out = append(out, c)
	}
	return out, nil
}

// adapterFacts asks the graphics kernel for the address and the temperature.
func adapterFacts(id luid) (bus string, temp *int) {
	open := struct {
		id     luid
		handle uint32
	}{id: id}
	if st, _, _ := kmtOpen.Call(uintptr(unsafe.Pointer(&open))); st != 0 {
		return "", nil
	}
	defer kmtClose.Call(uintptr(unsafe.Pointer(&open.handle)))
	ask := func(kind uint32, data unsafe.Pointer, size uintptr) bool {
		q := struct {
			handle, kind uint32
			data         unsafe.Pointer
			size         uint32
		}{open.handle, kind, data, uint32(size)}
		st, _, _ := kmtQuery.Call(uintptr(unsafe.Pointer(&q)))
		return st == 0
	}
	var at struct{ bus, device, function uint32 }
	if ask(6, unsafe.Pointer(&at), unsafe.Sizeof(at)) {
		bus = fmt.Sprintf("0000:%02x:%02x.%d", at.bus, at.device, at.function)
	}
	var perf struct {
		card                                                uint32
		memHz, maxMemHz, maxMemHzOC, memBandwidth, pcieband uint64
		fan, power, temp                                    uint32 // the last in tenths of a degree
		state                                               byte
	}
	if ask(62, unsafe.Pointer(&perf), unsafe.Sizeof(perf)) && perf.temp > 0 && perf.temp < 1500 {
		t := int(perf.temp / 10)
		temp = &t
	}
	return
}

// gpuCounters is one open query of the performance counters: the load needs
// two looks at different times.
type gpuCounters struct {
	sync.Mutex
	query             uintptr
	own, shared, busy uintptr
	looks             int
	bad               bool
}

var gpuPerf gpuCounters

// read returns by adapter the memory in use and the load, that of its busiest
// engine, as the task manager does.
func (g *gpuCounters) read() (own, shared map[string]int, load map[string]float64) {
	g.Lock()
	defer g.Unlock()
	if g.query == 0 && !g.bad {
		g.bad = pdhOpenQuery.Find() != nil
		if !g.bad {
			st, _, _ := pdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&g.query)))
			for path, to := range map[string]*uintptr{`\GPU Adapter Memory(*)\Dedicated Usage`: &g.own, `\GPU Adapter Memory(*)\Shared Usage`: &g.shared, `\GPU Engine(*)\Utilization Percentage`: &g.busy} {
				p, _ := windows.UTF16PtrFromString(path)
				if s, _, _ := pdhAdd.Call(g.query, uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(to))); s != 0 {
					*to = 0
				}
			}
			g.bad = st != 0
		}
	}
	if g.bad {
		return nil, nil, nil
	}
	if st, _, _ := pdhCollect.Call(g.query); st != 0 {
		return nil, nil, nil
	}
	g.looks++
	memory := func(counter uintptr) map[string]int {
		var out map[string]int
		for name, v := range counterValues(counter) {
			if id := adapterOf(name); id != "" {
				if out == nil {
					out = map[string]int{}
				}
				out[id] += int(v / (1 << 20))
			}
		}
		return out
	}
	own, shared = memory(g.own), memory(g.shared)
	if g.looks > 1 {
		engines := map[string]float64{}
		for name, v := range counterValues(g.busy) {
			if _, engine, ok := strings.Cut(name, "_luid_"); ok {
				engines["luid_"+engine] += v
			}
		}
		load = map[string]float64{}
		for name, v := range engines {
			id := adapterOf(name)
			load[id] = max(load[id], min(v, 100))
		}
	}
	return
}

// adapterOf finds "luid_0x…_0x…" in the name of a counter.
func adapterOf(name string) string {
	i := strings.Index(name, "luid_")
	if i < 0 || len(name) < i+len("luid_0x00000000_0x00000000") {
		return ""
	}
	return name[i : i+len("luid_0x00000000_0x00000000")]
}

func counterValues(counter uintptr) map[string]float64 {
	const asDouble, moreData = 0x200, 0x800007D2
	type item struct {
		name   *uint16
		status uint32
		value  float64
	}
	if counter == 0 {
		return nil
	}
	var size, n uint32
	if st, _, _ := pdhArray.Call(counter, asDouble, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&n)), 0); uint32(st) != moreData || size == 0 {
		return nil
	}
	size += 64 << 10 // programs start meanwhile
	buf := make([]uint64, size/8+1)
	if st, _, _ := pdhArray.Call(counter, asDouble, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))); st != 0 {
		return nil
	}
	out := map[string]float64{}
	for _, it := range unsafe.Slice((*item)(unsafe.Pointer(&buf[0])), n) {
		if it.status <= 1 {
			// Copies of one name get no number here, so equal ones add up.
			out[strings.ToLower(windows.UTF16PtrToString(it.name))] += it.value
		}
	}
	return out
}

func otherCards() ([]gpuCard, error) {
	list, err := adapters()
	if err != nil {
		return nil, err
	}
	var out []gpuCard
	for _, c := range measured(list) {
		if c.Vendor != nvidia {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("видеокарты не найдены")
	}
	return out, nil
}

func measured(list []winCard) []gpuCard {
	own, shared, load := gpuPerf.read()
	var out []gpuCard
	for _, c := range list {
		id := c.id.key()
		if c.Used = own[id]; c.Shared {
			c.Used = shared[id]
		}
		if v, ok := load[id]; ok {
			n := int(v + 0.5)
			c.Load = &n
		}
		out = append(out, c.gpuCard)
	}
	return out
}
