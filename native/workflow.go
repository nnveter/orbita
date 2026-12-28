package main

// Workflow features of tasks: container images (OCI), environment
// variables, dependencies between tasks and CloudEvents notifications.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var imageRef = imagePattern

var errPrivateNotify = bad("Уведомления пользователей не отправляются на внутренние адреса")

// checkExtras validates environment, dependencies and notifications of a
// new task. user is the submitting user, nil for the administrator; for a
// user the caller refuses a privateURL to notify first, without the lock.
// Called with q locked.
func (q *queue) checkExtras(t *Task, user *Tenant) error {
	if len(t.Env) > 64 {
		return bad("Допускается не более 64 переменных окружения")
	}
	size := 0
	for k, v := range t.Env {
		size += len(k) + len(v)
		if !envName.MatchString(k) || strings.ContainsRune(v, 0) {
			return bad("Некорректная переменная окружения " + k)
		}
	}
	if size > 32<<10 {
		return bad("Объём переменных окружения превышает 32 КиБ")
	}
	if !validLabels(t.Labels) {
		return bad("Метки: до 16 меток из букв, цифр, точек, дефисов и подчёркиваний")
	}
	if t.InputFrom != "" {
		if !slices.Contains(t.After, t.InputFrom) {
			t.After = append(t.After, t.InputFrom)
		}
		if t.Dataset != "" || len(t.Input) > 0 {
			return bad("Вход из результата другой задачи нельзя сочетать с другими входными данными")
		}
	}
	if err := q.checkExtra(t, user); err != nil {
		return err
	}
	for _, id := range t.After {
		j, ok := q.find(id)
		if !ok || j.Parent != "" || user != nil && j.Owner != user.ID {
			return badAt("After", "Задача "+clip(id, 40)+", после которой нужно запустить новую, не найдена: она удалена или недоступна")
		}
	}
	if t.Notify != "" {
		u, err := url.Parse(t.Notify)
		if err != nil || u.Host == "" || len(t.Notify) > 1000 || u.Scheme != "https" && !(u.Scheme == "http" && (user == nil || localHost(u.Hostname()))) {
			return bad("Адрес уведомления: https://… (для администратора допускается http://)")
		}
	}
	return nil
}

// privateURL reports an address inside the network; the checks of an address
// that cannot be parsed are left to others. It asks DNS: never call it with
// q locked.
func privateURL(target string) bool {
	u, err := url.Parse(target)
	return err == nil && u.Hostname() != "" && privateHost(u.Hostname())
}

func insideIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
}

// privateHost reports names that resolve to addresses inside the network.
// It asks DNS: never call it with q locked.
func privateHost(h string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", h)
	if err != nil {
		return true
	}
	for _, ip := range ips {
		if insideIP(ip) {
			return true
		}
	}
	return false
}

// depsState is "done" when every task a task follows has finished well,
// "wait" while some still run, "failed" when one failed or was cancelled.
// Called with q locked.
func (q *queue) depsState(j Job) string {
	state := "done"
	for _, id := range j.After {
		d, ok := q.find(id)
		switch {
		case !ok || d.State == "failed" || d.State == "cancelled":
			return "failed"
		case d.State != "done":
			state = "wait"
		}
	}
	return state
}

// brokenDep names the dependency that keeps a task from ever starting.
// Called with q locked.
func (q *queue) brokenDep(j Job) string {
	for _, id := range j.After {
		d, ok := q.find(id)
		switch {
		case !ok:
			return "задача " + id + ", после которой она должна была выполняться, удалена"
		case d.State == "failed":
			return "задача «" + jobTitle(d) + "», после которой она должна была выполняться, завершилась с ошибкой"
		case d.State == "cancelled":
			return "задача «" + jobTitle(d) + "», после которой она должна была выполняться, отменена"
		}
	}
	return ""
}

func jobTitle(j Job) string {
	for _, s := range []string{j.Name, j.File, j.Image, j.Profile} {
		if s != "" {
			return s
		}
	}
	return j.ID
}

// failBrokenDeps ends tasks whose dependency failed. Called with q locked.
func (q *queue) failBrokenDeps(now time.Time) {
	var db *database
	for _, i := range q.index().pending {
		j := &q.Jobs[i]
		if len(j.After) == 0 || q.leases[j.ID].Owner != "" || q.depsState(*j) != "failed" {
			continue
		}
		if db == nil {
			c := q.edit()
			db = &c
		}
		x := db.touch(i)
		x.State, x.Finished = "failed", now.Unix()
		x.Error = "Не запущена: " + q.brokenDep(*j)
	}
	if db != nil {
		q.finishGroups(db, now)
		if err := q.save(*db); err != nil {
			log.Print(err)
		}
	}
}

