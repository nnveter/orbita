package main

// Schedules repeat tasks by cron expressions, and submissions that must not
// be made twice. A schedule keeps the whole series it repeats: tasks sent
// together and kept separate run together again.

import (
	"crypto/rand"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // zones work in containers without them
)

// stateTemplate marks tasks kept only as the pattern of a schedule: they
// never ran and are not shown.
const stateTemplate = "template"

// Schedule repeats tasks: they stay as the pattern of the runs.
type Schedule struct {
	ID, Job, Cron, Owner string
	Next, Created        int64
	Paused               bool   `json:",omitempty"`
	Last, Error          string `json:",omitempty"`
	Runs                 int    `json:",omitempty"`
	// Jobs is the whole series, when there is more than Job.
	Jobs []string `json:",omitempty"`
	scheduleOptions
	// Launch is a template or a description to start instead of tasks.
	Launch *Launch `json:",omitempty"`
	// Live are the tasks of the last run, Waiting: one more run is due once
	// they finish.
	Live    []string `json:",omitempty"`
	Waiting bool     `json:",omitempty"`
	Skipped int      `json:",omitempty"`
}

// scheduleOptions are the choices for a repetition.
type scheduleOptions struct {
	// Zone is an IANA time zone, empty for that of Main.
	Zone string `json:",omitempty"`
	// Overlap: what to do when the previous run still works: "" starts one
	// more, "skip", "queue" one, "replace" cancels the previous.
	Overlap string `json:",omitempty"`
	// Later: the first run waits for its time instead of starting now.
	Later bool `json:",omitempty"`
}

func (o scheduleOptions) check() error {
	if _, err := time.LoadLocation(o.Zone); err != nil {
		return badAt("Zone", "Неизвестный часовой пояс: "+o.Zone)
	}
	if !slices.Contains([]string{"", "skip", "queue", "replace"}, o.Overlap) {
		return badAt("Overlap", "Неизвестная политика пересечения запусков")
	}
	return nil
}

func (s Schedule) jobs() []string {
	if s.Launch != nil {
		return nil
	}
	if len(s.Jobs) > 0 {
		return s.Jobs
	}
	return []string{s.Job}
}

// nextRuns lists the coming starts, in the zone of the schedule.
func nextRuns(cron, zone string, now time.Time, n int) ([]int64, error) {
	c, err := parseCron(cron)
	if err != nil {
		return nil, badAt("Cron", err.Error())
	}
	loc := time.Local
	if zone != "" {
		if loc, err = time.LoadLocation(zone); err != nil {
			return nil, badAt("Zone", "Неизвестный часовой пояс: "+zone)
		}
	}
	var out []int64
	t := now.In(loc)
	for range n {
		if t = c.next(t); t.IsZero() {
			break
		}
		out = append(out, t.Unix())
	}
	if len(out) == 0 {
		return nil, badAt("Cron", "Расписание не содержит допустимых дат")
	}
	return out, nil
}

// newSchedule checks the choices and makes a schedule of the tasks. Called
// with q locked.
func (q *queue) newSchedule(cron string, o scheduleOptions, owner string, jobs []string, now time.Time) (Schedule, error) {
	if err := o.check(); err != nil {
		return Schedule{}, err
	}
	next, err := nextRuns(cron, o.Zone, now, 1)
	if err != nil {
		return Schedule{}, err
	}
	s := Schedule{ID: rand.Text(), Cron: strings.Join(strings.Fields(cron), " "), Owner: owner, Next: next[0], Created: now.Unix(), scheduleOptions: o}
	if len(jobs) > 0 {
		s.Job = jobs[0]
	}
	if len(jobs) > 1 {
		s.Jobs = jobs
	}
	return s, nil
}

/* Submissions */

// requestMark remembers the answer to a submission.
type requestMark struct {
	Key, Owner, Sum string
	Job             string
	Schedule        string `json:",omitempty"`
	At              int64
}

const requestKeep = 24 * time.Hour

