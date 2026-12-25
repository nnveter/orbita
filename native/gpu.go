package main

// The video card: which one the device has, how much video memory it holds
// and how much is in use. A task may ask for an amount of video memory; then
// several tasks share the card while their sum fits. Without an amount a
// task takes the whole card.

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// nvidiaSMI finds the tool. Under Docker Desktop on Windows (WSL 2) it is
// mounted in /usr/lib/wsl/lib rather than on PATH.
func nvidiaSMI() (string, error) {
	tool, err := exec.LookPath("nvidia-smi")
	if err == nil {
		return tool, nil
	}
	for _, p := range []string{"/usr/lib/wsl/lib/nvidia-smi", `C:\Windows\System32\nvidia-smi.exe`} {
		if fileExists(p) {
			return p, nil
		}
	}
	return "", errors.New("nvidia-smi не найден; для контейнера требуется запуск с --gpus all")
}

func parseGPU(line string) (name string, total, used int, err error) {
	f := strings.Split(strings.TrimSpace(line), ",")
	if len(f) < 3 {
		return "", 0, 0, errors.New("nvidia-smi: нераспознанный ответ")
	}
	n := len(f)
	// Memory reads "[N/A]" on some shared cards: the card works, its size
	// is unknown.
	total, _ = strconv.Atoi(strings.TrimSpace(f[n-2]))
	used, _ = strconv.Atoi(strings.TrimSpace(f[n-1]))
	if name = strings.TrimSpace(strings.Join(f[:n-2], ",")); name == "" {
		return "", 0, 0, errors.New("nvidia-smi: карта не названа")
	}
	return name, total, used, nil
}

// gpuCard is one card of a device.
type gpuCard struct {
	Index  int
	UUID   string `json:",omitempty"`
	Name   string
	MiB    int    `json:",omitempty"` // 0: unknown
	Used   int    `json:",omitempty"`
	Temp   *int   `json:",omitempty"` // degrees; nil: the card does not tell
	Load   *int   `json:",omitempty"` // percent; nil: the card does not tell
	Driver string `json:",omitempty"`
	// Vendor is the maker, see gpucards.go; "" from agents that know NVIDIA
	// only. Shared: built into the processor, uses the memory of the computer.
	Vendor string `json:",omitempty"`
	Shared bool   `json:",omitempty"`
	Bus    string `json:",omitempty"` // PCI address
	// NoDocker: containers cannot get this card here.
	NoDocker bool `json:",omitempty"`
	// Order is the number among the cards of its maker, Nodes the device files.
	Order int      `json:"-"`
	Nodes []string `json:"-"`
}

// queryNVIDIA reads the cards nvidia-smi knows.
func queryNVIDIA() ([]gpuCard, error) {
	tool, err := nvidiaSMI()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, tool, "--query-gpu=index,uuid,driver_version,temperature.gpu,utilization.gpu,name,memory.total,memory.used", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return nil, err
	}
	cards, err := parseGPUs(string(b))
	for i := range cards {
		cards[i].Bus = nvidiaBuses()[cards[i].UUID]
	}
	return cards, err
}

// nvidiaBuses are the PCI addresses by UUID; they do not change while the
// agent works.
var nvidiaBuses = sync.OnceValue(func() map[string]string {
	out := map[string]string{}
	tool, err := nvidiaSMI()
	if err != nil {
		return out
	}
	for _, l := range strings.Split(output(8*time.Second, tool, "--query-gpu=uuid,pci.bus_id", "--format=csv,noheader"), "\n") {
		if id, bus, ok := strings.Cut(l, ","); ok {
			// 00000000:01:00.0 has a longer domain than the rest of the world.
			if bus = strings.ToLower(strings.TrimSpace(bus)); len(bus) == 16 {
				bus = bus[4:]
			}
			out[strings.TrimSpace(id)] = bus
		}
	}
	return out
})

func parseGPUs(text string) ([]gpuCard, error) {
	var out []gpuCard
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		f := strings.SplitN(line, ",", 6)
		if len(f) < 6 {
			continue
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		name, total, used, err := parseGPU(f[5])
		if err != nil {
			return nil, err
		}
		c := gpuCard{UUID: f[1], Driver: f[2], Name: name, MiB: total, Used: used}
		if c.Index, err = strconv.Atoi(f[0]); err != nil {
			return nil, errors.New("nvidia-smi: нераспознанный ответ")
		}
		c.Temp, c.Load = sensor(f[3]), sensor(f[4])
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("nvidia-smi: карт нет")
	}
	return out, nil
}

// sensor reads a measurement; "[N/A]" is no zero.
func sensor(s string) *int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil
	}
	return &n
}

