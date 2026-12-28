package main

// Placement. One set of rules decides where a task may run: the scheduler
// follows it, and the panel asks for it before a task is submitted. A device
// either never fits (refusal) or is only busy now (occupied).

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"
)

// refused says why a device does not take a task; the zero value means it
// does. Code is stable for programs, Text is for people.
type refused struct{ Code, Text string }

func gibText(mib int) string {
	if mib >= 1024 {
		return fmt.Sprintf("%.4g ГиБ", float64(mib)/1024)
	}
	return fmt.Sprintf("%d МиБ", mib)
}

// refusal is the reason n could never run j as the device is set up now,
// whatever it is busy with. Called with q locked.
func (q *queue) refusal(j Job, n Node) refused {
	if len(j.Variants) > 0 {
		_, no := q.fit(j, n)
		return no
	}
	no := func(code, text string) refused { return refused{code, text} }
	switch {
	case j.Target != "" && j.Target != n.Name:
		return no("target", "выбрано другое устройство")
	case q.Paused[n.Name]:
		return no("paused", "назначение задач приостановлено")
	case j.Shared && !q.Shared[n.Name]:
		return no("shared", "закрыто для пользователей")
	case j.OS != "" && j.OS != n.OS:
		return no("os", "требуется другая ОС: "+j.OS)
	case j.Engine != "" && !slices.Contains(n.Engines, engineMark(j.Engine)):
		return no("agent", "агент не выполняет сценарии в WebAssembly")
	case j.Engine != "" && n.OS == "browser" && (len(j.Attach) > 0 || j.Entry != "" || j.Module == ""):
		return no("browser", "агент в браузере не получает файлы программы")
	case j.fresh() && n.Level < freshLevel:
		return no("agent", "агент устарел, требуется обновление")
	case (j.Kind == "program" || j.Kind == "build" || j.Kind == "image") && !n.Code:
		return no("code", "собственный код запрещён")
	case j.Kind == "image" && !slices.Contains(n.Builders, "image"):
		return no("docker", "нет доступа к Docker")
	case j.Kind == "local" && !slices.Contains(n.Profiles, j.Profile):
		return no("profile", "программа «"+j.Profile+"» не установлена")
	case !q.cryptOK(j, n):
		return no("crypt", "диск не зашифрован")
	case !q.hasLabels(j, n):
		return no("labels", "отсутствуют требуемые метки")
	case j.Stream != nil && !n.InputStream, j.Blob != "" && !n.ReadsBlobs, j.InputFrom != "" && !n.ReadsBlobs,
		n.Level < attachLevel && (len(j.Attach) > 0 || len(j.Packages) > 0 || j.PerFile || j.Timeout > 86400):
		return no("agent", "агент устарел, требуется обновление")
	case j.needsNew() && n.Level < 13:
		return no("agent", "агент устарел, требуется обновление")
	case n.Level < streamLevel && j.Slice != nil, n.Level < streamLevel && slices.ContainsFunc(j.Attach, func(a Attachment) bool { return a.Stream }):
		return no("agent", "агент устарел, требуется обновление")
	case j.Plugin != nil && j.Kind == "image" && n.Level < sandboxLevel:
		return no("agent", "агент устарел: контейнеры плагинов требуют обновления")
	case j.ParamFile != "" && n.Level < paramFileLevel:
		return no("agent", "агент устарел: файл параметров требует обновления")
	case j.Plugin != nil && j.Kind == "program" && !q.Agents[n.Name].Trusted:
		return no("trust", "не отмечено доверенным, а программа плагина выполняется без изоляции")
	case len(j.Secrets) > 0 && !q.Agents[n.Name].Trusted:
		return no("trust", "не отмечено доверенным, а задаче нужны секреты")
	case lacksTool(j, n) != "":
		return no("tools", lacksTool(j, n))
	case len(j.Mounts) > 0 && !n.CanMount && slices.ContainsFunc(j.Mounts, func(m MountSpec) bool { return m.Mode == "mount" }):
		why := n.NoMount
		if why == "" {
			why = "агент не поддерживает требуемую функцию"
		}
		return no("mount", "папки хранилища не подключаются: "+why)
	case j.Kind == "fetch" && (!n.Storage || q.Agents[n.Name].Drain):
		return no("storage", "не хранит файлы")
	case j.GPU && n.GPU == "":
		return no("gpu", "нет доступной видеокарты")
	case j.GPU && !slices.ContainsFunc(n.cards(), func(c gpuCard) bool { return j.takesVendor(c.vendor()) }):
		return no("gpu-vendor", "нужна видеокарта "+j.vendorText()+", на устройстве "+n.GPU)
	case j.GPU && j.Kind == "image" && !slices.ContainsFunc(n.cards(), func(c gpuCard) bool { return j.takesVendor(c.vendor()) && !c.NoDocker }):
		return no("gpu-docker", "эту видеокарту нельзя передать контейнеру: в Docker Desktop доступны только карты NVIDIA")
	case j.GPU && !q.videoFits(j, n):
		if j.GPUMiB == 0 {
			if j.GPUModel != "" || j.GPUIndex != "" || j.GPUCount > 1 {
				return no("gpu-cards", "нет подходящих видеокарт: "+cardNeed(j))
			}
			return no("gpu-limit", "видеопамять ограничена, карта целиком не выделяется")
		}
		if j.GPUMiB <= q.videoMiB(j, n) || j.GPUModel != "" || j.GPUIndex != "" {
			return no("gpu-cards", "нет подходящих видеокарт: "+cardNeed(j))
		}
		return no("gpu-memory", "видеопамяти всего "+gibText(q.videoMiB(j, n)))
	case !j.Resources.fits(n.Resources):
		return no("resources", fmt.Sprintf("всего %d CPU и %s памяти", n.CPU, gibText(n.MiB)))
	case j.DiskMiB > n.DiskMiB:
		return no("disk", "предоставлено "+gibText(n.DiskMiB)+" диска")
	}
	if need := q.filesNeed(j, n); need > n.FreeDiskMiB {
		return no("disk-files", "для файлов задачи нужно "+gibText(need)+" на диске, свободно "+gibText(n.FreeDiskMiB))
	}
	return refused{}
}

