package main

// The owner's rules for a device: when it computes, and what stops it. The
// agent only reports what it can sense; Main decides. Rules concern tasks:
// hosting and files go on unless the owner says otherwise.

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// deviceRules limit when a device takes tasks.
type deviceRules struct {
	// Hours when tasks may run; none means always. Zone is that of the owner.
	Hours []workHours `json:",omitempty"`
	Zone  string      `json:",omitempty"`
	// IdleMinutes: only after so long without the keyboard and mouse.
	IdleMinutes int `json:",omitempty"`
	// Games: not while a game or another full-screen program runs.
	Games bool `json:",omitempty"`
	// Temperatures in degrees, 0 without a limit.
	MaxCPUTemp int `json:",omitempty"`
	MaxGPUTemp int `json:",omitempty"`
	// Phones: only while charging, only over Wi-Fi.
	Charging bool `json:",omitempty"`
	WiFi     bool `json:",omitempty"`
	// Stop also ends tasks that run already; they return to the queue.
	Stop bool `json:",omitempty"`
	// Hosting applies the rules to project copies too.
	Hosting bool `json:",omitempty"`
}

// workHours is a span of the day on some weekdays (0 is Sunday). A span that
// ends before it starts goes over midnight.
type workHours struct {
	Days     []int
	From, To string // HH:MM
}

// senses is what a device can tell about its use. A nil value is unknown,
// with the reason in Unknown.
type senses struct {
	IdleSeconds *int              `json:",omitempty"`
	Fullscreen  *bool             `json:",omitempty"`
	CPUTemp     *float64          `json:",omitempty"`
	GPUTemp     *float64          `json:",omitempty"`
	Charging    *bool             `json:",omitempty"`
	WiFi        *bool             `json:",omitempty"`
	Unknown     map[string]string `json:",omitempty"`
}

func clockMinutes(s string) (int, bool) {
	h, m, ok := strings.Cut(s, ":")
	x, e1 := strconv.Atoi(h)
	y, e2 := strconv.Atoi(m)
	if !ok || e1 != nil || e2 != nil || x < 0 || x > 24 || y < 0 || y > 59 || x == 24 && y > 0 {
		return 0, false
	}
	return x*60 + y, true
}

func (r deviceRules) check() error {
	if _, err := time.LoadLocation(r.Zone); err != nil {
		return badAt("Zone", "Неизвестный часовой пояс: "+r.Zone)
	}
	if len(r.Hours) > 21 {
		return badAt("Hours", "Промежутков — до 21")
	}
	for _, h := range r.Hours {
		a, ok1 := clockMinutes(h.From)
		b, ok2 := clockMinutes(h.To)
		if !ok1 || !ok2 || a == b || len(h.Days) == 0 || slices.ContainsFunc(h.Days, func(d int) bool { return d < 0 || d > 6 }) {
			return badAt("Hours", "Укажите дни недели и время вида 22:00–07:00")
		}
	}
	if r.IdleMinutes < 0 || r.IdleMinutes > 1440 {
		return badAt("IdleMinutes", "Простой — до 1440 минут")
	}
	for _, t := range []int{r.MaxCPUTemp, r.MaxGPUTemp} {
		if t != 0 && (t < 40 || t > 110) {
			return badAt("MaxCPUTemp", "Температура — от 40 до 110 °C")
		}
	}
	return nil
}

func (r deviceRules) open(now time.Time) bool {
	if len(r.Hours) == 0 {
		return true
	}
	loc, err := time.LoadLocation(r.Zone)
	if err != nil || r.Zone == "" {
		loc = time.Local
	}
	t := now.In(loc)
	minute, day := t.Hour()*60+t.Minute(), int(t.Weekday())
	for _, h := range r.Hours {
		a, _ := clockMinutes(h.From)
		b, _ := clockMinutes(h.To)
		if a < b {
			if slices.Contains(h.Days, day) && minute >= a && minute < b {
				return true
			}
			continue
		}
		if slices.Contains(h.Days, day) && minute >= a || slices.Contains(h.Days, (day+6)%7) && minute < b {
			return true
		}
	}
	return false
}