// cloudEvent is a CloudEvents 1.0 notification in structured JSON mode.
type cloudEvent struct {
	SpecVersion     string    `json:"specversion"`
	Type            string    `json:"type"`
	Source          string    `json:"source"`
	ID              string    `json:"id"`
	Time            time.Time `json:"time"`
	Subject         string    `json:"subject"`
	DataContentType string    `json:"datacontenttype"`
	Data            any       `json:"data"`
}

var notifyClient = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// sendNotifications posts a CloudEvent for each finished task that asked
// for one, retrying three times. Called with q locked.
// outsideClient reaches only addresses outside the network. The address is
// checked when connecting: a name that led outside when it was saved may
// lead inside by now.
var outsideClient = &http.Client{Timeout: 15 * time.Second, CheckRedirect: notifyClient.CheckRedirect,
	Transport: &http.Transport{TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: time.Minute,
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			host, _, _ := net.SplitHostPort(address)
			if ip := net.ParseIP(host); ip == nil || insideIP(ip) {
				return errors.New("внутренний адрес недоступен для уведомлений пользователей")
			}
			return nil
		}}).DialContext}}

// notifier is the client for the notifications of a user, or of the owner of
// the cluster, who may name any address. Behind a proxy of the server the
// proxy connects, so there the check on saving has to do.
func notifier(owner, target string) *http.Client {
	if owner == "" {
		return notifyClient
	}
	if req, err := http.NewRequest("POST", target, nil); err == nil {
		if proxy, _ := http.ProxyFromEnvironment(req); proxy != nil {
			return notifyClient
		}
	}
	return outsideClient
}

func (q *queue) sendNotifications() {
	for i := range q.Jobs {
		j := &q.Jobs[i]
		if j.Notify == "" || j.Notified || j.Parent != "" || j.State == "pending" {
			continue
		}
		if q.telling[j.ID] {
			continue
		}
		if q.telling == nil {
			q.telling = map[string]bool{}
		}
		q.telling[j.ID] = true
		out := q.output(*j)
		if len(out) > 64<<10 {
			out = out[:64<<10]
		}
		ev := cloudEvent{SpecVersion: "1.0", Type: "org.orbita.task." + j.State, Source: "/orbita/tasks", ID: rand.Text(), Time: time.Now().UTC(),
			Subject: j.ID, DataContentType: "application/json",
			Data: map[string]any{"id": j.ID, "name": j.Name, "state": j.State, "error": j.Error, "durationMs": j.DurationMS, "output": strings.ToValidUTF8(out, "?")}}
		go func(id, target, owner string) {
			deliver(target, owner, ev)
			q.told(id)
		}(j.ID, j.Notify, j.Owner)
	}
}

// told marks a notification that was delivered or given up. Until then a
// restart of Main sends it again: twice is better than never.
func (q *queue) told(id string) {
	q.Lock()
	defer q.Unlock()
	if i := q.position(id); i >= 0 && q.Jobs[i].State != "pending" { // not started anew
		db := q.edit()
		db.touch(i).Notified = true
		if err := q.save(db); err != nil {
			log.Printf("notification for task %s: %v", id, err)
		}
	}
	delete(q.telling, id)
}

func deliver(target, owner string, ev cloudEvent) {
	body, _ := json.Marshal(ev)
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*attempt) * 10 * time.Second)
		}
		req, err := http.NewRequest("POST", target, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/cloudevents+json; charset=utf-8")
		resp, err := notifier(owner, target).Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 300 {
				return
			}
			err = errors.New(resp.Status)
		}
		log.Printf("notification for task %s: %v", ev.Subject, err)
	}
}

/* Agent: running a container image */