// pickCards leaves the cards the owner offers: "0", "0,2", "all", makers like
// "amd,intel", or "discrete" for those with memory of their own.
func pickCards(cards []gpuCard, which string) ([]gpuCard, error) {
	if which == "all" {
		return cards, nil
	}
	var out []gpuCard
	for _, x := range strings.Split(which, ",") {
		x = strings.ToLower(strings.TrimSpace(x))
		if x == "discrete" || slices.Contains(gpuVendors, x) {
			found := false
			for _, c := range cards {
				if x == "discrete" && !c.Shared || c.vendor() == x {
					found = true
					if !slices.ContainsFunc(out, func(o gpuCard) bool { return o.Index == c.Index }) {
						out = append(out, c)
					}
				}
			}
			if !found {
				return nil, errors.New("-gpus: карт " + x + " нет")
			}
			continue
		}
		n, err := strconv.Atoi(x)
		if err != nil {
			return nil, errors.New("-gpus: номера карт или производители через запятую, discrete либо all")
		}
		i := slices.IndexFunc(cards, func(c gpuCard) bool { return c.Index == n })
		if i < 0 {
			return nil, errors.New("-gpus: карты " + strconv.Itoa(n) + " нет")
		}
		if slices.ContainsFunc(out, func(c gpuCard) bool { return c.Index == n }) {
			return nil, errors.New("-gpus: карта " + strconv.Itoa(n) + " названа дважды")
		}
		out = append(out, cards[i])
	}
	return out, nil
}

// gpuMeter measures the cards in the background: the tool may take a
// second, and polls must not wait for it.
type gpuMeter struct {
	sync.Mutex
	cards   []gpuCard
	at      time.Time
	running bool
}

func (m *gpuMeter) read() []gpuCard {
	m.Lock()
	defer m.Unlock()
	if !m.running && time.Since(m.at) > 10*time.Second {
		m.running = true
		go func() {
			cards, err := queryGPUs()
			m.Lock()
			defer m.Unlock()
			m.running, m.at = false, time.Now()
			if err == nil {
				m.cards = cards
			}
		}()
	}
	return m.cards
}

// of is the memory in use on the given cards.
func (m *gpuMeter) of(index []int) int {
	n := 0
	for _, c := range m.read() {
		if slices.Contains(index, c.Index) {
			n += c.Used
		}
	}
	return n
}

// refreshCards puts fresh measurements into the cards a device offers.
func refreshCards(n *Node, cards []gpuCard) {
	if len(cards) == 0 || n.GPUFound == "" {
		return
	}
	offered := slices.Clone(n.GPUs)
	for i := range offered {
		for _, c := range cards {
			if c.Index == offered[i].Index {
				offered[i].Used, offered[i].Temp, offered[i].Load = c.Used, c.Temp, c.Load
			}
		}
	}
	if _, _, n.GPUUsedMiB = cardTotals(offered); len(offered) == 0 {
		n.GPUUsedMiB = cards[0].Used
	}
	n.GPUs = offered
}

/* Main */

// cards are the offered cards of a device; agents before 1.9 report one.
func (n Node) cards() []gpuCard {
	if n.GPU == "" {
		return nil
	}
	if len(n.GPUs) > 0 {
		return n.GPUs
	}
	return []gpuCard{{Name: n.GPU, MiB: n.GPUMiB, Used: n.GPUUsedMiB}}
}

// cardMatches tells whether a task may use the card at all.
func cardMatches(j Job, c gpuCard) bool {
	if !j.takesVendor(c.vendor()) || j.Kind == "image" && c.NoDocker {
		return false
	}
	if j.GPUModel != "" && !strings.Contains(strings.ToLower(c.Name), strings.ToLower(j.GPUModel)) {
		return false
	}
	return j.GPUIndex == "" || j.GPUIndex == strconv.Itoa(c.Index) || c.UUID != "" && strings.EqualFold(j.GPUIndex, c.UUID)
}

// cardRoom is what one card can still give to tasks.
type cardRoom struct {
	gpuCard
	total, free int // free: not reserved by tasks; total 0: unknown size
	measured    int // free on the card right now
	tasks       int
	whole       bool // a task holds the whole card
	limited     bool // the owner offers a part: never given whole
}

// gpuRoom is what a device can still give to tasks with video cards. The
// reservation is a promise between tasks: nothing stops a program from
// taking more memory than it asked for.
type gpuRoom struct {
	cards []cardRoom
	// sessions NVENC still takes, -1 unknown (media.go).
	sessions int
}