// rest is why a device should not compute now. Something the device cannot
// sense keeps it closed: the owner asked for a condition nobody can confirm.
func (r deviceRules) rest(s *senses, now time.Time) refused {
	if !r.open(now) {
		return refused{"hours", "вне часов, заданных владельцем"}
	}
	if s == nil {
		s = &senses{Unknown: map[string]string{}}
	}
	unknown := func(what, key string) refused {
		why := s.Unknown[key]
		if why == "" {
			why = "устройство не сообщает эти данные"
		}
		return refused{"unknown", what + ": " + why}
	}
	if r.IdleMinutes > 0 {
		if s.IdleSeconds == nil {
			return unknown("простой не определяется", "idle")
		}
		if *s.IdleSeconds < r.IdleMinutes*60 {
			return refused{"active", "устройство используется"}
		}
	}
	if r.Games {
		if s.Fullscreen == nil {
			return unknown("полноэкранные программы не определяются", "fullscreen")
		}
		if *s.Fullscreen {
			return refused{"game", "запущена игра или полноэкранная программа"}
		}
	}
	if r.MaxCPUTemp > 0 {
		if s.CPUTemp == nil {
			return unknown("температура процессора неизвестна", "cpuTemp")
		}
		if *s.CPUTemp >= float64(r.MaxCPUTemp) {
			return refused{"hot", fmt.Sprintf("процессор нагрет до %.0f °C", *s.CPUTemp)}
		}
	}
	if r.MaxGPUTemp > 0 {
		if s.GPUTemp == nil {
			return unknown("температура видеокарты неизвестна", "gpuTemp")
		}
		if *s.GPUTemp >= float64(r.MaxGPUTemp) {
			return refused{"hot", fmt.Sprintf("видеокарта нагрета до %.0f °C", *s.GPUTemp)}
		}
	}
	if r.Charging {
		if s.Charging == nil {
			return unknown("зарядка не определяется", "charging")
		}
		if !*s.Charging {
			return refused{"battery", "работает от батареи"}
		}
	}
	if r.WiFi {
		if s.WiFi == nil {
			return unknown("тип сети не определяется", "wifi")
		}
		if !*s.WiFi {
			return refused{"network", "нет Wi-Fi"}
		}
	}
	return refused{}
}

// taskRest applies the rules of a device. After a hot or busy spell it waits a
// little before new tasks, so that they do not start and stop all the time.
// Called with q locked.
func (q *queue) taskRest(n Node, now time.Time) refused {
	r := q.Agents[n.Name].Rules
	if r == nil {
		return refused{}
	}
	why := r.rest(n.Senses, now)
	switch why.Code {
	case "hot", "game", "active":
		if q.restUntil == nil {
			q.restUntil = map[string]restNote{}
		}
		q.restUntil[n.Name] = restNote{now.Add(time.Minute), why}
	case "":
		if x, ok := q.restUntil[n.Name]; ok {
			if now.Before(x.until) {
				return x.why
			}
			delete(q.restUntil, n.Name)
		}
	}
	return why
}

type restNote struct {
	until time.Time
	why   refused
}

// interrupt returns the tasks of a device to the queue when its rules say
// that they must stop. It is not a failure of the tasks. Called with q locked.
func (q *queue) interrupt(session string, why refused, now time.Time) bool {
	list := q.leased(session)
	if len(list) == 0 {
		return false
	}
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	for _, i := range list {
		j := &db.Jobs[i]
		l := q.leases[j.ID]
		j.Tries = append(slices.Clone(j.Tries), attempt{Worker: q.nodes[session].Name, Started: l.Started.Unix(), Finished: now.Unix(), Kind: "agent", Error: "остановлено правилами устройства: " + why.Text})
		j.trimTries()
	}
	if err := q.save(db); err != nil {
		q.logErr(err)
		return false
	}
	for _, i := range list {
		delete(q.leases, q.Jobs[i].ID)
	}
	q.notify()
	return true
}

/* Agent: sensing */

var senseState struct {
	sync.Mutex
	last senses
	at   time.Time
	busy bool
}

// readSenses returns recent readings and refreshes them in the background.
func readSenses() *senses {
	senseState.Lock()
	defer senseState.Unlock()
	if !senseState.busy && time.Since(senseState.at) > 5*time.Second {
		senseState.busy = true
		go func() {
			s := senses{Unknown: map[string]string{}}
			s.sense()
			if cards := gpuUse.read(); len(cards) > 0 {
				hottest := 0.0
				for _, c := range cards {
					if c.Temp != nil {
						hottest = max(hottest, float64(*c.Temp))
					}
				}
				if hottest > 0 {
					s.GPUTemp = &hottest
				}
			}
			if s.GPUTemp == nil {
				s.Unknown["gpuTemp"] = "видеокарта не сообщает температуру"
			}
			senseState.Lock()
			defer senseState.Unlock()
			senseState.last, senseState.at, senseState.busy = s, time.Now(), false
		}()
	}
	if senseState.at.IsZero() {
		return nil
	}
	s := senseState.last
	return &s
}

