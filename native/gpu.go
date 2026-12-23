package main

// The video card: which one the device has, how much video memory it holds
// and how much is in use. A task may ask for an amount of video memory; then
// several tasks share the card while their sum fits. Without an amount a
// task takes the whole card.

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// nvidiaSMI finds the tool. Under Docker Desktop on Windows (WSL 2) it is
// mounted in /usr/lib/wsl/lib rather than on PATH.
func nvidiaSMI() (string, error) {
	tool, err := exec.LookPath("nvidia-smi")
	if err == nil {
		return tool, nil
	}
	for _, p := range []string{"/usr/lib/wsl/lib/nvidia-smi", `C:\Windows\System32\nvidia-smi.exe`} {
		if fileExists(p) {
			return p, nil
		}
	}
	return "", errors.New("nvidia-smi не найден; для контейнера требуется запуск с --gpus all")
}

// queryGPU reads the first card: its name, total and used memory in MiB.
func queryGPU() (name string, total, used int, err error) {
	tool, err := nvidiaSMI()
	if err != nil {
		return "", 0, 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, tool, "-i", "0", "--query-gpu=name,memory.total,memory.used", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return "", 0, 0, err
	}
	return parseGPU(string(b))
}

func parseGPU(line string) (name string, total, used int, err error) {
	f := strings.Split(strings.TrimSpace(line), ",")
	if len(f) < 3 {
		return "", 0, 0, errors.New("nvidia-smi: непонятный ответ")
	}
	n := len(f)
	// Memory reads "[N/A]" on some shared cards: the card works, its size
	// is unknown.
	total, _ = strconv.Atoi(strings.TrimSpace(f[n-2]))
	used, _ = strconv.Atoi(strings.TrimSpace(f[n-1]))
	if name = strings.TrimSpace(strings.Join(f[:n-2], ",")); name == "" {
		return "", 0, 0, errors.New("nvidia-smi: карта не названа")
	}
	return name, total, used, nil
}

// gpuMeter measures used video memory in the background: the tool may take
// a second, and polls must not wait for it.
type gpuMeter struct {
	sync.Mutex
	used    int
	at      time.Time
	running bool
}

func (m *gpuMeter) read() int {
	m.Lock()
	defer m.Unlock()
	if !m.running && time.Since(m.at) > 10*time.Second {
		m.running = true
		go func() {
			_, _, used, err := queryGPU()
			m.Lock()
			defer m.Unlock()
			m.running, m.at = false, time.Now()
			if err == nil {
				m.used = used
			}
		}()
	}
	return m.used
}

// gpuRoom is what a device can still give to tasks with a video card.
type gpuRoom struct {
	present     bool
	total, free int // free: not reserved by tasks; total 0: unknown size
	measured    int // free on the card right now
	tasks       int
	whole       bool // a task holds the whole card
}

// offered is the memory tasks may take, at most that of the card.
func newGPURoom(n Node, offered int) gpuRoom {
	return gpuRoom{present: n.GPU != "", total: offered, free: offered, measured: n.GPUMiB - n.GPUUsedMiB}
}

// fits reports whether the task can start now.
func (g *gpuRoom) fits(j Job) bool {
	if !j.GPU {
		return true
	}
	if !g.present || g.whole {
		return false
	}
	if j.GPUMiB == 0 || g.total == 0 {
		return g.tasks == 0
	}
	return j.GPUMiB <= g.free && j.GPUMiB <= g.measured
}

// take reserves the card for a task; fresh tasks have not used memory yet,
// so they also lower what the last measurement promised.
func (g *gpuRoom) take(j Job, fresh bool) {
	if !j.GPU {
		return
	}
	g.tasks++
	if j.GPUMiB == 0 || g.total == 0 {
		g.whole, g.free = true, 0
		return
	}
	g.free -= j.GPUMiB
	if fresh {
		g.measured -= j.GPUMiB
	}
}