var errOtherRequest = bad("Этот ключ запроса уже использован для другой задачи")

// keepMark saves a mark and drops the old ones. Called with q locked.
func (q *queue) keepMark(db *database, m requestMark, now time.Time) {
	db.Requests = []requestMark{}
	for _, old := range q.Requests {
		if now.Unix()-old.At <= int64(requestKeep.Seconds()) {
			db.Requests = append(db.Requests, old)
		}
	}
	if n := len(db.Requests); n > 2000 {
		db.Requests = db.Requests[n-2000:]
	}
	db.Requests = append(db.Requests, m)
}

// Submitted is the answer to a submission: the task, or the last one of a
// series, as before, and what else was made.
type Submitted struct {
	Job
	// SeriesJobs are all tasks of a series.
	SeriesJobs []string  `json:",omitempty"`
	Schedule   *Schedule `json:",omitempty"`
	// Repeated: this very submission was accepted earlier.
	Repeated bool `json:",omitempty"`
}

// submitOnce submits a task, together with its schedule if it asks for one,
// and answers a repeated request with the first result. Called with q locked.
func (q *queue) submitOnce(a request, who *Tenant, now time.Time) (out any, repeated bool, err error) {
	owner := ""
	if who != nil {
		owner = who.ID
	}
	sum := ""
	if a.RequestID != "" && !a.dry {
		if len(a.RequestID) > 100 {
			return nil, false, bad("Слишком длинный ключ запроса")
		}
		if sum = a.sum; sum == "" {
			b, _ := json.Marshal(a)
			sum = digest(b)
		}
		for _, m := range q.Requests {
			if m.Key != a.RequestID || m.Owner != owner || now.Unix()-m.At > int64(requestKeep.Seconds()) {
				continue
			}
			if m.Sum != sum {
				return nil, false, errOtherRequest
			}
			j, ok := q.find(m.Job)
			if !ok {
				return nil, false, bad("Задача этого запроса уже создана и удалена")
			}
			res := Submitted{Job: j, Repeated: true}
			if j.Series != "" {
				for _, r := range q.runsOf(j, true) {
					res.SeriesJobs = append(res.SeriesJobs, r.ID)
				}
			}
			for i := range q.Schedules {
				if q.Schedules[i].ID == m.Schedule {
					res.Schedule = &q.Schedules[i]
				}
			}
			return res, true, nil
		}
	}
	a.Cron = strings.TrimSpace(a.Cron)
	var sched *Schedule
	var tops []string
	a.extend = func(db *database, made []Job) error {
		for i := range made {
			if made[i].Parent == "" {
				tops = append(tops, made[i].ID)
			}
			if a.Cron != "" && a.Later {
				made[i].State = stateTemplate
			}
		}
		if a.Cron != "" {
			s, err := q.newSchedule(a.Cron, a.scheduleOptions, owner, tops, now)
			if err != nil {
				return err
			}
			if !a.Later {
				s.Live = tops
			}
			sched = &s
			db.Schedules = append(slices.Clone(q.Schedules), s)
		}
		if a.RequestID != "" {
			m := requestMark{Key: a.RequestID, Owner: owner, Sum: sum, Job: tops[len(tops)-1], At: now.Unix()}
			if sched != nil {
				m.Schedule = sched.ID
			}
			q.keepMark(db, m, now)
		}
		if a.also != nil {
			return a.also(db, tops)
		}
		return nil
	}
	v, err := q.submit(a, now)
	if err != nil {
		return nil, false, err
	}
	res := Submitted{Job: v.(Job), Schedule: sched}
	if res.Series != "" {
		res.SeriesJobs = tops
	}
	if sched != nil && a.Later {
		res.State = stateTemplate
	}
	return res, false, nil
}

/* Repeating */

