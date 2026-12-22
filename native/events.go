package main

// The live state of the panel. A viewer gets the whole state once and then
// only what changed: with thousands of tasks and files the whole takes
// megabytes, while most seconds change a few numbers.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"
)

// panelView is the last state sent to panels of one viewer, in pieces that
// are compared and sent separately. It is never changed after it is built.
type panelView struct {
	// sections by name, without the tasks and the list of files.
	sections map[string]json.RawMessage
	files    json.RawMessage // Storage.Files, nil without storage
	jobs     map[string]json.RawMessage
	order    []string // IDs of jobs
	changed  chan struct{}
	at       time.Time
	cost     time.Duration
}

func newPanelView(state map[string]any) (*panelView, error) {
	v := &panelView{sections: map[string]json.RawMessage{}, jobs: map[string]json.RawMessage{}}
	for name, part := range state {
		var err error
		switch x := part.(type) {
		case []summary:
			for i := range x {
				if v.jobs[x[i].ID], err = json.Marshal(&x[i]); err != nil {
					return nil, err
				}
				v.order = append(v.order, x[i].ID)
			}
			continue
		case map[string]any:
			if name == "Storage" {
				if v.files, err = json.Marshal(x["Files"]); err != nil {
					return nil, err
				}
				x = maps.Clone(x)
				delete(x, "Files")
				part = x
			}
		}
		if v.sections[name], err = json.Marshal(part); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (v *panelView) jobList(ids []string) []json.RawMessage {
	out := make([]json.RawMessage, len(ids))
	for i, id := range ids {
		out[i] = v.jobs[id]
	}
	return out
}

// whole is the state as one object, the same as /status returns.
func (v *panelView) whole() ([]byte, error) {
	out := make(map[string]any, len(v.sections)+1)
	for name, part := range v.sections {
		out[name] = part
	}
	out["Jobs"] = v.jobList(v.order)
	if v.files != nil {
		storage := map[string]json.RawMessage{}
		if err := json.Unmarshal(v.sections["Storage"], &storage); err != nil {
			return nil, err
		}
		storage["Files"] = v.files
		out["Storage"] = storage
	}
	return json.Marshal(out)
}

// panelDelta turns the state a viewer has into the next one.
type panelDelta struct {
	Set  map[string]json.RawMessage `json:",omitempty"`
	Gone []string                   `json:",omitempty"`
	// Files replace Storage.Files, which Set leaves out.
	Files json.RawMessage `json:",omitempty"`
	// Jobs replace those with the same IDs, new ones go to the end. AllJobs
	// replace the list.
	Jobs     []json.RawMessage  `json:",omitempty"`
	JobsGone []string           `json:",omitempty"`
	AllJobs  *[]json.RawMessage `json:",omitempty"`
}

func (v *panelView) since(old *panelView) panelDelta {
	var d panelDelta
	if v == old {
		return d
	}
	d.Set = map[string]json.RawMessage{}
	for name, part := range v.sections {
		if was, ok := old.sections[name]; !ok || !bytes.Equal(was, part) {
			d.Set[name] = part
		}
	}
	for name := range old.sections {
		if _, ok := v.sections[name]; !ok {
			d.Gone = append(d.Gone, name)
		}
	}
	if !bytes.Equal(v.files, old.files) {
		d.Files = v.files
	}
	var kept, added, changed []string
	for _, id := range old.order {
		if _, ok := v.jobs[id]; ok {
			kept = append(kept, id)
		} else {
			d.JobsGone = append(d.JobsGone, id)
		}
	}
	for _, id := range v.order {
		if was, ok := old.jobs[id]; !ok {
			added = append(added, id)
		} else if !bytes.Equal(was, v.jobs[id]) {
			changed = append(changed, id)
		}
	}
	if !slices.Equal(append(kept, added...), v.order) {
		all := v.jobList(v.order)
		d.AllJobs, d.JobsGone = &all, nil
		return d
	}
	d.Jobs = v.jobList(append(changed, added...))
	return d
}

// snapshot returns the state for a viewer, nil when the account is gone.
// Panels opened by the same viewer share it, so ten open tabs cost as much
// as one.
func (q *queue) snapshot(user string) *panelView {
	q.Lock()
	now := time.Now()
	q.expire(now)
	q.deadlines(now)
	if v := q.views[user]; v != nil && v.changed == q.changed && now.Sub(v.at) < 1500*time.Millisecond {
		q.Unlock()
		return v
	}
	var state map[string]any
	if user == "" {
		state = q.status().(map[string]any)
	} else if t := q.boss(user); t != nil {
		state = q.bossStatus(t)
	} else if t := q.tenant(user); t != nil {
		state = q.tenantStatus(t)
	}
	changed := q.changed
	q.Unlock()
	if state == nil {
		return nil
	}
	v, err := newPanelView(state)
	if err != nil {
		return nil
	}
	v.changed, v.at, v.cost = changed, now, time.Since(now)
	q.Lock()
	if q.views == nil {
		q.views = map[string]*panelView{}
	}
	q.views[user] = v
	q.Unlock()
	return v
}

// events streams the state as server-sent events: with ?delta=1 whole once
// and then as panelDelta, else whole every time. Fetch with the
// Authorization header. It works through Caddy without buffering.
func (q *queue) events(w http.ResponseWriter, r *http.Request, user string) {
	rc := http.NewResponseController(w)
	rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	deltas := r.URL.Query().Get("delta") == "1"
	var sent *panelView
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		v := q.snapshot(user)
		if v == nil {
			return // the account was deleted
		}
		var b []byte
		var err error
		if deltas && sent != nil {
			b, err = json.Marshal(map[string]any{"Delta": v.since(sent)})
		} else {
			b, err = v.whole()
		}
		if err != nil {
			return
		}
		sent = v
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-v.changed:
			// Coalesce bursts, e.g. many parts finishing at once.
			select {
			case <-r.Context().Done():
				return
			case <-time.After(max(250*time.Millisecond, min(10*v.cost, 5*time.Second))):
			}
		case <-tick.C:
		}
	}
}
