package main

// A crash of Main leaves its reason next to the state. The next start tells
// about it, and crashes one after another slow the starts down: a restart
// every second would only load the computer and the database.

import (
	"encoding/json"
	"log"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"time"
)

const crashWindow = 10 * time.Minute

// crashPause grows with the crashes of the last minutes.
func crashPause(recent int) time.Duration {
	if recent < 3 {
		return 0
	}
	return min(time.Duration(recent-2)*10*time.Second, time.Minute)
}

// lastCrash returns the first line of what ended the previous run, "" after a
// normal end, and how many crashes there were lately. From here on a crash of
// this process is written down.
func lastCrash(state string, now time.Time) (reason string, recent int) {
	file := state + ".crash"
	if b, _ := os.ReadFile(file); len(b) > 0 {
		reason = clipName(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0]), 300)
		os.Rename(file, file+".last")
		var times []int64
		old, _ := os.ReadFile(file + ".times")
		json.Unmarshal(old, &times)
		times = slices.DeleteFunc(append(times, now.Unix()), func(t int64) bool { return now.Unix()-t > int64(crashWindow/time.Second) })
		b, _ = json.Marshal(times)
		os.WriteFile(file+".times", b, 0o600)
		recent = len(times)
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("crash journal: %v", err)
		return reason, recent
	}
	defer f.Close() // the runtime keeps a copy
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		log.Printf("crash journal: %v", err)
	}
	return reason, recent
}
