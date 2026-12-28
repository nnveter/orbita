package main

// A new agent is on trial until Main has answered it. One that fails to start
// again and again gives its place back to the former file, and that build is
// not tried again on this device.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	trialStarts = 4
	waitedEnv   = "ORBITA_AGENT_WAITED" // a former agent waits for this one
	nextAgent   = 75                    // the exit code that asks it for the next file
)

type updateTrial struct {
	Old    string // the former agent's file
	Digest string // of the new one
	Starts int
}

func trialFile(exe string) string { return exe + ".trial" }
func badFile(exe string) string   { return exe + ".bad" }

func ownFile() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return exe, nil
}

func readTrial(exe string) (t updateTrial, ok bool) {
	b, err := os.ReadFile(trialFile(exe))
	return t, err == nil && json.Unmarshal(b, &t) == nil && t.Old != ""
}

func writeTrial(exe string, t updateTrial) error {
	b, _ := json.Marshal(t)
	return atomicWrite(trialFile(exe), b)
}

// failedBuild is the digest of a build that did not work here.
func failedBuild(exe string) string {
	b, _ := os.ReadFile(badFile(exe))
	return strings.TrimSpace(string(b))
}

// tryAgent starts a downloaded agent once: a file for another system, or a
// broken one, shows itself before it takes the place of the working one.
func tryAgent(file string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, file, "version").CombinedOutput()
	for n := 0; err != nil && len(out) == 0 && n < 3; n++ {
		// A program started meanwhile may hold the file open for a moment.
		time.Sleep(300 * time.Millisecond)
		out, err = exec.CommandContext(ctx, file, "version").CombinedOutput()
	}
	if err != nil {
		return fmt.Errorf("загруженный агент не запускается: %w", err)
	}
	if !strings.HasPrefix(string(out), "orbita ") {
		return errors.New("загруженный файл не является агентом Орбиты")
	}
	return nil
}

// swapAgent puts next in place of exe and keeps the former file for a return.
func swapAgent(exe, next, digest string) error {
	old := exe + ".prev"
	if runtime.GOOS == "windows" {
		// A running file cannot be replaced on Windows, but it can be renamed.
		// Every update gets a name of its own: the file of an agent that still
		// waits for its successor cannot be removed or replaced.
		old = fmt.Sprintf("%s.old-%d", exe, time.Now().UnixNano())
		if err := os.Rename(exe, old); err != nil {
			return err
		}
	} else {
		os.Remove(old)
		if err := os.Link(exe, old); err != nil {
			if err := copyTo(exe, old, 0o755); err != nil {
				return err
			}
		}
	}
	err := writeTrial(exe, updateTrial{Old: old, Digest: digest})
	if err == nil {
		err = os.Rename(next, exe)
	}
	if err != nil {
		os.Remove(trialFile(exe))
		if runtime.GOOS == "windows" {
			os.Rename(old, exe)
		}
	}
	return err
}

// returnAgent undoes swapAgent.
func returnAgent(exe string, t updateTrial) error {
	if _, err := os.Stat(t.Old); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := os.Rename(exe, fmt.Sprintf("%s.old-%d", exe, time.Now().UnixNano())); err != nil {
			return err
		}
	}
	if err := os.Rename(t.Old, exe); err != nil {
		return err
	}
	os.WriteFile(badFile(exe), []byte(t.Digest), 0o644)
	return os.Remove(trialFile(exe))
}

// startTrial counts the starts of an agent on trial.
func startTrial() {
	exe, err := ownFile()
	if err != nil {
		return
	}
	t, ok := readTrial(exe)
	if !ok {
		removeOldAgents()
		return
	}
	if t.Starts++; t.Starts <= trialStarts {
		if err := writeTrial(exe, t); err != nil {
			log.Printf("update: %v", err)
		}
		return
	}
	log.Print("update: the new agent has not reached Main after several starts; returning to the former one")
	if err := returnAgent(exe, t); err != nil {
		log.Printf("update: %v", err)
		os.Remove(trialFile(exe))
		return
	}
	if err := startAgain(exe); err != nil {
		log.Fatal(err)
	}
}

// passTrial: Main has answered, the former agent is not needed.
func passTrial() {
	exe, err := ownFile()
	if err != nil {
		return
	}
	if t, ok := readTrial(exe); ok {
		os.Remove(trialFile(exe))
		os.Remove(t.Old) // on Windows it may still run; the next start removes it
		log.Print("update: the new agent works")
	}
}

// startAgain runs the file that now lies at exe instead of this process. It
// returns only on failure.
func startAgain(exe string) error {
	if runtime.GOOS != "windows" {
		return execSelf(exe)
	}
	if os.Getenv(detachedEnv) == "worker" {
		os.Exit(0) // the keeper starts the new file
	}
	// The new agent runs in this console and this process waits for it. When
	// that one gives way to another file it only ends, and the next is started
	// from here: agents inside agents would share ever smaller limits.
	if os.Getenv(waitedEnv) != "" {
		os.Exit(nextAgent)
	}
	for {
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = os.Stdin, os.Stdout, os.Stderr, append(os.Environ(), waitedEnv+"=1")
		if err := cmd.Start(); err != nil {
			return err
		}
		cmd.Wait()
		code := cmd.ProcessState.ExitCode()
		if code == nextAgent {
			continue
		}
		if _, trial := readTrial(exe); !trial || code == 0 {
			os.Exit(code)
		}
		time.Sleep(3 * time.Second)
	}
}
