package main

import (
	"errors"
	"strings"
)

// stagesOf reads the stages of a run. Its description never changes, and a
// page asks about its runs every second, so the last ones are kept. Called
// with q locked.
func (q *queue) stagesOf(c *ChainRun) []Stage {
	if list, ok := q.chainStages[c.ID]; ok {
		return list
	}
	_, spec, err := q.chainSpec(c)
	if err != nil {
		return nil
	}
	if q.chainStages == nil || len(q.chainStages) >= 200 {
		q.chainStages = map[string][]Stage{}
	}
	q.chainStages[c.ID] = spec.Stages
	return spec.Stages
}

var errNotYet = errors.New("not known yet")

// chainProgress is the share of a run that is over: stages count by their
// weight, and those skipped, or sure to be, do not count at all. live is how
// far the running ones are. Called with q locked.
func (q *queue) chainProgress(c *ChainRun, live map[string]float64) float64 {
	stages := q.stagesOf(c)
	byID := map[string]Stage{}
	for _, s := range stages {
		byID[s.ID] = s
	}
	look := q.chainLook(c)
	known := map[string]bool{}
	var skipped func(id string) bool
	skipped = func(id string) bool {
		if v, ok := known[id]; ok {
			return v
		}
		known[id] = false
		r := c.stage(id)
		if r == nil {
			return false
		}
		if r.State != "waiting" {
			known[id] = r.State == "skipped"
			return known[id]
		}
		s := byID[id]
		none := len(s.After) > 0 // of the stages before it leads here
		for _, a := range s.After {
			from, branch := afterStage(a)
			p := c.stage(from)
			if !skipped(from) && !(p != nil && p.over() && branch != "" && p.Branch != branch) {
				none = false
			}
		}
		if s.When == "" {
			known[id] = none
			return none
		}
		env := exprEnv{calls: exprCalls(), look: func(expr string) (any, error) {
			steps := strings.Split(expr, ".")
			if steps[0] == "cluster" {
				return nil, errNotYet
			}
			if len(steps) > 1 && steps[0] == "stages" {
				if p := c.stage(steps[1]); p != nil && !p.over() && !skipped(steps[1]) {
					return nil, errNotYet
				}
			}
			return look(expr)
		}}
		env.calls["success"] = func([]any) (any, error) { return !none, nil }
		env.calls["failure"] = func([]any) (any, error) { return nil, errNotYet }
		env.calls["always"] = func([]any) (any, error) { return true, nil }
		v, err := evalExpr(s.When, env)
		known[id] = err == nil && !truth(v)
		return known[id]
	}
	done, all := 0.0, 0.0
	for i := range c.Stages {
		x := &c.Stages[i]
		if skipped(x.ID) {
			continue
		}
		w := byID[x.ID].Weight
		if w == 0 {
			w = 1
		}
		all += w
		if x.over() {
			done += w
		} else {
			done += w * min(1, max(0, live[x.ID]))
		}
	}
	if all == 0 {
		return 0
	}
	return done / all
}
