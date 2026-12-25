package main

// Limits that guard the memory and the disks of the cluster. Each has a
// reason and a setting; counts of things have no limits at all.

import (
	"fmt"
	"sync/atomic"
)

// Limits are settings; 0 stands for the default.
type Limits struct {
	// Queue is how many tasks and parts may wait or run together: Main keeps
	// them in memory, about 2 KB each.
	Queue int `json:",omitempty"`
	// FileParts is into how many parts a stored file is cut at most. Larger
	// files get larger parts; more parts mean more rows and more parallel
	// readers.
	FileParts int `json:",omitempty"`
	// The others bound what one task or project may put on a disk.
	ProgramMiB    int `json:",omitempty"` // a program or an archive of one
	UnpackMiB     int `json:",omitempty"` // the same unpacked: zip bombs
	RepoMiB       int `json:",omitempty"` // an archive of a repository
	BuildMiB      int `json:",omitempty"` // the result of a build
	ArchiveMiB    int `json:",omitempty"` // an archive a storage rule makes
	CheckpointMiB int `json:",omitempty"`
}

var defaultLimits = Limits{Queue: 1_000_000, FileParts: 512, ProgramMiB: 1024, UnpackMiB: 4096, RepoMiB: 1024, BuildMiB: 2048, ArchiveMiB: 20 << 10, CheckpointMiB: 4096}

var currentLimits atomic.Pointer[Limits]

// limits are those in force.
func limits() Limits {
	if l := currentLimits.Load(); l != nil {
		return *l
	}
	return defaultLimits
}

func (l Limits) filled() Limits {
	for _, f := range []struct {
		v *int
		d int
	}{{&l.Queue, defaultLimits.Queue}, {&l.FileParts, defaultLimits.FileParts}, {&l.ProgramMiB, defaultLimits.ProgramMiB}, {&l.UnpackMiB, defaultLimits.UnpackMiB},
		{&l.RepoMiB, defaultLimits.RepoMiB}, {&l.BuildMiB, defaultLimits.BuildMiB}, {&l.ArchiveMiB, defaultLimits.ArchiveMiB}, {&l.CheckpointMiB, defaultLimits.CheckpointMiB}} {
		if *f.v == 0 {
			*f.v = f.d
		}
	}
	return l
}

func (l Limits) check() error {
	if l.Queue < 0 || l.Queue > 100_000_000 || l.Queue > 0 && l.Queue < 1000 {
		return badAt("Queue", "Очередь — от 1000 записей")
	}
	if l.FileParts < 0 || l.FileParts > 100_000 || l.FileParts > 0 && l.FileParts < 16 {
		return badAt("FileParts", "Частей у файла — от 16 до 100 000")
	}
	for name, v := range map[string]int{"ProgramMiB": l.ProgramMiB, "UnpackMiB": l.UnpackMiB, "RepoMiB": l.RepoMiB, "BuildMiB": l.BuildMiB, "ArchiveMiB": l.ArchiveMiB, "CheckpointMiB": l.CheckpointMiB} {
		if v < 0 || v > 1<<30 {
			return badAt(name, "Предел размера указывается в МиБ, от 1; 0 — по умолчанию")
		}
	}
	return nil
}

// bytesOf turns a setting in MiB into bytes.
func bytesOf(mib int) int64 { return int64(mib) << 20 }

// taskCaps are the limits an agent applies to a run.
type taskCaps struct {
	UnpackMiB, CheckpointMiB, BuildMiB, CodeMiB int `json:",omitempty"`
	// Bucket: files of the result may go straight to a bucket (s3direct.go).
	Bucket bool `json:",omitempty"`
	// Said: Main stores outputs that do not fit into a result (fulltext.go).
	Said bool `json:",omitempty"`
}

// caps of a run; an older Main sends none.
func (j Job) caps() taskCaps {
	c := j.Caps
	if c == nil {
		c = &taskCaps{}
	}
	pick := func(v, d int) int {
		if v > 0 {
			return v
		}
		return d
	}
	return taskCaps{pick(c.UnpackMiB, defaultLimits.UnpackMiB), pick(c.CheckpointMiB, defaultLimits.CheckpointMiB), pick(c.BuildMiB, defaultLimits.BuildMiB), pick(c.CodeMiB, defaultLimits.RepoMiB), c.Bucket, c.Said}
}

func tooLarge(what string, mib int) error {
	return bad(fmt.Sprintf("%s больше %d МиБ. Предел изменяется в «Настройки → Пределы»", what, mib))
}