// filesNeed is the free disk a device must have for the attached files it
// does not keep yet, 0 when it has them all. Older agents do not tell which
// they keep. Called with q locked.
func (q *queue) filesNeed(j Job, n Node) int {
	if !n.TellsFiles {
		return 0
	}
	size, some := int64(0), false
	add := func(list []Attachment) {
		for _, a := range list {
			if (!a.Stream || j.Kind == "image") && !slices.Contains(n.KeptFiles, a.File) {
				size, some = size+a.Size, true
			}
		}
	}
	add(j.Attach)
	if j.Parent != "" {
		if i := q.position(j.Parent); i >= 0 {
			add(q.Jobs[i].Attach)
		}
	}
	if !some {
		return 0
	}
	return int(size>>20) + attachReserve
}

func cardNeed(j Job) string {
	s := fmt.Sprintf("нужно карт: %d", max(1, j.GPUCount))
	if len(j.GPUVendors) > 0 && j.GPUVendors[0] != anyVendor {
		s += ", " + j.vendorText()
	}
	if j.GPUModel != "" {
		s += ", модель " + j.GPUModel
	}
	if j.GPUIndex != "" {
		s += ", карта " + clipName(j.GPUIndex, 45)
	}
	if j.GPUMiB > 0 {
		s += ", по " + gibText(j.GPUMiB)
	}
	return s
}

// deviceRoom is what a device can still take.
type deviceRoom struct {
	free     Resources
	disk     int // of the offered budget
	measured int // on the volume now
	gpu      gpuRoom
	slots    int
}