// runsOf is a task, or with whole all tasks submitted together with it, in
// their order. Called with q locked.
func (q *queue) runsOf(j Job, whole bool) []Job {
	if !whole || j.Series == "" {
		return []Job{j}
	}
	var out []Job
	for at := range q.Jobs {
		x := &q.Jobs[at]
		if x.Series == j.Series && x.Parent == "" {
			out = append(out, *x)
		}
	}
	slices.SortStableFunc(out, func(a, b Job) int { return a.Variant - b.Variant })
	return out
}

// cloneRuns appends fresh copies of tasks and groups to db: all or none.
// Called with q locked.
func (q *queue) cloneRuns(db *database, runs []Job, now time.Time) ([]Job, error) {
	var groups map[string][]Job
	n := 0
	for _, j := range runs {
		// Whatever makes a copy, the plugin must still be open for it.
		if err := q.pluginRepeat(j); err != nil {
			return nil, err
		}
		n++
		if j.Plan != nil {
			if groups == nil {
				groups = byGroup(q.Jobs)
			}
			n += len(groups[j.ID])
		}
	}
	if err := q.roomFor(n); err != nil {
		return nil, err
	}
	series := ""
	if len(runs) > 1 {
		series = rand.Text()
	}
	var made []Job
	for _, j := range runs {
		var c Job
		if j.Plan != nil {
			c = q.cloneGroup(db, j, groups[j.ID], now, false)
		} else {
			c = Job{Task: j.Task, ID: rand.Text(), Created: now.Unix(), State: "pending", Series: series}
			if series != "" {
				c.Variant, c.SeriesMax = j.Variant, j.SeriesMax
			}
			// One variant alone is not what the description of the series says.
			if series != "" || j.Series == "" {
				c.Doc = j.Doc
			}
			db.Jobs = append(db.Jobs, c)
		}
		made = append(made, c)
	}
	return made, nil
}

// checkRuns applies the limits of a user to repeating tasks. Called with q
// locked.
func (q *queue) checkRuns(t *Tenant, runs []Job, now time.Time) error {
	for i, j := range runs {
		r := request{Task: j.Task, approved: j.Plugin != nil} // see pluginRepeat
		if j.Plan != nil {
			r.Mode, r.Plan = "distributed", *j.Plan
		} else if len(runs) > 1 {
			r.Mode = "parallel"
			r.Batch = make([]string, len(runs))
			if i > 0 && r.Kind == runs[0].Kind {
				continue // the first one stands for the series
			}
		}
		if err := q.checkTask(t, &r, now); err != nil {
			return err
		}
	}
	return nil
}

func (q *queue) finished(ids []string) bool {
	for _, id := range ids {
		if j, ok := q.find(id); ok && j.State == "pending" || strings.HasPrefix(id, "firing:") {
			return false
		}
		if c := q.chain(id); c != nil && c.State == "running" {
			return false
		}
	}
	return true
}

// startLater starts the template or description of a schedule. It works
// outside the lock, as it may need the network; the result is saved with the
// work itself.
func (q *queue) startLater(s Schedule, now time.Time) {
	run := func() error {
		q.Lock()
		l, err := q.launchOf(*s.Launch, s.Owner, map[string]any{"type": "schedule", "time": time.Unix(now.Unix(), 0).Format(time.RFC3339), "date": now.Format("2006-01-02")})
		q.Unlock()
		if err != nil {
			return err
		}
		l.origin = "schedule:" + s.ID
		_, err = q.begin(l, func(db *database, ids []string) error {
			db.Schedules = slices.Clone(q.Schedules)
			for i := range db.Schedules {
				if x := &db.Schedules[i]; x.ID == s.ID {
					x.Runs++
					x.Live, x.Last, x.Error = append(slices.DeleteFunc(slices.Clone(x.Live), func(id string) bool { return q.finished([]string{id}) || strings.HasPrefix(id, "firing:") }), ids...), ids[len(ids)-1], ""
				}
			}
			return nil
		})
		return err
	}
	if err := run(); err != nil {
		q.Lock()
		defer q.Unlock()
		db := q.database
		db.Schedules = slices.Clone(q.Schedules)
		for i := range db.Schedules {
			if x := &db.Schedules[i]; x.ID == s.ID {
				x.Error = clipName(err.Error(), 500)
				x.Live = slices.DeleteFunc(slices.Clone(x.Live), func(id string) bool { return strings.HasPrefix(id, "firing:") })
			}
		}
		q.logErr(q.save(db))
	}
}