// phoneState is written by the Android app, which alone may ask the system.
func (s *senses) phoneState() {
	b, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "device.json"))
	var x struct {
		Charging, WiFi *bool
		Temp           float64
		At             int64
	}
	if err != nil || json.Unmarshal(b, &x) != nil || time.Now().Unix()-x.At > 600 {
		s.Unknown["charging"], s.Unknown["wifi"] = "приложение Орбиты не обновлено или остановлено", "приложение Орбиты не обновлено или остановлено"
		return
	}
	s.Charging, s.WiFi = x.Charging, x.WiFi
}

// thermalZones reads the hottest sensor of the processor on Linux.
func thermalZones(root string) (float64, bool) {
	best, found := 0.0, false
	read := func(file string) {
		b, err := os.ReadFile(file)
		if err != nil {
			return
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		if err != nil {
			return
		}
		if v /= 1000; v > 0 && v < 150 {
			best, found = max(best, v), true
		}
	}
	cpu := regexp.MustCompile(`(?i)x86_pkg_temp|cpu|coretemp|k10temp|zenpower|soc|acpitz`)
	zones, _ := filepath.Glob(filepath.Join(root, "class/thermal/thermal_zone*"))
	for _, z := range zones {
		if t, _ := os.ReadFile(filepath.Join(z, "type")); cpu.Match(t) {
			read(filepath.Join(z, "temp"))
		}
	}
	mons, _ := filepath.Glob(filepath.Join(root, "class/hwmon/hwmon*"))
	for _, m := range mons {
		if n, _ := os.ReadFile(filepath.Join(m, "name")); cpu.Match(n) {
			inputs, _ := filepath.Glob(filepath.Join(m, "temp*_input"))
			for _, f := range inputs {
				read(f)
			}
		}
	}
	return best, found
}

/* Speed test */

// benchResult is a short measurement; numbers compare devices with each
// other and mean nothing by themselves.
type benchResult struct {
	At int64
	// CPU1 and CPUAll are MiB/s of SHA-256 on one core and on all offered.
	CPU1, CPUAll float64
	Memory       float64 `json:",omitempty"` // MiB/s of copying
	DiskWrite    float64 `json:",omitempty"` // MiB/s
	DiskRead     float64 `json:",omitempty"`
	Seconds      float64
}

const benchTime = 700 * time.Millisecond

func runBench(cpus int, dir string) benchResult {
	start := time.Now()
	round := func(f float64) float64 { return math.Round(f*10) / 10 }
	hash := func(workers int) float64 {
		var wg sync.WaitGroup
		done := make([]int, workers)
		began := time.Now()
		for i := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				buf := make([]byte, 1<<16)
				for time.Since(began) < benchTime {
					sum := sha256.Sum256(buf)
					copy(buf, sum[:])
					done[i]++
				}
			}()
		}
		wg.Wait()
		n := 0
		for _, d := range done {
			n += d
		}
		return float64(n) / 16 / time.Since(began).Seconds()
	}
	b := benchResult{At: start.Unix(), CPU1: round(hash(1)), CPUAll: round(hash(max(1, cpus)))}
	src, dst := make([]byte, 32<<20), make([]byte, 32<<20)
	n, began := 0, time.Now()
	for time.Since(began) < benchTime/2 {
		copy(dst, src)
		n += 32
	}
	b.Memory = round(float64(n) / time.Since(began).Seconds())
	if free, _ := freeDiskMiB(dir); free > 1024 {
		file := filepath.Join(dir, "bench.tmp")
		defer os.Remove(file)
		if f, err := os.Create(file); err == nil {
			began, n = time.Now(), 0
			for n < 256 && time.Since(began) < time.Second {
				for i := range 4 << 20 {
					src[i] = byte(i*7 + n)
				}
				if _, err := f.Write(src[:4<<20]); err != nil {
					break
				}
				n += 4
			}
			f.Sync()
			b.DiskWrite = round(float64(n) / time.Since(began).Seconds())
			f.Seek(0, 0)
			began = time.Now()
			total := 0
			for {
				k, err := f.Read(dst[:4<<20])
				total += k
				if err != nil {
					break
				}
			}
			b.DiskRead = round(float64(total) / (1 << 20) / max(0.001, time.Since(began).Seconds()))
			f.Close()
		}
	}
	b.Seconds = round(time.Since(start).Seconds())
	return b
}

/* Choosing a device */