// newGPURoom offers at most limit MiB of every card, 0 for all of it.
func newGPURoom(n Node, limit int) gpuRoom {
	g := gpuRoom{sessions: encodeSessions(n)}
	for i, c := range n.cards() {
		// One card is one card, whatever a device says.
		if slices.ContainsFunc(n.cards()[:i], func(o gpuCard) bool { return o.Index == c.Index || c.UUID != "" && o.UUID == c.UUID }) {
			continue
		}
		r := cardRoom{gpuCard: c, total: c.MiB, measured: c.MiB - c.Used}
		if limit > 0 && c.MiB > limit {
			r.total, r.limited = limit, true
		}
		r.free = r.total
		g.cards = append(g.cards, r)
	}
	return g
}

func (r cardRoom) fits(j Job) bool {
	if r.whole || !cardMatches(j, r.gpuCard) {
		return false
	}
	if j.GPUMiB == 0 || r.total == 0 {
		return r.tasks == 0 && !r.limited
	}
	return j.GPUMiB <= r.free && j.GPUMiB <= r.measured
}

// choose finds cards for a task, nil when they are not free. Tasks that share
// a card fill the fullest one first, so whole cards stay whole.
func (g *gpuRoom) choose(j Job) []int {
	want := max(1, j.GPUCount)
	fit := map[string][]int{}
	var vendors []string
	for i, c := range g.cards {
		if c.fits(j) {
			v := c.vendor()
			if fit[v] == nil {
				vendors = append(vendors, v)
			}
			fit[v] = append(fit[v], i)
		}
	}
	// The cards of one run are of one maker: no program drives a mixture. A
	// card with memory of its own goes before one built into the processor.
	var best []int
	rank := func(at []int) (n int) {
		for _, i := range at {
			if g.cards[i].Shared {
				n++
			}
		}
		return
	}
	for _, v := range vendors {
		at := fit[v]
		if len(at) < want {
			continue
		}
		slices.SortStableFunc(at, func(a, b int) int {
			x, y := g.cards[a], g.cards[b]
			if x.Shared != y.Shared {
				return map[bool]int{true: 1, false: -1}[x.Shared]
			}
			return x.free - y.free
		})
		if at = at[:want]; best == nil || rank(at) < rank(best) {
			best = at
		}
	}
	return best
}

// fits reports whether the task can start now.
func (g *gpuRoom) fits(j Job) bool {
	return !j.GPU || g.choose(j) != nil && (g.sessions != 0 || !usesNVENC(j))
}

// take reserves cards for a task and returns their numbers. A task that runs
// already names its cards. Fresh tasks have not used memory yet, so they
// also lower what the last measurement promised.
func (g *gpuRoom) take(j Job, fresh bool) []int {
	if !j.GPU || len(g.cards) == 0 {
		return nil
	}
	if g.sessions > 0 && usesNVENC(j) {
		g.sessions--
	}
	var at []int
	for i, c := range g.cards {
		if slices.Contains(j.GPUCards, c.Index) {
			at = append(at, i)
		}
	}
	if len(at) == 0 {
		if at = g.choose(j); at == nil { // after a restart: any card stands for it
			at = []int{0}
		}
	}
	var out []int
	for _, i := range at {
		c := &g.cards[i]
		out = append(out, c.Index)
		c.tasks++
		if j.GPUMiB == 0 || c.total == 0 {
			c.whole, c.free = true, 0
			continue
		}
		c.free -= j.GPUMiB
		if fresh {
			c.measured -= j.GPUMiB
		}
	}
	return out
}

// cardViews describes the cards for the panel.
type cardView struct {
	gpuCard
	Offered int
	Held    int
	Whole   bool `json:",omitempty"`
	Tasks   int  `json:",omitempty"`
}

func (g gpuRoom) views() []cardView {
	var out []cardView
	for _, c := range g.cards {
		out = append(out, cardView{c.gpuCard, c.total, c.total - c.free, c.whole, c.tasks})
	}
	return out
}

// visibleCards is what CUDA programs may see: the cards of the task, or none.
func visibleCards(j Job, n Node) string {
	if !j.GPU {
		return "-1"
	}
	if len(j.GPUCards) == 0 {
		return "0"
	}
	if cards := assigned(j, n); len(cards) > 0 && cards[0].vendor() != nvidia {
		return "-1"
	}
	var out []string
	for _, i := range j.GPUCards {
		id := strconv.Itoa(i)
		for _, c := range n.GPUs {
			if c.Index == i && c.UUID != "" {
				id = c.UUID // numbers of CUDA may be ordered otherwise
			}
		}
		out = append(out, id)
	}
	return strings.Join(out, ",")
}
