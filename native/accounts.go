package main

// Accounts of invited users. A user may be given hosting, computation and
// storage in any combination. CPU, memory and disk form one pool: project copies reserve their
// guaranteed share, running tasks take the rest. Tasks of users run only on
// devices open to users and are scheduled within the pool, the number of
// queued tasks and the CPU-hours allowed per 24 hours.

import (
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	accessHosting = "hosting"
	accessCompute = "compute"
	accessStorage = "storage"
)

func (u Quota) can(section string) bool { return slices.Contains(u.Access, section) }

// migrateQuotas gives users created before computation was offered their
// former rights: hosting without a disk limit.
func migrateQuotas(db *database) {
	fix := func(u *Quota) {
		if u.Access == nil {
			u.Access, u.DiskMiB = []string{accessHosting}, Unlimited
		}
		// The storage used to come with computation.
		if u.can(accessCompute) && !u.can(accessStorage) && u.StorageMiB != 0 {
			u.Access = append(slices.Clone(u.Access), accessStorage)
		}
	}
	for i := range db.Tenants {
		fix(&db.Tenants[i].Quota)
	}
	for i := range db.Invites {
		fix(&db.Invites[i].Quota)
	}
}

// accountUsage is what a user takes now. The embedded quota holds hosting
// counts and the pool reserved by project copies.
type accountUsage struct {
	Quota
	// Taken by running tasks.
	TaskCPU, TaskMiB, TaskDiskMiB int
	Running                       int
	// ComputeHours are CPU-hours of tasks in the last 24 hours.
	ComputeHours float64
	// Pool: reserved by projects plus taken by tasks.
	PoolCPU, PoolMiB, PoolDiskMiB int
}

// computeUsage sums the tasks of every owner. Called with q locked.
func (q *queue) computeUsage(now time.Time) map[string]*accountUsage {
	day := now.Add(-24 * time.Hour).Unix()
	out := map[string]*accountUsage{}
	get := func(owner string) *accountUsage {
		u := out[owner]
		if u == nil {
			u = &accountUsage{}
			out[owner] = u
		}
		return u
	}
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if j.Owner == "" {
			continue
		}
		u := get(j.Owner)
		if j.Parent == "" && j.State == "pending" {
			u.Tasks++
		}
		if j.Plan != nil {
			continue // parts carry the resources
		}
		if l, ok := q.leases[j.ID]; ok && l.Owner != "" && j.State == "pending" {
			u.TaskCPU += j.CPU
			u.TaskMiB += j.MiB
			u.TaskDiskMiB += j.DiskMiB
			u.Running++
			u.ComputeHours += float64(j.CPU) * now.Sub(l.Started).Hours()
		} else if j.Finished > day {
			u.ComputeHours += float64(j.CPU) * float64(j.DurationMS) / 3.6e6
		}
	}
	return out
}

// account combines hosting and computation of one user. Called with q locked.
func (q *queue) account(t *Tenant, compute map[string]*accountUsage, now time.Time) accountUsage {
	u := accountUsage{}
	if c := compute[t.ID]; c != nil {
		u = *c
	}
	h := q.projectUsage(q.Projects, q.Services, q.Domains, t.ID)
	tasks := u.Tasks
	u.Quota = h
	u.Tasks = tasks
	u.BuildMinutes = q.buildMinutes(t.ID, now)
	u.CPUHours = int(math.Ceil(u.ComputeHours))
	u.PoolCPU, u.PoolMiB, u.PoolDiskMiB = h.CPU+u.TaskCPU, h.MiB+u.TaskMiB, h.DiskMiB+u.TaskDiskMiB
	u.StorageMiB = int((q.storageUsage(t.ID) + 1<<20 - 1) >> 20)
	u.ComputeHours = math.Round(u.ComputeHours*100) / 100
	return u
}

// budget is what a user's tasks may still take.
type budget struct {
	cpu, mib, disk int
	hours          float64
}

// taskBudgets returns the remaining pool of every user allowed to compute.
// A user without an entry may not start tasks. Called with q locked.
func (q *queue) taskBudgets(now time.Time) map[string]*budget {
	compute := q.computeUsage(now)
	out := map[string]*budget{}
	for i := range q.Tenants {
		t := &q.Tenants[i]
		if t.Suspended || !t.can(accessCompute) {
			continue
		}
		u := q.account(t, compute, now)
		left := func(limit, used int) int {
			if limit == Unlimited {
				return math.MaxInt32
			}
			return limit - used
		}
		b := &budget{cpu: left(t.CPU, u.PoolCPU), mib: left(t.MiB, u.PoolMiB), disk: left(t.DiskMiB, u.PoolDiskMiB), hours: math.Inf(1)}
		if t.CPUHours != Unlimited {
			b.hours = float64(t.CPUHours) - u.ComputeHours
		}
		out[t.ID] = b
	}
	return out
}