// roomOf counts the free resources of a device with everything reserved by
// tasks and project copies, the way poll does. Called with q locked.
func (q *queue) roomOf(session string) deviceRoom {
	p := q.nodes[session]
	held := q.reserved(session)
	r := deviceRoom{free: Resources{p.CPU - held.CPU, p.MiB - held.MiB}, disk: p.DiskMiB - q.reservedDisk(session), measured: p.FreeDiskMiB,
		gpu: newGPURoom(p.Node, q.Agents[p.Name].GPUMiB), slots: q.taskSlots(p.Name)}
	for _, i := range q.leased(session) {
		j := q.Jobs[i]
		r.free.CPU -= j.CPU
		r.free.MiB -= j.MiB
		j.GPUCards = q.leases[j.ID].Cards
		r.gpu.take(j, false)
		r.slots--
	}
	return r
}

// occupied is what the device lacks right now for a task it could run.
func (r *deviceRoom) occupied(j Job) refused {
	switch {
	case r.slots <= 0:
		return refused{"slots", "достигнуто число одновременных задач"}
	case j.CPU > r.free.CPU:
		return refused{"cpu", fmt.Sprintf("свободно %d CPU", max(0, r.free.CPU))}
	case j.MiB > r.free.MiB:
		return refused{"memory", "свободно " + gibText(max(0, r.free.MiB)) + " памяти"}
	case !r.gpu.fits(j):
		return refused{"gpu-busy", "видеокарта занята"}
	case j.DiskMiB > 0 && (j.DiskMiB > r.disk || j.DiskMiB > r.measured):
		return refused{"disk-busy", "свободно " + gibText(max(0, min(r.disk, r.measured))) + " диска"}
	}
	return refused{}
}

func (r *deviceRoom) take(j Job) {
	r.free.CPU -= j.CPU
	r.free.MiB -= j.MiB
	r.disk -= j.DiskMiB
	r.measured -= j.DiskMiB
	r.gpu.take(j, true)
	r.slots--
}

// emptyRoom is the device with no tasks on it.
func (q *queue) emptyRoom(n Node) deviceRoom {
	gpu := newGPURoom(n, q.Agents[n.Name].GPUMiB)
	for i := range gpu.cards {
		gpu.cards[i].measured = gpu.cards[i].MiB
	}
	return deviceRoom{free: n.Resources, disk: n.DiskMiB, measured: math.MaxInt32, gpu: gpu, slots: q.taskSlots(n.Name)}
}

/* The plan shown before a task is submitted */

type planError struct {
	Field, Text string
	Line        int `json:",omitempty"`
}

type devicePlan struct {
	Name string
	// Now runs would start at once, Max is how many fit on a free device.
	Now, Max int
	Code     string `json:",omitempty"`
	Reason   string `json:",omitempty"`
}

// taskPlan is what will happen with a task: ready, busy (it waits for
// devices), waiting (for other tasks), none (nothing fits) or invalid.
type taskPlan struct {
	State    string
	Text     string
	Errors   []planError `json:",omitempty"`
	Warnings []string    `json:",omitempty"`
	// Unknown lists what only a real run can show.
	Unknown []string `json:",omitempty"`
	Runs    int
	// Parallel is how many runs the task itself allows at once, Start how
	// many start now.
	Parallel, Start int
	Devices         []devicePlan
	Kind            string    `json:",omitempty"`
	Each            Resources `json:",omitzero"`
	EachDiskMiB     int       `json:",omitempty"`
	Merge           string    `json:",omitempty"`
	QueueFree       int
	Next            []int64     `json:",omitempty"`
	Stages          []stagePlan `json:",omitempty"`
	Estimate        *estimate   `json:",omitempty"`
}

func planFailure(err error) taskPlan {
	p := taskPlan{State: "invalid", Text: err.Error(), Errors: []planError{{Text: err.Error()}}, Devices: []devicePlan{}}
	var at fieldError
	if errors.As(err, &at) {
		p.Errors[0].Field = at.Field
	}
	return p
}

