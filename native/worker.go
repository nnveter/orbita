package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"time"
)

// Midpoint rule for the integral of 4/(1+x*x) over [0,1].
func integrate(ctx context.Context, t Task) float64 {
	partial := make(chan float64, t.CPU)
	for index := 0; index < t.CPU; index++ {
		go func(k int64) {
			lowGoroutine()
			n := t.Steps
			sum := 0.0
			for i, end := k*n/int64(t.CPU), (k+1)*n/int64(t.CPU); i < end; i++ {
				if i%65536 == 0 && ctx.Err() != nil {
					break
				}
				x := (float64(i) + 0.5) / float64(n)
				sum += 4 / (1 + x*x)
			}
			partial <- sum
		}(int64(index))
	}
	total := 0.0
	for range t.CPU {
		total += <-partial
	}
	return total / float64(t.Steps)
}

var gpuUse gpuMeter

type computation struct {
	stop   context.CancelFunc
	result chan Result
	cards  []int
}

// check rejects an assignment this agent cannot run. The agent reports an
// error for it instead of exiting, so a newer Main cannot crash older agents.
func check(j Job, node Node, free Resources, seen map[string]bool) error {
	switch {
	case j.ID == "" || seen[j.ID]:
		return errors.New("повторное назначение задачи")
	case !j.Task.valid():
		return fmt.Errorf("агент %s не поддерживает задачи типа %q; требуется обновление агента", version, j.Kind)
	case j.GPU && node.GPU == "":
		return errors.New("на устройстве отсутствует GPU")
	case !j.Resources.fits(free):
		return errors.New("назначение превышает свободные ресурсы агента")
	}
	return nil
}

func run(a *agent) {
	base, secret, wait := a.base, a.key, a.wait
	log.Printf("%s: offering %d CPU / %d MiB / %d GiB disk to %s", a.node.Name, a.node.CPU, a.node.MiB, a.node.DiskMiB>>10, base)
	active := map[string]computation{}
	results := map[string]Result{}
	// wake interrupts an idle long poll as soon as a task finishes.
	wake := make(chan struct{}, 1)
	poller := &http.Client{Timeout: wait + 15*time.Second, CheckRedirect: client.CheckRedirect}
	var last time.Time
	connected := false
	for {
		for id, c := range active {
			select {
			case r := <-c.result:
				results[id] = r
				c.stop()
				delete(active, id)
			default:
			}
		}
		// Settings changed in the panel apply here, between polls; an idle
		// agent also updates itself here when Main has a newer one.
		a.refresh()
		a.maybeUpdate(len(active) == 0 && len(results) == 0)
		node, programs := a.node, a.programs
		node.PeerReceived = peerReceived.Load()
		node.RelayReceived = relayReceived.Load()
		node.PeerForwarded = peerForwarded.Load()
		node.MeshBytes = meshCarried.Load()
		node.UsedCPU, node.UsedMiB = usage()
		if s := a.gate.report(); s.Host != "" {
			node.Edge = &s
		}
		node.FreeDiskMiB, _ = freeDiskMiB(workRoot)
		node.TellsFiles, node.KeptFiles = true, keptFiles()
		if node.GPUFound != "" {
			refreshCards(&node, gpuUse.read())
		}
		toolbox.look(30 * time.Minute)
		node.Tools, node.ToolsAt = toolbox.report()
		node.ToolNotes = toolbox.noted()
		if node.Code {
			node.Managers = readyManagers()
		}
		node.Senses = readSenses()
		if a.benchDue && len(active) == 0 {
			a.benchDue = false
			b := runBench(node.CPU, workDir("tmp"))
			log.Printf("speed test: %.0f MiB/s on one core, %.0f on all, disk %.0f/%.0f MiB/s", b.CPU1, b.CPUAll, b.DiskWrite, b.DiskRead)
			a.node.Bench, node.Bench = &b, &b
		}
		cards := map[string][]int{}
		for id, c := range active {
			if len(c.cards) > 0 {
				cards[id] = c.cards
			}
		}
		ids := make([]string, 0, len(active))
		for id := range active {
			ids = append(ids, id)
		}
		// Results of many short tasks may not fit into one request; those that
		// wait for the next one still count as this device's work.
		batch, rest := splitResults(results, 6<<20)
		ids = append(ids, rest...)
		slices.Sort(ids)
		ms := int(wait / time.Millisecond)
		if len(results) > 0 {
			ms = 0 // deliver results without waiting, and never abort such a poll
		}
		ctx, cancel := context.WithCancel(context.Background())
		stop := make(chan struct{})
		if ms > 0 {
			go func() {
				select {
				case <-wake:
					cancel()
				case <-stop:
				}
			}()
		}
		started := time.Now()
		var jobs []Job
		err := send(ctx, poller, base, "poll", secret, Poll{Node: node, Results: batch, Active: ids, Cards: cards, WaitMS: ms}, &jobs)
		interrupted := ctx.Err() != nil
		close(stop)
		cancel()
		if interrupted {
			continue // a task finished during the wait; report it now
		}
		if err != nil {
			log.Print(err)
			connected = false
			if err == unauthorized || time.Since(last) > leaseTTL {
				for _, c := range active {
					c.stop()
				}
				for _, c := range active {
					<-c.result
				}
				clear(active)
				clear(results)
			}
			if err == unauthorized {
				return
			}
			select {
			case <-wake:
			case <-time.After(3 * time.Second):
			}
			continue
		}
		if !connected {
			log.Print("connected")
			passTrial()
			connected = true
		}
		last = time.Now()
		for id := range batch {
			log.Print("finished ", id)
			delete(results, id)
		}
		wanted := map[string]bool{}
		free := node.Resources
		var fresh []Job
		for _, j := range jobs {
			_, waits := results[j.ID]
			if _, running := active[j.ID]; !running && !waits {
				if e := check(j, node, free, wanted); e != nil {
					log.Printf("rejecting %s: %v", j.ID, e)
					results[j.ID] = Result{Error: e.Error()}
					continue
				}
				fresh = append(fresh, j)
			}
			wanted[j.ID] = true
			free.CPU -= j.CPU
			free.MiB -= j.MiB
		}
		for id, c := range active {
			if !wanted[id] {
				log.Print("stopping ", id)
				c.stop()
				<-c.result
				delete(active, id)
			}
		}
		for _, j := range fresh {
			log.Printf("starting %s (%d CPU)", j.ID, j.CPU)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan Result, 1)
			active[j.ID] = computation{cancel, done, j.GPUCards}
			go func() {
				done <- execute(ctx, j, programs, base, secret, node)
				select {
				case wake <- struct{}{}:
				default:
				}
			}()
		}
		// Old Main versions answer at once. Keep at most one poll per second.
		if rest := time.Second - time.Since(started); rest > 0 && len(results) == 0 {
			select {
			case <-wake:
			case <-time.After(rest):
			}
		}
	}
}

// splitResults takes results up to a size, at least one, and names the rest.
func splitResults(all map[string]Result, limit int) (map[string]Result, []string) {
	batch, size := map[string]Result{}, 0
	var rest []string
	for _, id := range slices.Sorted(maps.Keys(all)) {
		b, _ := json.Marshal(all[id])
		if len(batch) > 0 && size+len(b) > limit {
			rest = append(rest, id)
			continue
		}
		batch[id] = all[id]
		size += len(b)
	}
	return batch, rest
}