// checkTask applies a user's rights and limits to a new task and marks it
// as the user's. Called with q locked.
func (q *queue) checkTask(t *Tenant, a *request, now time.Time) error {
	if t.Suspended {
		return bad("Учётная запись приостановлена администратором")
	}
	if !t.can(accessCompute) {
		return bad("Распределённые вычисления не входят в доступ учётной записи")
	}
	a.Owner, a.Shared = t.ID, true
	a.Root, a.ArtifactDir, a.Deploy, a.BuildEnv = "", "", "", nil
	if a.Dataset != "" {
		if _, err := q.datasetFiles(a.Dataset, t.ID); err != nil {
			return err
		}
	}
	if len(a.Variants) > 0 && !t.Programs && !a.approved {
		return bad("Запуск собственных программ не разрешён для учётной записи. Доступны проверочный расчёт и программы, установленные на устройствах")
	}
	switch a.Kind {
	case "", "pi", "local", "grep":
	case "wasm", "program", "image":
		if !t.Programs && !a.approved {
			return bad("Запуск собственных программ не разрешён для учётной записи. Доступны проверочный расчёт и программы, установленные на устройствах")
		}
	default:
		return bad("Тип задачи недоступен для учётной записи")
	}
	if a.GPU && !t.GPU {
		return bad("Использование видеокарты не разрешено для учётной записи")
	}
	if a.Target != "" && !q.Shared[a.Target] {
		return bad("Устройство " + a.Target + " недоступно для задач пользователей")
	}
	limit := func(v, max int) bool { return max != Unlimited && v > max }
	// One run, or one part of a distributed task, must fit the pool.
	cpu, mib := a.CPU, a.MiB
	if a.Dataset != "" || a.Mode == "distributed" || a.Mode == "auto" && (len(a.Batch) > 1 || a.Kind == "pi" || a.Kind == "") {
		cpu, mib = max(1, a.PartCPU), a.PartMiB
		if mib == 0 {
			mib = min(256, a.MiB)
		}
	}
	if limit(cpu, t.CPU) || limit(mib, t.MiB) || limit(a.DiskMiB, t.DiskMiB) {
		return bad(fmt.Sprintf("Запуск превышает лимит учётной записи: требуется %d CPU, %d МиБ памяти и %d МиБ диска, доступно не более %s CPU, %s МиБ и %s МиБ",
			cpu, mib, a.DiskMiB, quotaText(t.CPU), quotaText(t.MiB), quotaText(t.DiskMiB)))
	}
	u := q.account(t, q.computeUsage(now), now)
	n := 1
	if a.Mode == "parallel" {
		n = len(a.Batch)
	}
	if limit(u.Tasks+n, t.Tasks) {
		return limitError(fmt.Sprintf("Достигнут лимит задач в очереди: %d из %s. Дождитесь завершения или отмените ненужные задачи", u.Tasks, quotaText(t.Tasks)))
	}
	if t.CPUHours != Unlimited && u.ComputeHours >= float64(t.CPUHours) {
		return limitError(fmt.Sprintf("Исчерпан лимит процессорного времени: %.1f из %d CPU-часов за последние 24 часа", u.ComputeHours, t.CPUHours))
	}
	return nil
}

// owns reports whether a top-level task belongs to the user.
func (q *queue) owns(t *Tenant, id string) bool {
	j, ok := q.find(id)
	return ok && j.Parent == "" && j.Owner == t.ID
}

// tenantStatus is the panel state a user may see: own tasks, devices open
// to users with only the user's work on them, own projects and limits.
// Called with q locked.
func (q *queue) tenantStatus(t *Tenant) map[string]any {
	now := time.Now()
	p := q.permsOf(t)
	need := statusNeed{hosting: p.may(permHostingView) || p.may(permUsersView), storage: p.may(permStorageFiles) || p.may(permStorageManage), chains: p.may(permTasksView)}
	if !p.may(permTasksView) {
		need.owner = &t.ID
	}
	full := q.statusFor(need)
	jobs := []summary{}
	mine := map[string]bool{}
	for _, s := range full["Jobs"].([]summary) {
		if s.Owner == t.ID {
			jobs = append(jobs, s)
			mine[s.ID] = true
		}
	}
	nodes := []*nodeStatus{}
	// Whoever may see all devices gets them whole in addStaffStatus.
	if t.can(accessCompute) && !q.permsOf(t).may(permDevicesView) {
		for _, n := range full["Nodes"].([]*nodeStatus) {
			if !q.Shared[n.Name] {
				continue
			}
			n.Tasks = slices.DeleteFunc(n.Tasks, func(x nodeTask) bool { return !mine[x.ID] })
			n.Capacity, n.CapacityDiskMiB, n.ConfigRev, n.Builders = Resources{}, 0, 0, nil
			nodes = append(nodes, n)
		}
	}
	var schedules []Schedule
	for _, s := range q.Schedules {
		if s.Owner == t.ID {
			schedules = append(schedules, s)
		}
	}
	out := map[string]any{"Nodes": nodes, "Jobs": jobs, "Keys": []string{}, "Version": full["Version"], "ProgramMiB": full["ProgramMiB"], "Now": full["Now"], "Since": full["Since"], "Schedules": schedules,
		"History": []loadPoint{}, "Account": tenantAccount{Name: t.Name, Quota: t.Quota, Usage: q.account(t, q.computeUsage(now), now), Suspended: t.Suspended}}
	if t.can(accessHosting) {
		out["Hosting"] = q.hostingView(t)
	}
	out["Chains"] = q.chainViews(&t.ID)
	out["Plugins"] = q.pluginLinks(t.ID)
	if t.can(accessStorage) {
		out["Storage"] = q.storageView(&t.ID)
	}
	q.addStaffStatus(t, out, full)
	return out
}

type tenantAccount struct {
	Name      string
	Quota     Quota
	Usage     accountUsage
	Suspended bool
}

// purgeOwned deletes the user's finished tasks.
func (q *queue) purgeOwned(owner string) (any, error) {
	finished, kept := map[string]bool{}, q.neededRuns()
	for at := range q.Jobs {
		j := &q.Jobs[at]
		if j.Parent == "" && j.State != "pending" && j.Owner == owner && !kept[j.ID] {
			finished[j.ID] = true
		}
	}
	return q.purgeSet(finished)
}