// planRequest checks a submission the way submit does and explains where its
// runs would go. Nothing changes. Called with q locked.
func (q *queue) planRequest(who *Tenant, a request, err error, now time.Time) taskPlan {
	var made []Job
	a.dry, a.collect = true, &made
	var next []int64
	if err == nil {
		_, _, err = q.submitOnce(a, who, now)
	}
	if err == nil && a.Cron != "" {
		next, err = nextRuns(a.Cron, a.Zone, now, 5)
	}
	if err != nil {
		if !isBad(err) {
			return planFailure(bad("Не удалось проверить задачу"))
		}
		return planFailure(err)
	}
	p := q.explainJobs(made, now)
	p.Next = next
	return p
}

// explainJobs places new tasks on the devices, as far as Main can know.
// Called with q locked.
func (q *queue) explainJobs(made []Job, now time.Time) taskPlan {
	p := taskPlan{Devices: []devicePlan{}, QueueFree: limits().Queue - len(q.index().pending), Text: "Задача готова к запуску"}
	var runs []Job
	var root *Job
	for i := range made {
		if made[i].Plan != nil {
			root = &made[i]
			p.Merge = root.Plan.Merge
		} else {
			runs = append(runs, made[i])
		}
	}
	if len(runs) == 0 {
		return p
	}
	sample := runs[0]
	p.Runs, p.Parallel, p.Kind, p.Each, p.EachDiskMiB = len(runs), len(runs), sample.Kind, sample.Resources, sample.DiskMiB
	if sample.SeriesMax > 0 {
		p.Parallel = min(p.Parallel, sample.SeriesMax)
	}
	if root != nil {
		p.Parallel = min(p.Runs, root.CPU/max(1, root.Plan.PartCPU), root.MiB/max(1, root.Plan.PartMiB))
		sample.Attach = append(slices.Clone(root.Attach), sample.Attach...)
	}
	// Tasks of users stay within what is left of their pool.
	pool := math.MaxInt32
	if sample.Owner != "" {
		pool = 0
		if b := q.taskBudgets(now)[sample.Owner]; b != nil && b.hours > 0 {
			pool = min(b.cpu/max(1, sample.CPU), b.mib/max(1, sample.MiB))
			if sample.DiskMiB > 0 {
				pool = min(pool, b.disk/sample.DiskMiB)
			}
		}
		if pool < p.Runs {
			p.Warnings = append(p.Warnings, fmt.Sprintf("Лимит учётной записи сейчас допускает одновременных запусков: %d", max(0, pool)))
		}
	}
	left := min(p.Parallel, max(0, pool))
	fits := 0
	for session, n := range q.nodes {
		d := devicePlan{Name: n.Name}
		if no := q.refusal(sample, n.Node); no.Code != "" {
			d.Code, d.Reason = no.Code, no.Text
		} else {
			for empty := q.emptyRoom(n.Node); empty.occupied(sample).Code == ""; d.Max++ {
				empty.take(sample)
			}
			room := q.roomOf(session)
			why := room.occupied(sample)
			if r := q.taskRest(n.Node, now); r.Code != "" {
				why, room.slots = r, 0
			}
			for ; room.occupied(sample).Code == ""; d.Now++ {
				room.take(sample)
			}
			if d.Max == 0 { // e.g. project copies never leave
				d.Code, d.Reason = "resources", "недостаточно ресурсов"
			} else if d.Now == 0 {
				d.Code, d.Reason = why.Code, why.Text
			}
			fits += d.Max
		}
		p.Devices = append(p.Devices, d)
	}
	sort.Slice(p.Devices, func(i, j int) bool {
		a, b := p.Devices[i], p.Devices[j]
		if a.Now != b.Now {
			return a.Now > b.Now
		}
		if a.Max != b.Max {
			return a.Max > b.Max
		}
		return a.Name < b.Name
	})
	for _, d := range p.Devices {
		n := min(d.Now, left)
		p.Start += n
		left -= n
	}
	stuck := q.placeKinds(&p, runs, root, min(p.Parallel, max(0, pool)), now)
	deps := q.depsState(sample)
	switch {
	case deps == "failed":
		p.State, p.Text = "none", "Задача не запустится: "+q.brokenDep(sample)
		p.Errors = []planError{{Field: "After", Text: p.Text}}
	case len(q.nodes) == 0:
		p.State, p.Text = "none", "Устройства не подключены. Задача останется в очереди."
	case fits == 0:
		p.State, p.Text = "none", "Подходящие устройства отсутствуют. Задача останется в очереди."
	case stuck != "":
		p.State, p.Text = "none", stuck
	case root != nil && root.Plan.Mesh && fits < p.Runs:
		p.State, p.Text = "none", fmt.Sprintf("Запуски, обменивающиеся данными, должны работать одновременно: нужно %d, помещается %d.", p.Runs, fits)
	case deps == "wait":
		p.State, p.Text = "waiting", "Задача начнётся после завершения выбранных задач."
	case p.Start == 0 && pool <= 0:
		p.State, p.Text = "busy", "Исчерпан лимит учётной записи. Задача начнётся после освобождения ресурсов."
	case p.Start == 0:
		p.State, p.Text = "busy", "Подходящие устройства заняты. Задача останется в очереди."
	default:
		p.State = "ready"
	}
	q.estimate(&p, sample.Task)
	switch sample.Kind {
	case "program", "image", "local", "wasm":
		p.Unknown = append(p.Unknown, "Main не выполняет программу при проверке: ошибки кода и время работы покажет пробный запуск.")
	}
	if sample.Kind == "image" {
		p.Unknown = append(p.Unknown, "Наличие образа в реестре и время его загрузки станут известны на устройстве.")
	}
	if len(sample.Mounts) > 0 {
		can := false
		for _, n := range q.nodes {
			can = can || n.CanMount && q.refusal(sample, n.Node).Code == ""
		}
		if !can {
			p.Warnings = append(p.Warnings, "Подходящие устройства не поддерживают подключение папок хранилища: файлы загрузятся до запуска, а изменённые отправятся после него.")
		}
	}
	if len(sample.Packages) > 0 {
		p.Unknown = append(p.Unknown, "Библиотеки Python устанавливаются на устройстве при первом запуске.")
	}
	return p
}

