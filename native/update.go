package main

// Agents update themselves. Main tells every agent the SHA-256 of the agent
// it serves for the agent's platform; an agent whose own file differs
// downloads it when no task runs, checks the sum, replaces its file and
// starts again with the same arguments. Agents in containers update with
// their image instead.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// agentConfig is what /config answers: the settings and the agent to run.
type agentConfig struct {
	AgentSettings
	Update string `json:",omitempty"` // SHA-256 of the current agent, when updates are on
	// Exchange between devices: "on", "off" or "" as the agent was started.
	Exchange string `json:",omitempty"`
	// Gateways a hosting agent keeps tunnels to, besides ORBITA_GATEWAYS.
	Gateways []string `json:",omitempty"`
	// Gateway makes this device one of them.
	Gateway *gatewayOrder `json:",omitempty"`
	// Syncs are the folders this device keeps in step with the storage.
	Syncs []SyncRule `json:",omitempty"`
	// Keep are the disks and databases of this device.
	Keep []keepOrder `json:",omitempty"`
	// Programs of plugins to look for on this device.
	Programs []toolOrder `json:",omitempty"`
}

/* Main */

type agentSum struct {
	path string
	mod  time.Time
	sum  string
}

var agentSums sync.Map // platform -> agentSum

// agentDigest is the SHA-256 of the agent Main serves for a platform, ""
// when it has none. The sum is cached until the file changes.
func agentDigest(platform string) string {
	path := agentBinary(platform)
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if v, ok := agentSums.Load(platform); ok {
		c := v.(agentSum)
		if c.path == path && c.mod.Equal(info.ModTime()) {
			return c.sum
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	sum := hex.EncodeToString(h.Sum(nil))
	agentSums.Store(platform, agentSum{path, info.ModTime(), sum})
	return sum
}

// platform names the build of an agent; agents before 1.6 were amd64 only.
func (n Node) platform() string {
	if n.Arch == "" {
		return n.OS + "-amd64"
	}
	return n.OS + "-" + n.Arch
}

// updateFor is the agent an agent should run, "" without updates.
// Called with q locked.
func (q *queue) updateFor(n Node) string {
	if q.Settings.NoAgentUpdates || n.Arch == "" && n.OS != "windows" && n.OS != "linux" {
		return ""
	}
	return agentDigest(n.platform())
}

/* Agent */

var (
	selfSumOnce sync.Once
	selfSum     string
)

// ownDigest is the SHA-256 of the running agent's file.
func ownDigest() string {
	selfSumOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		f, err := os.Open(exe)
		if err != nil {
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err == nil {
			selfSum = hex.EncodeToString(h.Sum(nil))
		}
	})
	return selfSum
}

// canSelfUpdate tells whether this agent can replace its own file.
func canSelfUpdate() error {
	if agentFiles[runtime.GOOS+"-"+runtime.GOARCH] == "" {
		return errors.New("платформа без готовых сборок")
	}
	if fileExists("/.dockerenv") {
		return errors.New("агент в контейнере обновляется вместе с образом")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	probe := filepath.Join(filepath.Dir(exe), ".orbita-update-probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return fmt.Errorf("нет прав на запись в %s", filepath.Dir(exe))
	}
	os.Remove(probe)
	return nil
}

// selfUpdate downloads the agent with the given SHA-256, puts it in place
// of the running one and starts it. It returns only on failure.
func (a *agent) selfUpdate(want string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", a.base+"/agent/"+platform, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("Main ответил %s", resp.Status)
	}
	next := exe + ".new"
	f, err := os.OpenFile(next, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 512<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != want {
		err = errors.New("контрольная сумма загруженного агента не совпадает")
	}
	if err != nil {
		os.Remove(next)
		return err
	}
	a.gate.end()
	// Services hosted here stop, so the new agent can take their ports.
	if a.hoster != nil {
		a.hoster.stopAll()
		a.hoster = nil
	}
	log.Printf("update: starting the new agent %s…", want[:12])
	if runtime.GOOS == "windows" {
		// A running file cannot be replaced on Windows, but it can be
		// renamed; the new agent runs in this console and this process
		// waits for it.
		// Every update gets a name of its own: the file of an agent that
		// still waits for its successor cannot be removed or replaced.
		old := fmt.Sprintf("%s.old-%d", exe, time.Now().UnixNano())
		if err := os.Rename(exe, old); err != nil {
			return err
		}
		if err := os.Rename(next, exe); err != nil {
			os.Rename(old, exe)
			return err
		}
		if os.Getenv(detachedEnv) == "worker" {
			os.Exit(0) // the keeper starts the new file
		}
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = os.Stdin, os.Stdout, os.Stderr, os.Environ()
		if err := cmd.Start(); err != nil {
			os.Rename(exe, next)
			os.Rename(old, exe)
			return err
		}
		cmd.Wait()
		os.Exit(cmd.ProcessState.ExitCode())
	}
	if err := os.Rename(next, exe); err != nil {
		return err
	}
	return execSelf(exe)
}

// removeOldAgents deletes what earlier updates left on Windows.
func removeOldAgents() {
	if exe, err := os.Executable(); err == nil && runtime.GOOS == "windows" {
		list, _ := filepath.Glob(exe + ".old*")
		for _, f := range list {
			os.Remove(f)
		}
	}
}

// maybeUpdate runs between polls: an idle agent that runs another build
// than Main serves updates itself; a failure waits an hour.
func (a *agent) maybeUpdate(idle bool) {
	want := a.update
	if !a.autoUpdate || want == "" || !idle || want == ownDigest() || time.Since(a.updateFailed) < time.Hour {
		return
	}
	if err := canSelfUpdate(); err != nil {
		log.Printf("update: a newer agent is available, but this one cannot update itself: %v", err)
		a.updateFailed = time.Now()
		return
	}
	log.Printf("update: Main has a newer agent (%s); updating", want[:12])
	if err := a.selfUpdate(want); err != nil {
		log.Printf("update: %v; the current agent keeps working", err)
		a.updateFailed = time.Now()
	}
}

// agentBuilds tells the panel which build agents of each platform should run.
// Called with q locked.
func (q *queue) agentBuilds() map[string]string {
	out := map[string]string{}
	for platform := range agentFiles {
		if d := agentDigest(platform); len(d) >= 12 {
			out[platform] = d[:12]
		}
	}
	return out
}
