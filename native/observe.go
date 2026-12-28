package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strings"
	"time"
)

const maxAudit = 4 << 20

type auditEntry struct {
	Time                         int64
	Action, Target, Name, Detail string `json:",omitempty"`
	From                         string `json:",omitempty"`
	// By is the user who did it; empty for the owner of the admin key.
	By string `json:",omitempty"`
}

func (q *queue) auditPath() string { return q.file + ".audit.log" }

// remoteAddr is the visitor's address: the peer, or what a trusted proxy
// (proxies.go) reports in X-Forwarded-For. Proxies append to the header, so
// it is read from the end; what a visitor put there himself is not reached.
func remoteAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !trustedProxy(host) {
		return host
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		host = hop.Unmap().String()
		if !trustedProxy(host) {
			break
		}
	}
	return host
}

// record appends one administrator action to a rotating JSON-lines file.
func (q *queue) record(r *http.Request, action, target, name, detail string) {
	e := auditEntry{Time: time.Now().Unix(), Action: action, Target: target, Name: name, Detail: detail, From: remoteAddr(r), By: actorOf(r)}
	q.writeAudit(e)
}

func (q *queue) writeAudit(e auditEntry) {
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	q.auditMu.Lock()
	defer q.auditMu.Unlock()
	file := q.auditPath()
	if info, err := os.Stat(file); err == nil && info.Size() > maxAudit {
		os.Rename(file, file+".1")
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Print(err)
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

// deny logs rejected administrator keys, at most once per 10 seconds.
func (q *queue) deny(r *http.Request) {
	q.auditMu.Lock()
	skip := time.Since(q.denied) < 10*time.Second
	if !skip {
		q.denied = time.Now()
	}
	q.auditMu.Unlock()
	if !skip {
		q.record(r, "denied", r.URL.Path, "", "неверный ключ администратора")
	}
}

// readAudit returns up to n newest entries.
func (q *queue) readAudit(n int) []auditEntry {
	q.auditMu.Lock()
	f, err := os.Open(q.auditPath())
	q.auditMu.Unlock()
	out := []auditEntry{}
	if err != nil {
		return out
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, maxAudit+1<<20))
	lines := bytes.Split(bytes.TrimSpace(b), []byte("\n"))
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		var e auditEntry
		if json.Unmarshal(lines[i], &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

func label(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

// watchLock measures how long a request waits for the queue: a slow database
// or a long pass over it shows here first.
func (q *queue) watchLock() {
	var worst float64
	for n := 1; ; n++ {
		time.Sleep(time.Second)
		start := time.Now()
		q.Lock()
		worst = max(worst, time.Since(start).Seconds())
		q.stats.LockWait = max(q.stats.LockWait, worst)
		if n%60 == 0 {
			q.stats.LockWait, worst = worst, 0
		}
		q.Unlock()
	}
}

// metrics writes the Prometheus text format. Called with q locked.
func (q *queue) metrics(w io.Writer) {
	put := func(name, help, kind string, rows ...string) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
		for _, r := range rows {
			fmt.Fprintf(w, "%s%s\n", name, r)
		}
	}
	put("orbita_info", "Main version.", "gauge", fmt.Sprintf(`{version="%s"} 1`, version))
	put("orbita_start_time_seconds", "Main start time.", "gauge", fmt.Sprintf(" %d", q.started.Unix()))
	put("orbita_nodes_online", "Connected agents.", "gauge", fmt.Sprintf(" %d", len(q.nodes)))
	put("orbita_peer_repair_bytes_total", "Verified repair bytes received by agents outside Main.", "counter",
		fmt.Sprintf(`{route="direct"} %d`, q.stats.DirectBytes), fmt.Sprintf(`{route="relay"} %d`, q.stats.RelayBytes))
	put("orbita_storage_waiting_for_device", "Chunks waiting for another computer or bucket.", "gauge", fmt.Sprintf(" %d", len(q.repair.unplaced.pos)))
	put("orbita_storage_unavailable", "Referenced chunks with no reachable copy.", "gauge", fmt.Sprintf(" %d", len(q.repair.unavailable)))
	put("orbita_storage_queued", "Chunks in the current repair and cleanup queue.", "gauge", fmt.Sprintf(" %d", len(q.repair.queued)))
	var cpu, cpuUsed, mem, memUsed, paused, gpu, gpuUsed []string
	names := []string{}
	byName := map[string]presence{}
	for _, p := range q.nodes {
		names = append(names, p.Name)
		byName[p.Name] = p
	}
	sort.Strings(names)
	for _, name := range names {
		p := byName[name]
		l := fmt.Sprintf(`{node="%s"}`, label(name))
		cpu = append(cpu, fmt.Sprintf("%s %d", l, p.CPU))
		cpuUsed = append(cpuUsed, fmt.Sprintf("%s %g", l, p.UsedCPU))
		mem = append(mem, fmt.Sprintf("%s %d", l, p.MiB))
		memUsed = append(memUsed, fmt.Sprintf("%s %g", l, p.UsedMiB))
		if p.GPUFound != "" {
			gpu = append(gpu, fmt.Sprintf("%s %d", l, p.GPUMiB))
			gpuUsed = append(gpuUsed, fmt.Sprintf("%s %d", l, p.GPUUsedMiB))
		}
		v := 0
		if q.Paused[name] {
			v = 1
		}
		paused = append(paused, fmt.Sprintf("%s %d", l, v))
	}
	put("orbita_node_cpu", "CPUs offered by the agent.", "gauge", cpu...)
	put("orbita_node_cpu_used", "Measured CPU use of the agent.", "gauge", cpuUsed...)
	put("orbita_node_memory_mib", "Memory offered by the agent.", "gauge", mem...)
	put("orbita_node_memory_used_mib", "Measured memory of the agent.", "gauge", memUsed...)
	put("orbita_node_gpu_memory_mib", "Memory of the video card.", "gauge", gpu...)
	put("orbita_node_gpu_memory_used_mib", "Video memory in use.", "gauge", gpuUsed...)
	put("orbita_node_paused", "1 when new work is paused for the agent.", "gauge", paused...)
	states := map[string]int{"pending": 0, "running": 0, "done": 0, "failed": 0, "cancelled": 0}
	for at := range q.Jobs {
		j := &q.Jobs[at]
		s := j.State
		if _, ok := q.leases[j.ID]; ok && s == "pending" {
			s = "running"
		}
		states[s]++
	}
	var rows []string
	for _, s := range []string{"pending", "running", "done", "failed", "cancelled"} {
		rows = append(rows, fmt.Sprintf(`{state="%s"} %d`, s, states[s]))
	}
	put("orbita_jobs", "Queue entries including parts, by state.", "gauge", rows...)
	c := q.stats
	put("orbita_polls_total", "Agent polls.", "counter", fmt.Sprintf(" %d", c.Polls))
	put("orbita_results_total", "Accepted results.", "counter", fmt.Sprintf(" %d", c.Results))
	put("orbita_job_failures_total", "Tasks that failed after all attempts.", "counter", fmt.Sprintf(" %d", c.Failed))
	put("orbita_job_retries_total", "Failed attempts sent back to the queue.", "counter", fmt.Sprintf(" %d", c.Retried))
	put("orbita_job_timeouts_total", "Tasks stopped by Main after their timeout.", "counter", fmt.Sprintf(" %d", c.Timeouts))
	put("orbita_speculative_copies_total", "Copies of slow parts started on other devices.", "counter", fmt.Sprintf(" %d", c.Speculated))
	put("orbita_direct_results_total", "Files of results devices sent to a bucket themselves.", "counter", fmt.Sprintf(" %d", c.Direct))
	put("orbita_submissions_total", "Accepted submissions.", "counter", fmt.Sprintf(" %d", c.Submitted))
	put("orbita_queue_saves_total", "Queue snapshots written.", "counter", fmt.Sprintf(" %d", c.Saves))
	put("orbita_queue_save_seconds_total", "Time spent writing snapshots.", "counter", fmt.Sprintf(" %g", c.SaveSeconds))
	put("orbita_queue_save_max_seconds", "Longest write of a snapshot since the start.", "gauge", fmt.Sprintf(" %g", c.SaveMax))
	if q.pg != nil && q.pg.behind != nil {
		waiting, longest := q.pg.behind.load()
		put("orbita_database_waiting_changes", "Changes of the state on their way to PostgreSQL.", "gauge", fmt.Sprintf(" %d", waiting))
		put("orbita_database_write_max_seconds", "Longest write to PostgreSQL since the start.", "gauge", fmt.Sprintf(" %g", longest))
	}
	put("orbita_queue_lock_wait_seconds", "Longest wait for the queue in the last minute.", "gauge", fmt.Sprintf(" %g", c.LockWait))
	put("orbita_backup_last_success_timestamp_seconds", "When the last good copy of the state was made.", "gauge", fmt.Sprintf(" %d", q.backups.done))
	put("orbita_queue_bytes", "Size of the last snapshot.", "gauge", fmt.Sprintf(" %d", c.SavedBytes))
}