// placeKinds looks at every kind of parts when they differ: how many start
// now on all devices together, and which could never run. Called with q
// locked.
func (q *queue) placeKinds(p *taskPlan, runs []Job, root *Job, left int, now time.Time) string {
	type kind struct {
		sample Job
		n      int
	}
	var kinds []*kind
	by := map[string]*kind{}
	for _, r := range runs {
		key := needsKey(r.Task)
		if by[key] == nil {
			by[key] = &kind{sample: r}
			if root != nil {
				by[key].sample.Attach = append(slices.Clone(root.Attach), r.Attach...)
			}
			kinds = append(kinds, by[key])
		}
		by[key].n++
	}
	if len(kinds) < 2 || len(q.nodes) == 0 {
		return ""
	}
	rooms := map[string]*deviceRoom{}
	for session, n := range q.nodes {
		if q.taskRest(n.Node, now).Code == "" {
			room := q.roomOf(session)
			rooms[session] = &room
		}
	}
	p.Start = 0
	stuck := 0
	why := ""
	for _, k := range kinds {
		if no := q.nobodyRuns(k.sample); no != "" {
			if stuck += k.n; why == "" {
				why = "часть " + k.sample.partID() + ": " + no
			}
			continue
		}
		for session, room := range rooms {
			if q.refusal(k.sample, q.nodes[session].Node).Code != "" {
				continue
			}
			for ; k.n > 0 && left > 0 && room.occupied(k.sample).Code == ""; k.n-- {
				room.take(k.sample)
				p.Start++
				left--
			}
		}
	}
	if stuck == 0 {
		return ""
	}
	text := fmt.Sprintf("Для частей (%d из %d) нет подходящих устройств: %s", stuck, len(runs), why)
	p.Warnings = append(p.Warnings, text)
	return text + ". Они останутся в очереди."
}