// runImage runs a task in a container: stdin and stdout are the task's,
// CPU and memory are enforced by Docker, files are mounted read-only.
func runImage(ctx context.Context, run *runner, j Job, stdin io.Reader, out, errs io.Writer, node Node, outDir, files string) error {
	dir, err := os.MkdirTemp(workDir("tmp"), "task-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	name := "orbita-task-" + strings.ToLower(j.ID)
	args := []string{"run", "--rm", "-i", "--name", name, "--label", "orbita.agent=" + node.Name,
		"--cpus", fmt.Sprint(j.CPU), "--memory", fmt.Sprintf("%dm", j.MiB), "--memory-swap", fmt.Sprintf("%dm", j.MiB), "--pids-limit", "4096", "--cpu-shares", "256", "--oom-score-adj", "500",
		"-e", fmt.Sprintf("CLUSTER_PART=%d", j.Index), "-e", "CLUSTER_TASK=" + j.root(), "-e", fmt.Sprintf("CLUSTER_CPU=%d", j.CPU), "-e", fmt.Sprintf("CLUSTER_MEMORY_MIB=%d", j.MiB)}
	args = append(args, boxCards(j, node)...)
	if j.Plugin == nil { // those of plugins are closed further
		args = append(args, boxRights()...)
	} else {
		box, done, err := boxPlugin(ctx, run, j, node)
		if err != nil {
			return err
		}
		defer done()
		args = append(args, box...)
	}
	if err := run.restore(ctx); err != nil {
		return err
	}
	args = append(args, "-v", run.dir+":"+controlInBox)
	for _, e := range run.env(controlInBox) {
		args = append(args, "-e", e)
	}
	// Values of secrets stay out of the command line of docker.
	secretEnv := cleanEnviron()
	for k, v := range j.SecretEnv {
		args = append(args, "-e", k)
		secretEnv = append(secretEnv, k+"="+v)
	}
	mounted, dropMounts, err := run.boxMounts(ctx)
	if err != nil {
		return err
	}
	args = append(args, mounted...)
	for _, e := range gpuEnv(j) {
		args = append(args, "-e", e)
	}
	for k, v := range j.Env {
		if k == "CLUSTER_MESH_URL" {
			v = strings.NewReplacer("//127.0.0.1", "//host.docker.internal", "//localhost", "//host.docker.internal").Replace(v)
		}
		args = append(args, "-e", k+"="+v)
	}
	if j.MeshToken != "" {
		args = append(args, "--add-host", "host.docker.internal:host-gateway")
	}
	for i, f := range j.Files {
		local := filepath.Join(dir, fmt.Sprintf("file%d", i))
		if f.URL != "" {
			if err := fetchTo(ctx, f.URL, local); err != nil {
				return fmt.Errorf("файл %s: %w", f.Path, err)
			}
		} else if err := os.WriteFile(local, []byte(f.Content), 0o644); err != nil {
			return err
		}
		args = append(args, "-v", local+":"+f.Path+":ro")
	}
	// Results: /output, and the folders of the paths a TES task names.
	mounts := map[string]string{}
	if outDir != "" {
		args = append(args, "-v", outDir+":"+outputInBox, "-e", "CLUSTER_OUTPUT="+outputInBox)
		for _, p := range j.OutPaths {
			d := path.Dir(p)
			if mounts[d] == "" && d != outputInBox {
				mounts[d] = filepath.Join(dir, fmt.Sprintf("mount%d", len(mounts)))
				os.MkdirAll(mounts[d], 0o777)
				args = append(args, "-v", mounts[d]+":"+d)
			}
		}
	}
	if files != "" {
		args = append(args, "-v", files+":"+filesInBox+":ro", "-e", "CLUSTER_FILES="+filesInBox)
		if j.PerFile {
			args = append(args, "-e", "CLUSTER_INPUT_FILE="+filesInBox+"/"+j.Input)
		}
	}
	if j.Workdir != "" {
		args = append(args, "-w", j.Workdir)
	}
	args = append(args, j.Image)
	command := slices.Clone(j.Args)
	if stdin, err = fillInput(command, stdin); err != nil {
		return err
	}
	args = append(args, command...)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = secretEnv
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, out, errs
	// Stopping the client leaves the container running; remove it.
	cmd.Cancel = func() error {
		exec.Command("docker", "rm", "-f", name).Run()
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 10 * time.Second
	stop := run.watch(containerUse(name), outDir)
	err = cmd.Run()
	stop()
	if e := dropMounts(err == nil); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return collectOutputs(mounts, j.OutPaths, outDir)
}

// containerUse reads the load of a container from docker stats. CPU time is
// added up from the samples.
func containerUse(name string) func() (float64, float64) {
	total, last := 0.0, time.Now()
	return func() (float64, float64) {
		f := strings.Split(output(5*time.Second, "docker", "stats", "--no-stream", "--format", "{{.CPUPerc}};{{.MemUsage}}", name), ";")
		now := time.Now()
		span := now.Sub(last).Seconds()
		last = now
		if len(f) != 2 {
			return total, 0
		}
		if p, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(f[0]), "%"), 64); err == nil {
			total += p / 100 * span
		}
		used, _, _ := strings.Cut(f[1], "/")
		return total, parseSize(used)
	}
}

