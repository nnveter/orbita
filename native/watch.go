package main

// Messages about the cluster itself: failed tasks, devices that went away
// or came back, a full disk of Main, data without a reachable copy.

import (
	"fmt"
	"strings"
	"time"
)

const deviceAway = 2 * time.Minute

type deviceWatch struct {
	seen time.Time
	told bool
}

type watchState struct {
	devices  map[string]*deviceWatch
	diskLow  bool
	dataLost bool
}

func (q *queue) tellCluster(event, text string) {
	name := q.Settings.Name
	if name == "" {
		name = own("Орбита")
	}
	q.tell(Project{Name: name, Notify: q.Settings.Notify}, event, text, q.Settings.PublicURL)
}

// watchCluster runs every few seconds. Called with q locked.
func (q *queue) watchCluster(now time.Time) {
	if q.Settings.Notify == "" {
		q.watch = watchState{}
		return
	}
	w := &q.watch
	if w.devices == nil {
		w.devices = map[string]*deviceWatch{}
	}
	online := map[string]bool{}
	for _, p := range q.nodes {
		online[p.Name] = true
		d := w.devices[p.Name]
		if d == nil {
			d = &deviceWatch{}
			w.devices[p.Name] = d
		}
		if d.told {
			q.tellCluster("device-back", "устройство "+p.Name+" снова в сети")
		}
		d.seen, d.told = now, false
	}
	for name, d := range w.devices {
		if online[name] || d.told {
			continue
		}
		if q.Keys[name] == "" && q.joinedBy(name) < 0 && !q.sharedKey {
			delete(w.devices, name) // its key was revoked on purpose
			continue
		}
		if now.Sub(d.seen) > deviceAway {
			d.told = true
			q.tellCluster("device-lost", "устройство "+name+" не отвечает")
		}
	}
	disk := mainDisk(q.file)
	low := disk["Total"] > 0 && disk["Free"] < max(2048, disk["Total"]/50)
	if low && !w.diskLow {
		q.tellCluster("disk-low", fmt.Sprintf("на диске Main осталось %d МиБ", disk["Free"]))
	}
	w.diskLow = low
	// Right after a start devices are still returning.
	if now.Sub(q.started) > disconnectGrace+time.Minute {
		lost := len(q.repair.unavailable) > 0
		if lost && !w.dataLost {
			q.tellCluster("data-unavailable", fmt.Sprintf("часть файлов хранилища недоступна: нет в сети устройств с %d частями", len(q.repair.unavailable)))
		}
		w.dataLost = lost
	}
}

// tellFailed reports a task of the administrator that ended with an error.
func (q *queue) tellFailed(j Job) {
	if q.Settings.Notify != "" && j.Owner == "" && j.Parent == "" && j.Kind != "build" && j.State == "failed" {
		name := j.Name
		if name == "" {
			name = j.ID
		}
		q.tellCluster("task-failed", "задача «"+name+"» завершилась с ошибкой: "+strings.SplitN(j.Error, "\n", 2)[0])
	}
}