// explain finds the first wrong parameter of a task.
func (t Task) explain() error {
	switch {
	case t.CPU < 1 || t.CPU > 4096:
		return badAt("CPU", "CPU — от 1 до 4096")
	case t.MiB < 128 || t.MiB > 1<<30:
		return badAt("MiB", "Память — от 128 МиБ")
	case len(t.Name) > 160:
		return badAt("Name", "Название слишком длинное")
	case t.Timeout < 0 || t.Timeout > maxTimeout:
		return badAt("Timeout", "Некорректное ограничение времени")
	case !validPackages(t.Packages, t.Editor) && (t.Editor == "js" || t.Editor == "ts"):
		return badAt("Packages", "Библиотеки JavaScript указываются как в npm: lodash или sharp@^0.33")
	case !validPackages(t.Packages, t.Editor):
		return badAt("Packages", "Библиотеки Python указываются как в pip: numpy или pandas==2.2.*")
	case t.Retries < 0 || t.Retries > maxCount:
		return badAt("Retries", "Число повторов не может быть отрицательным")
	case t.Priority < -maxPriority || t.Priority > maxPriority:
		return badAt("Priority", "Приоритет от -10 до 10")
	case t.DiskMiB < 0 || t.DiskMiB > 1<<30:
		return badAt("DiskMiB", "Некорректный объём диска")
	case t.GPUMiB < 0 || t.GPUMiB > 1<<21 || t.GPUMiB > 0 && !t.GPU:
		return badAt("GPUMiB", "Некорректный объём видеопамяти")
	case t.Kind == "image" && !imageRef.MatchString(t.Image):
		return badAt("Image", "Укажите образ в формате имя:тег, например python:3.13-slim")
	case t.Kind == "local" && !safeName.MatchString(t.Profile):
		return badAt("Profile", "Выберите программу на устройстве")
	case t.Kind == "grep" && t.Pattern == "":
		return badAt("Pattern", "Введите искомый текст")
	case t.Kind == "pi":
		return badAt("Steps", "Шагов — от числа CPU до 10 000 000 000")
	}
	return bad("Проверьте параметры задачи")
}

// whyWaits explains a task of the queue with the rules the scheduler follows.
// Called with q locked.
func (q *queue) whyWaits(j Job, now time.Time) taskPlan {
	list := []Job{j}
	if j.Plan != nil {
		for _, p := range byGroup(q.Jobs)[j.ID] {
			if p.State == "pending" && q.leases[p.ID].Owner == "" {
				list = append(list, p)
			}
		}
	}
	p := q.explainJobs(list, now)
	p.Unknown = nil
	first := list[len(list)-1]
	switch {
	case j.State != "pending":
		p.State, p.Text = j.State, ""
	case j.Held:
		p.State, p.Text = "held", "Выдача новых запусков приостановлена."
	case p.State == "waiting", p.State == "none":
	case q.missingSecret(j) != "":
		p.State, p.Text = "none", "Секрет для переменной "+q.missingSecret(j)+" отозван или недоступен."
	case first.NotBefore > now.Unix():
		p.State, p.Text = "delayed", "Следующая попытка начнётся "+time.Unix(first.NotBefore, 0).Format("02.01")+" в "+time.Unix(first.NotBefore, 0).Format("15:04:05")+"."
	case first.SeriesMax > 0 && q.seriesBusy()[first.Series] >= first.SeriesMax:
		p.State, p.Text = "series", fmt.Sprintf("В серии одновременно выполняется не больше задач: %d.", first.SeriesMax)
	case p.State == "ready":
		p.Text = "Задача ожидает обращения устройства к Main."
	}
	return p
}
