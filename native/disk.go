package main

import (
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Disk is the third resource next to CPU and memory. An agent offers part of
// its work folder volume (-disk-mib, all free space minus a reserve by
// default) and reports how much is free right now. Tasks, parts, builds and
// service copies may ask for scratch space; the scheduler places them only
// where that space exists.

// workRoot holds everything an agent writes: run folders, builds, code cache.
var workRoot = defaultWorkRoot()

func defaultWorkRoot() string {
	if dir := os.Getenv("ORBITA_WORK_DIR"); dir != "" {
		return dir // the image sets /data, a volume in a read-only container
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "orbita")
}

// workDir returns a subfolder of the work root, creating it.
func workDir(sub string) string {
	d := filepath.Join(workRoot, sub)
	os.MkdirAll(d, 0o755)
	return d
}

// diskReserve keeps room for the system: 10% of the volume, at most 20 GiB.
func diskReserve(totalMiB int) int { return min(totalMiB/10, 20<<10) }

// heldMiB is the space chunks and disks of projects already take in the work
// folder. Main counts them against the offer, so what is free now plus this is
// what the device offers: otherwise every restart would count them twice.
func heldMiB() int {
	var n int64
	for _, sub := range []string{"blobs", "volumes"} {
		filepath.WalkDir(filepath.Join(workRoot, sub), func(_ string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if i, err := e.Info(); err == nil {
					n += i.Size()
				}
			}
			return nil
		})
	}
	return int(n >> 20)
}

// diskOffer is the disk to offer at launch.
func diskOffer(want *amount, free, held, total int) int {
	reserve := diskReserve(total)
	return min(want.resolve(max(0, free+held-reserve)), max(0, total-reserve))
}

// freeDiskMiB measures the volume that holds path.
func freeDiskMiB(path string) (free, total int) {
	os.MkdirAll(path, 0o755)
	f, t, err := diskSpace(path)
	if err != nil {
		return 0, 0
	}
	return int(f >> 20), int(t >> 20)
}

// active marks cache folders in use so pruning never removes them.
var active sync.Map

func touch(dir string) {
	now := time.Now()
	os.Chtimes(filepath.Join(dir, ".ready"), now, now)
}

// pruneCache removes code folders that nobody used for a week, and when the
// offered disk runs low also older unused ones, least recently used first.
func pruneCache(offeredMiB int) {
	root := filepath.Join(workRoot, "code")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type item struct {
		path string
		used time.Time
	}
	var items []item
	for _, e := range entries {
		p := filepath.Join(root, e.Name())
		if !e.IsDir() {
			continue
		}
		if _, busy := active.Load(p); busy {
			continue
		}
		info, err := os.Stat(filepath.Join(p, ".ready"))
		if err != nil {
			// unfinished unpacking older than an hour
			if fi, e := os.Stat(p); e == nil && time.Since(fi.ModTime()) > time.Hour {
				items = append(items, item{p, time.Time{}})
			}
			continue
		}
		items = append(items, item{p, info.ModTime()})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].used.Before(items[j].used) })
	free, _ := freeDiskMiB(workRoot)
	low := offeredMiB > 0 && free < offeredMiB/10
	for _, it := range items {
		old := time.Since(it.used) > 7*24*time.Hour
		if !old && !(low && time.Since(it.used) > time.Hour) {
			continue
		}
		if err := os.RemoveAll(it.path); err == nil {
			log.Printf("cache: removed %s", filepath.Base(it.path))
		}
		if low {
			free, _ = freeDiskMiB(workRoot)
			low = free < offeredMiB/10
		}
	}
}