// parseSize reads sizes of docker: 12.5MiB, 1.2GiB, 800KiB. In MiB.
func parseSize(s string) float64 {
	s = strings.TrimSpace(s)
	for unit, k := range map[string]float64{"KiB": 1.0 / 1024, "MiB": 1, "GiB": 1024, "TiB": 1 << 20} {
		if n, ok := strings.CutSuffix(s, unit); ok {
			v, _ := strconv.ParseFloat(strings.TrimSpace(n), 64)
			return v * k
		}
	}
	return 0
}

func fetchTo(ctx context.Context, src, dest string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", src, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New(resp.Status)
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(resp.Body, 4<<30))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

/* Labels: tasks run only on devices carrying all their labels */

var labelPattern = regexp.MustCompile(`^[\p{L}0-9._-]{1,32}$`)

func validLabels(ls []string) bool {
	if len(ls) > 16 {
		return false
	}
	for _, l := range ls {
		if !labelPattern.MatchString(l) {
			return false
		}
	}
	return true
}

// labelsOf joins labels from the agent's flag and from the panel.
// Called with q locked.
func (q *queue) labelsOf(n Node) []string {
	out := slices.Clone(n.Labels)
	for _, l := range q.Agents[n.Name].Labels {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func (q *queue) hasLabels(j Job, n Node) bool {
	if len(j.Labels) == 0 {
		return true
	}
	have := q.labelsOf(n)
	for _, l := range j.Labels {
		if !slices.Contains(have, l) {
			return false
		}
	}
	return true
}

/* Schedules: a task repeated by a cron expression */

// cronSpec is a parsed five-field cron expression: minute hour day month
// weekday, with *, lists, ranges and steps.
type cronSpec [5]map[int]bool

func parseCron(expr string) (cronSpec, error) {
	var c cronSpec
	f := strings.Fields(expr)
	if len(f) != 5 {
		return c, bad("Расписание: пять полей — минута, час, день, месяц, день недели, например «0 3 * * *»")
	}
	limits := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}}
	for i, field := range f {
		c[i] = map[int]bool{}
		for _, part := range strings.Split(field, ",") {
			step := 1
			if r, s, ok := strings.Cut(part, "/"); ok {
				n, err := strconv.Atoi(s)
				if err != nil || n < 1 {
					return c, bad("Некорректный шаг в расписании: " + part)
				}
				part, step = r, n
			}
			lo, hi := limits[i][0], limits[i][1]
			if part != "*" {
				a, b, isRange := strings.Cut(part, "-")
				x, err := strconv.Atoi(a)
				if err != nil {
					return c, bad("Некорректное значение в расписании: " + part)
				}
				lo, hi = x, x
				if isRange {
					if hi, err = strconv.Atoi(b); err != nil {
						return c, bad("Некорректный диапазон в расписании: " + part)
					}
				} else if step > 1 {
					hi = limits[i][1]
				}
			}
			if i == 4 && hi == 7 { // 7 is Sunday too
				if lo == 7 {
					lo = 0
				}
				hi = 6
				if lo != 0 {
					c[i][0] = true
				}
				if lo == 0 && part != "*" && !strings.Contains(part, "-") {
					hi = 0
				}
			}
			if lo < limits[i][0] || hi > limits[i][1] || lo > hi {
				return c, bad("Значение вне допустимого диапазона в расписании: " + part)
			}
			for v := lo; v <= hi; v += step {
				c[i][v] = true
			}
		}
	}
	return c, nil
}

// next returns the first minute after t that matches, in the zone of t.
func (c cronSpec) next(t time.Time) time.Time {
	t = t.Truncate(time.Minute).Add(time.Minute)
	for range 366 * 24 * 60 {
		if c[0][t.Minute()] && c[1][t.Hour()] && c[2][t.Day()] && c[3][int(t.Month())] && c[4][int(t.Weekday())] {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}
