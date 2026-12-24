//go:build !windows

package main

import (
	"errors"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// otherCards finds the cards nvidia-smi does not know.
func otherCards() ([]gpuCard, error) {
	ram := 0
	if c, err := capacity(); err == nil {
		ram = c.MiB
	}
	switch runtime.GOOS {
	case "linux":
		cards, err := sysfsCards("/sys", "/dev", ram)
		for i := range cards {
			cards[i].NoDocker = dockerDesktop()
		}
		return cards, err
	case "darwin":
		return profilerCards([]byte(output(20*time.Second, "system_profiler", "SPDisplaysDataType", "-json")), ram)
	}
	return nil, errors.New("видеокарты этой системы не поддерживаются")
}

// fileGroup is the number of the group of a device file.
func fileGroup(p string) string {
	info, err := os.Stat(p)
	if err != nil {
		return ""
	}
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return strconv.Itoa(int(s.Gid))
	}
	return ""
}