// startSchedule makes one run of a schedule and returns its tasks. Called
// with q locked.
func (q *queue) startSchedule(s Schedule, now time.Time) ([]string, error) {
	t := q.tenant(s.Owner)
	if s.Owner != "" && (t == nil || t.Suspended) {
		return nil, bad("Учётная запись приостановлена")
	}
	if s.Launch != nil {
		go q.startLater(s, now)
		return []string{"firing:" + s.ID}, nil
	}
	var runs []Job
	for _, id := range s.jobs() {
		j, ok := q.find(id)
		if !ok {
			return nil, bad("Задача-образец удалена")
		}
		runs = append(runs, j)
	}
	if t != nil {
		c := *t
		if err := q.checkRuns(&c, runs, now); err != nil {
			return nil, err
		}
	}
	db := q.database
	db.Jobs = slices.Clone(q.Jobs)
	made, err := q.cloneRuns(&db, runs, now)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, j := range made {
		ids = append(ids, j.ID)
	}
	return ids, q.save(db)
}

// runSchedules repeats tasks whose time has come. Called with q locked.
func (q *queue) runSchedules(now time.Time) {
	for i := range q.Schedules {
		s := q.Schedules[i]
		due := !s.Paused && s.Next != 0 && s.Next <= now.Unix()
		if !due && !(s.Waiting && !s.Paused && q.finished(s.Live)) {
			continue
		}
		var err error
		if due {
			var next []int64
			if next, err = nextRuns(s.Cron, s.Zone, now, 1); err == nil {
				s.Next = next[0]
			} else {
				s.Next = 0
			}
		}
		start := err == nil
		if start && !q.finished(s.Live) {
			switch s.Overlap {
			case "skip":
				start = false
				s.Skipped++
			case "queue":
				if s.Waiting {
					s.Skipped++ // one run waits already
				}
				start, s.Waiting = false, true
			case "replace":
				for _, id := range s.Live {
					if c := q.chain(id); c != nil && c.State == "running" {
						if _, err := q.chainAction("chain-cancel", id, "", "", nil, now); err != nil {
							log.Print(err)
						}
					}
					if j, ok := q.find(id); ok && j.State == "pending" {
						if _, err := q.action(request{Action: "cancel", ID: id}, now); err != nil {
							log.Print(err)
						}
					}
				}
			}
		}
		if start {
			s.Waiting = false
			var ids []string
			if ids, err = q.startSchedule(s, now); err == nil {
				if s.Launch == nil {
					s.Runs++
					s.Last = ids[len(ids)-1]
				}
				s.Live = append(slices.DeleteFunc(slices.Clone(s.Live), func(id string) bool { return q.finished([]string{id}) }), ids...)
			}
		}
		s.Error = ""
		if err != nil {
			s.Error = err.Error()
			if !isBad(err) {
				s.Error = "Не удалось сохранить запуск"
				log.Print(err)
			}
		}
		db := q.database
		db.Schedules = slices.Clone(q.Schedules)
		db.Schedules[i] = s
		if err := q.save(db); err != nil {
			log.Print(err)
		}
	}
}

