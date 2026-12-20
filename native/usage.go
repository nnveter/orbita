package main

import (
	"runtime"
	"time"
)

var lastSample time.Time
var lastSeconds float64

func usage() (float64, float64) {
	now := time.Now()
	seconds, memory := sample()
	cpu := 0.0
	if !lastSample.IsZero() {
		cpu = max(0, min(float64(runtime.GOMAXPROCS(0)), (seconds-lastSeconds)/now.Sub(lastSample).Seconds()))
	}
	lastSeconds = seconds
	lastSample = now
	return cpu, memory
}