// speedOf compares devices for a task: 1 is the usual one. The history of
// the same work counts more than the test. Called with q locked.
func (q *queue) speedOf(j Job, n Node) float64 {
	if s := q.pace[paceKey{workKey(j.Task), n.Name}]; s.n >= 2 {
		return s.speed
	}
	b, ok := q.Benches[n.Name]
	if !ok || b.CPU1 <= 0 || q.benchMean <= 0 {
		return 1
	}
	return b.CPU1 / q.benchMean
}

type paceKey struct{ work, device string }

// paceNote is how fast a device does some work next to the others.
type paceNote struct {
	n     int
	speed float64
}

// learnPace compares devices by the runs of the last days, now and then.
// Called with q locked.
func (q *queue) learnPace(now time.Time) {
	if now.Sub(q.pacedAt) < 30*time.Second {
		return
	}
	q.pacedAt = now
	sum, count := 0.0, 0
	for _, b := range q.Benches {
		if b.CPU1 > 0 {
			sum += b.CPU1
			count++
		}
	}
	if q.benchMean = 0; count > 0 {
		q.benchMean = sum / float64(count)
	}
	type acc struct {
		n  int
		ms float64
	}
	per := map[paceKey]*acc{}
	all := map[string]*acc{}
	for i := max(0, len(q.Jobs)-20000); i < len(q.Jobs); i++ {
		j := &q.Jobs[i]
		if j.Plan != nil || j.State != "done" || j.DurationMS < 100 || j.Worker == "" || j.Finished < now.Unix()-14*86400 {
			continue
		}
		w := workKey(j.Task)
		k := paceKey{w, j.Worker}
		if per[k] == nil {
			per[k] = &acc{}
		}
		if all[w] == nil {
			all[w] = &acc{}
		}
		ms := float64(j.DurationMS)
		per[k].n++
		per[k].ms += ms
		all[w].n++
		all[w].ms += ms
	}
	q.pace = map[paceKey]paceNote{}
	for k, a := range per {
		mean := all[k.work].ms / float64(all[k.work].n)
		q.pace[k] = paceNote{a.n, mean / (a.ms / float64(a.n))}
	}
}

// workKey names the same kind of work: the program, not its input.
func workKey(t Task) string {
	switch t.Kind {
	case "program", "wasm":
		return t.Kind + ":" + t.Module + ":" + t.Command
	case "image":
		return "image:" + t.Image + ":" + strings.Join(t.Args, " ")
	case "local":
		return "local:" + t.Profile
	}
	return t.Kind
}

// fasterIdle finds a device much faster than n that could start the task
// right now; it is about to ask for work. Called with q locked.
func (q *queue) fasterIdle(j Job, session string, now time.Time) string {
	if now.Unix()-j.Created >= 4 || len(q.nodes) < 2 {
		return ""
	}
	mine := q.speedOf(j, q.nodes[session].Node)
	for id, p := range q.nodes {
		if id == session || now.Sub(p.Seen) > 10*time.Second || q.speedOf(j, p.Node) < mine*1.3 || !q.eligible(j, p.Node) || q.taskRest(p.Node, now).Code != "" {
			continue
		}
		if room := q.roomOf(id); room.occupied(j).Code == "" {
			return p.Name
		}
	}
	return ""
}

// whyHere explains the choice of a device in one line. Called with q locked.
func (q *queue) whyHere(j Job, n Node) string {
	var out []string
	if j.Target != "" {
		return "устройство выбрано в задаче"
	}
	fit := 0
	for _, p := range q.nodes {
		if q.eligible(j, p.Node) {
			fit++
		}
	}
	if fit == 1 {
		out = append(out, "единственное подходящее устройство в сети")
	} else {
		out = append(out, fmt.Sprintf("подходящих устройств — %d", fit))
	}
	if j.Blob != "" && slices.Contains(q.Blobs[j.Blob].Holders, n.Name) {
		out = append(out, "данные уже размещены на нём")
	}
	if s := q.speedOf(j, n); s >= 1.15 || s <= 0.87 {
		how := "по тесту производительности"
		if q.pace[paceKey{workKey(j.Task), n.Name}].n >= 2 {
			how = "по предыдущим запускам"
		}
		word := "быстрее"
		if s < 1 {
			word, s = "медленнее", 1/s
		}
		out = append(out, fmt.Sprintf("%s среднего в %.1f раза %s", word, s, how))
	}
	if len(j.Avoid) > 0 {
		out = append(out, "предыдущая попытка выполнялась на другом устройстве")
	}
	if j.Priority != 0 {
		out = append(out, fmt.Sprintf("приоритет %+d", j.Priority))
	}
	return strings.Join(out, "; ")
}

var _ = runtime.GOOS
