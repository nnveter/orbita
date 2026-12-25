package main

// Actions over several devices at once, e.g. all agents of one computer. The
// change is saved once: either every device gets it or none.

import (
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type groupRequest struct {
	Names []string
	// Op: pause, resume, share, unshare, configure, maintenance, drain, return.
	Op string
	// Hours of maintenance, 0 without an end.
	Hours int `json:",omitempty"`
	// For configure; what is nil stays as each device has it.
	Machine, Code, Hosting, GPU, Peer *string  `json:",omitempty"`
	AddLabels, DropLabels             []string `json:",omitempty"`
}

// configure checks settings from the panel and puts them over the old ones.
func (old AgentSettings) configure(s AgentSettings, now time.Time) (AgentSettings, error) {
	if s.CPU < 0 || s.CPU > 4096 || s.MiB != 0 && (s.MiB < 128 || s.MiB > 1<<30) || s.DiskMiB < 0 || s.DiskMiB > 1<<30 {
		return old, bad("Допустимы значения CPU от 1, памяти от 128 МиБ и неотрицательный объём диска")
	}
	if s.GPUMiB < 0 || s.GPUMiB > 1<<21 || s.StorageMiB < 0 || s.StorageMiB > 1<<30 || s.MaxTasks < 0 || s.MaxTasks > maxCount {
		return old, bad("Лимиты видеопамяти и хранилища неотрицательны, число одновременных задач — от 1")
	}
	for _, v := range []string{s.Code, s.Hosting, s.GPU, s.Peer} {
		if v != "" && v != "on" && v != "off" {
			return old, bad("Переключатели: on, off или пусто")
		}
	}
	if utf8.RuneCountInString(s.Machine) > 64 || strings.ContainsAny(s.Machine, "<>\"'&\x00\n\r") {
		return old, bad("Название компьютера — до 64 символов")
	}
	if utf8.RuneCountInString(s.Site) > 64 || strings.ContainsAny(s.Site, "<>\"'&\x00\n\r") || strings.HasPrefix(s.Site, "s3:") {
		return old, bad("Название площадки — до 64 символов")
	}
	if !validLabels(s.Labels) {
		return old, bad("Метки: до 16 меток из букв, цифр, точек, дефисов и подчёркиваний")
	}
	next := old
	next.Rev, next.Updated = old.Rev+1, now.Unix()
	next.CPU, next.MiB, next.DiskMiB, next.Code, next.Hosting, next.GPU, next.Peer = s.CPU, s.MiB, s.DiskMiB, s.Code, s.Hosting, s.GPU, s.Peer
	next.GPUMiB, next.StorageMiB, next.MaxTasks = s.GPUMiB, s.StorageMiB, s.MaxTasks
	next.Site = strings.TrimSpace(s.Site)
	next.Machine, next.Labels = strings.TrimSpace(s.Machine), s.Labels
	return next, nil
}

// groupAction applies one operation to every named device. Called with q locked.
func (q *queue) groupAction(g *groupRequest, now time.Time) (any, error) {
	if g == nil || len(g.Names) == 0 || len(g.Names) > 256 {
		return nil, bad("Укажите устройства группы")
	}
	if g.Hours < 0 || g.Hours > 24*90 {
		return nil, bad("Срок обслуживания — до 90 дней")
	}
	db := q.database
	db.Paused, db.Shared, db.Agents = maps.Clone(q.Paused), maps.Clone(q.Shared), maps.Clone(q.Agents)
	if db.Paused == nil {
		db.Paused = map[string]bool{}
	}
	if db.Shared == nil {
		db.Shared = map[string]bool{}
	}
	if db.Agents == nil {
		db.Agents = map[string]AgentSettings{}
	}
	for _, name := range g.Names {
		if !safeName.MatchString(name) {
			return nil, bad("Некорректное имя устройства")
		}
		a := db.Agents[name]
		switch g.Op {
		case "pause":
			db.Paused[name] = true
		case "resume":
			delete(db.Paused, name)
		case "share":
			db.Shared[name] = true
		case "unshare":
			delete(db.Shared, name)
		case "maintenance":
			a.Maintenance, a.MaintenanceUntil = true, 0
			if g.Hours > 0 {
				a.MaintenanceUntil = now.Add(time.Duration(g.Hours) * time.Hour).Unix()
			}
			db.Agents[name] = a
		case "drain", "return":
			a.Drain = g.Op == "drain"
			a.Maintenance, a.MaintenanceUntil = false, 0
			db.Agents[name] = a
		case "configure":
			s := a
			for _, f := range []struct{ to, from *string }{{&s.Machine, g.Machine}, {&s.Code, g.Code}, {&s.Hosting, g.Hosting}, {&s.GPU, g.GPU}, {&s.Peer, g.Peer}} {
				if f.from != nil {
					*f.to = *f.from
				}
			}
			s.Labels = slices.DeleteFunc(slices.Clone(a.Labels), func(l string) bool { return slices.Contains(g.DropLabels, l) })
			for _, l := range g.AddLabels {
				if !slices.Contains(s.Labels, l) {
					s.Labels = append(s.Labels, l)
				}
			}
			next, err := a.configure(s, now)
			if err != nil {
				return nil, err
			}
			db.Agents[name] = next
		default:
			return nil, bad("Неизвестное действие с группой")
		}
	}
	if err := q.save(db); err != nil {
		return nil, err
	}
	switch g.Op {
	case "share", "unshare":
		q.placeServices(now)
	case "maintenance", "drain", "return":
		q.kickStorage()
	}
	return true, nil
}