// scheduleAction creates, changes, pauses, resumes and removes schedules.
func (q *queue) scheduleAction(a request, user *Tenant, now time.Time) (any, error) {
	db := q.database
	db.Schedules = slices.Clone(q.Schedules)
	switch a.Action {
	case "schedule-preview":
		if err := a.scheduleOptions.check(); err != nil {
			return nil, err
		}
		next, err := nextRuns(a.Cron, a.Zone, now, 5)
		return map[string]any{"Next": next}, err
	case "schedule":
		j, ok := q.find(a.ID)
		if !ok || j.Parent != "" || user != nil && j.Owner != user.ID {
			return nil, bad("Задача не найдена")
		}
		var ids []string
		for _, r := range q.runsOf(j, a.WholeSeries) {
			ids = append(ids, r.ID)
		}
		s, err := q.newSchedule(a.Cron, a.scheduleOptions, j.Owner, ids, now)
		if err != nil {
			return nil, err
		}
		s.Live = ids
		db.Schedules = append(db.Schedules, s)
		return s, q.save(db)
	case "schedule-update", "schedule-run", "schedule-pause", "schedule-resume", "schedule-delete":
		i := slices.IndexFunc(db.Schedules, func(s Schedule) bool { return s.ID == a.ID && (user == nil || s.Owner == user.ID) })
		if i < 0 {
			return nil, bad("Расписание не найдено")
		}
		s := &db.Schedules[i]
		switch a.Action {
		case "schedule-delete":
			gone := *s
			db.Schedules = slices.Delete(db.Schedules, i, i+1)
			if err := q.save(db); err != nil {
				return nil, err
			}
			return true, q.dropTemplates(gone)
		case "schedule-pause":
			s.Paused, s.Waiting = true, false
		case "schedule-run":
			ids, err := q.startSchedule(*s, now)
			if err != nil {
				return nil, err
			}
			db = q.database
			db.Schedules = slices.Clone(q.Schedules)
			s = &db.Schedules[i]
			if s.Launch == nil {
				s.Runs++
				s.Last = ids[len(ids)-1]
			}
			s.Live = append(slices.Clone(s.Live), ids...)
		case "schedule-update":
			if err := a.scheduleOptions.check(); err != nil {
				return nil, err
			}
			next, err := nextRuns(a.Cron, a.Zone, now, 1)
			if err != nil {
				return nil, err
			}
			s.Cron, s.scheduleOptions, s.Next = strings.Join(strings.Fields(a.Cron), " "), a.scheduleOptions, next[0]
		default:
			next, err := nextRuns(s.Cron, s.Zone, now, 1)
			if err != nil {
				return nil, err
			}
			s.Paused, s.Next = false, next[0]
		}
		return true, q.save(db)
	}
	return nil, bad("Неизвестное действие")
}

// dropTemplates deletes tasks that existed only as the pattern of a schedule.
func (q *queue) dropTemplates(s Schedule) error {
	gone := map[string]bool{}
	for _, id := range s.jobs() {
		if j, ok := q.find(id); ok && j.State == stateTemplate && !q.scheduled(id) {
			gone[id] = true
		}
	}
	_, err := q.purgeSet(gone)
	return err
}

// scheduled reports whether a task is the pattern of a schedule.
func (q *queue) scheduled(id string) bool {
	return slices.ContainsFunc(q.Schedules, func(s Schedule) bool { return slices.Contains(s.jobs(), id) })
}

// neededRuns are finished tasks something still refers to: patterns of
// schedules with their dependencies, and dependencies of waiting tasks.
// Called with q locked.
func (q *queue) neededRuns() map[string]bool {
	need := map[string]bool{}
	after := func(j Job) {
		for _, id := range j.After {
			need[id] = true
		}
	}
	for _, s := range q.Schedules {
		for _, id := range s.jobs() {
			need[id] = true
			if j, ok := q.find(id); ok {
				after(j)
			}
		}
	}
	for _, i := range q.index().pending {
		after(q.Jobs[i])
	}
	q.chainJobs(need)
	return need
}

// removable explains why a finished task may not be deleted yet. Called with
// q locked.
func (q *queue) removable(id string) error {
	if q.scheduled(id) {
		return bad("Задача служит образцом расписания; сначала удалите расписание")
	}
	if q.neededRuns()[id] {
		return bad("Результат этой задачи нужен другой задаче или расписанию; сначала отмените их")
	}
	return nil
}
