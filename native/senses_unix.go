//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func (s *senses) sense() {
	s.Unknown["fullscreen"] = "полноэкранные программы определяются только в Windows"
	switch runtime.GOOS {
	case "android":
		s.phoneState()
		s.Unknown["idle"] = "Android не сообщает об этом приложениям"
		s.Unknown["cpuTemp"] = "Android не сообщает температуру приложениям"
		if t, ok := thermalZones("/sys"); ok {
			s.CPUTemp = &t
		}
		return
	case "darwin":
		if m := regexp.MustCompile(`"HIDIdleTime" = (\d+)`).FindStringSubmatch(output(3*time.Second, "ioreg", "-c", "IOHIDSystem", "-d", "4")); m != nil {
			ns, _ := strconv.ParseInt(m[1], 10, 64)
			idle := int(ns / 1e9)
			s.IdleSeconds = &idle
		} else {
			s.Unknown["idle"] = "macOS не сообщает время простоя"
		}
		s.Unknown["cpuTemp"] = "macOS отдаёт температуру только программам с правами администратора"
		if out := output(3*time.Second, "pmset", "-g", "batt"); out != "" {
			on := strings.Contains(out, "AC Power")
			s.Charging = &on
		}
	default:
		if fileExists("/.dockerenv") {
			s.Unknown["idle"] = "агент в контейнере не видит пользователя компьютера"
		} else {
			s.linuxIdle()
		}
		if t, ok := thermalZones("/sys"); ok {
			s.CPUTemp = &t
		} else {
			s.Unknown["cpuTemp"] = "датчик процессора не найден"
		}
		s.linuxPower()
	}
	s.Unknown["wifi"] = "тип сети определяется только на Android"
}

// linuxIdle asks logind about the sessions of people at the computer. Without
// any, nobody works there.
func (s *senses) linuxIdle() {
	list := output(3*time.Second, "loginctl", "list-sessions", "--no-legend")
	if list == "" && output(3*time.Second, "loginctl", "--version") == "" {
		s.Unknown["idle"] = "нет systemd-logind"
		return
	}
	idle := 1 << 30
	for _, line := range strings.Split(list, "\n") {
		id, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id == "" {
			continue
		}
		info := output(3*time.Second, "loginctl", "show-session", id, "-p", "Type", "-p", "IdleHint", "-p", "IdleSinceHint", "-p", "Class", "-p", "TTY")
		if !strings.Contains(info, "Class=user") {
			continue
		}
		var since int64
		if m := regexp.MustCompile(`IdleSinceHint=(\d+)`).FindStringSubmatch(info); m != nil {
			since, _ = strconv.ParseInt(m[1], 10, 64)
		}
		if strings.Contains(info, "IdleHint=yes") && since > 0 {
			idle = min(idle, int(time.Since(time.UnixMicro(since)).Seconds()))
			continue
		}
		if m := regexp.MustCompile(`(?m)^TTY=(pts/\d+|tty\d+)$`).FindStringSubmatch(info); m != nil && !strings.Contains(info, "Type=x11") && !strings.Contains(info, "Type=wayland") {
			if st, err := os.Stat(filepath.Join("/dev", m[1])); err == nil { // a terminal: its last output or input
				idle = min(idle, int(time.Since(st.ModTime()).Seconds()))
				continue
			}
		}
		idle = 0
	}
	s.IdleSeconds = &idle
}

func (s *senses) linuxPower() {
	list, _ := filepath.Glob("/sys/class/power_supply/*")
	battery, online := false, false
	for _, p := range list {
		t, _ := os.ReadFile(filepath.Join(p, "type"))
		on, _ := os.ReadFile(filepath.Join(p, "online"))
		switch strings.TrimSpace(string(t)) {
		case "Battery":
			battery = true
		case "Mains", "USB":
			online = online || strings.TrimSpace(string(on)) == "1"
		}
	}
	if !battery { // a desktop is always on power
		online = true
	}
	s.Charging = &online
}
