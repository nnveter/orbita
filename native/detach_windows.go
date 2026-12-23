package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// background starts the keeper and returns, or is the keeper.
func background() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if os.Getenv(detachedEnv) == "keeper" {
		return keep(exe)
	}
	if h, err := lockAgent(exe); err != nil {
		return err
	} else {
		windows.CloseHandle(h)
	}
	// A hidden console rather than none: programs the agent starts share it
	// instead of opening windows of their own.
	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP)
	for _, extra := range []uint32{windows.CREATE_BREAKAWAY_FROM_JOB, 0} {
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Env = append(os.Environ(), detachedEnv+"=keeper")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | extra}
		if err = cmd.Start(); err == nil {
			fmt.Println("Агент работает в фоне. Журнал:", agentFile(exe, "agent.log"))
			return cmd.Process.Release()
		}
	}
	return err
}

func agentFile(exe, name string) string { return filepath.Join(filepath.Dir(exe), name) }

// lockAgent makes sure that one agent works from a folder.
func lockAgent(exe string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(agentFile(exe, "agent.lock"))
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return 0, errors.New("агент из этой папки уже работает")
	}
	return h, err
}

// keep runs the agent until this process is ended; the job ends the agent too.
func keep(exe string) error {
	lock, err := lockAgent(exe)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(lock)
	os.WriteFile(agentFile(exe, "agent.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	journal := &rotating{path: agentFile(exe, "agent.log")}
	for pause := 5 * time.Second; ; {
		began := time.Now()
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Env = append(os.Environ(), detachedEnv+"=worker")
		cmd.Stdout, cmd.Stderr = journal, journal
		stop, err := startGroup(cmd)
		if err == nil {
			err = cmd.Wait()
			stop()
		}
		if time.Since(began) > time.Minute {
			pause = 5 * time.Second
		}
		fmt.Fprintf(journal, "%s агент остановился (%v), повторный запуск через %s\n", time.Now().Format("2006/01/02 15:04:05"), err, pause)
		time.Sleep(pause)
		pause = min(2*pause, 5*time.Minute)
	}
}

// rotating is a log of at most two files of 5 MiB.
type rotating struct {
	path string
	f    *os.File
	size int64
}

func (r *rotating) Write(b []byte) (int, error) {
	if r.f == nil || r.size > 5<<20 {
		if r.f != nil {
			r.f.Close()
			os.Rename(r.path, r.path+".1")
		}
		f, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			r.f = nil
			return len(b), nil // the agent goes on without a journal
		}
		r.f, r.size = f, 0
		if info, err := f.Stat(); err == nil {
			r.size = info.Size()
		}
	}
	n, _ := r.f.Write(b)
	r.size += int64(n)
	return len(b), nil
}
