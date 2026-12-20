package main

import (
	"context"
	"log"
	"time"
)

// Midpoint rule for the integral of 4/(1+x*x) over [0,1].
func integrate(ctx context.Context, t Task) float64 {
	partial := make(chan float64, t.CPU)
	for index := 0; index < t.CPU; index++ {
		go func(k int64) {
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

type computation struct {
	stop   context.CancelFunc
	result chan Result
}

func run(base, secret string, node Node, programs map[string]Program) {
	log.Printf("%s: offering %d CPU / %d MiB to %s", node.Name, node.CPU, node.MiB, base)
	active := map[string]computation{}
	results := map[string]Result{}
	var last time.Time
	connected := false
	for {
		for id, c := range active {
			select {
			case pi := <-c.result:
				results[id] = pi
				c.stop()
				delete(active, id)
			default:
			}
		}
		node.UsedCPU, node.UsedMiB = usage()
		var jobs []Job
		if err := call(base, "poll", secret, Poll{node, results}, &jobs); err != nil {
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
			time.Sleep(3 * time.Second)
			continue
		}
		if !connected {
			log.Print("connected")
			connected = true
		}
		last = time.Now()
		for id := range results {
			log.Print("finished ", id)
		}
		clear(results)
		wanted := map[string]bool{}
		free := node.Resources
		for _, j := range jobs {
			if j.GPU && node.GPU == "" || !j.Task.valid() || !j.Resources.fits(free) || wanted[j.ID] || j.ID == "" {
				log.Fatal("invalid assignment")
			}
			wanted[j.ID] = true
			free.CPU -= j.CPU
			free.MiB -= j.MiB
		}
		for id, c := range active {
			if !wanted[id] {
				c.stop()
				<-c.result
				delete(active, id)
			}
		}
		for _, j := range jobs {
			if _, ok := active[j.ID]; ok {
				continue
			}
			log.Printf("starting %s (%d CPU)", j.ID, j.CPU)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan Result, 1)
			active[j.ID] = computation{cancel, done}
			go func() { done <- execute(ctx, j, programs, base, secret, node) }()
		}
		time.Sleep(time.Second)
	}
}
