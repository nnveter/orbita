package main

// Programs of plugins from the package manager of a device. A plugin names a
// package for each manager; the administrator agrees to it for a device, and
// the agent asks its own manager for exactly that one. Unlike a file with a
// digest the version is whatever the repository of the system has.

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// systemPackage allows no option, path, group or list, nor the "name-" that
// makes apt remove a package.
var systemPackage = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.+_-]{0,98}[A-Za-z0-9+])?$`)

// packageManagers are those Orbita can drive, with the commands to install
// one package. The first command may fail: it only refreshes the list.
var packageManagers = map[string]func(string) [][]string{
	"winget": func(p string) [][]string {
		return [][]string{nil, {"winget", "install", "--exact", "--id", p, "--source", "winget", "--silent", "--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity"}}
	},
	"brew": func(p string) [][]string { return [][]string{nil, {"brew", "install", "--quiet", p}} },
	"apt": func(p string) [][]string {
		return [][]string{{"apt-get", "update", "-q"}, {"apt-get", "install", "-y", "-q", "--no-install-recommends", "--no-remove", "--", p}}
	},
	"dnf":    func(p string) [][]string { return [][]string{nil, {"dnf", "install", "-y", "-q", p}} },
	"pacman": func(p string) [][]string { return [][]string{nil, {"pacman", "-S", "--noconfirm", "--needed", p}} },
	"zypper": func(p string) [][]string { return [][]string{nil, {"zypper", "--non-interactive", "install", p}} },
	"apk":    func(p string) [][]string { return [][]string{nil, {"apk", "add", "--no-cache", "--quiet", p}} },
}

var managerNames = []string{"winget", "brew", "apt", "dnf", "pacman", "zypper", "apk"}

func samePackage(name string, managers ...string) map[string]string {
	out := map[string]string{}
	for _, m := range managers {
		out[m] = name
	}
	return out
}

// knownPackages are the packages of programs every agent finds itself, so a
// plugin need not name them.
var knownPackages = func() map[string]map[string]string {
	every := []string{"brew", "apt", "pacman", "zypper", "apk"}
	with := func(m map[string]string, more ...string) map[string]string {
		for i := 0; i+1 < len(more); i += 2 {
			m[more[i]] = more[i+1]
		}
		return m
	}
	ffmpeg := with(samePackage("ffmpeg", every...), "winget", "Gyan.FFmpeg", "dnf", "ffmpeg-free")
	return map[string]map[string]string{
		"ffmpeg":      ffmpeg,
		"ffprobe":     ffmpeg,
		"git":         with(samePackage("git", append(every, "dnf")...), "winget", "Git.Git"),
		"pandoc":      with(samePackage("pandoc", "brew", "apt", "dnf", "zypper"), "winget", "JohnMacFarlane.Pandoc"),
		"imagemagick": with(samePackage("imagemagick", "brew", "pacman", "apk"), "winget", "ImageMagick.ImageMagick"),
		"tesseract":   with(samePackage("tesseract", "brew", "dnf", "pacman"), "winget", "UB-Mannheim.TesseractOCR", "apt", "tesseract-ocr", "zypper", "tesseract-ocr", "apk", "tesseract-ocr"),
	}
}()

// packageChoice is a package in the place of a file: it has a digest of its
// own, which a consent names like that of a file.
func packageChoice(manager, name string) ToolInstall {
	return ToolInstall{Manager: manager, Package: name, SHA256: digest([]byte("package\n" + manager + "\n" + name))}
}

// packagesOf are the packages of a program by manager.
func (d PluginDepend) packagesOf() map[string]string {
	if len(d.Packages) > 0 {
		return d.Packages
	}
	return knownPackages[d.Tool]
}

/* Agent */

// readyManagers are the managers this agent may use: as root, through sudo
// that asks for nothing, or those that need no rights.
var readyManagers = sync.OnceValue(func() []string {
	var out []string
	for _, m := range managerNames {
		program := packageManagers[m]("x")[1][0]
		if _, err := exec.LookPath(program); err != nil {
			continue
		}
		switch m {
		case "winget":
			if runtime.GOOS != "windows" || output(15*time.Second, program, "--version") == "" {
				continue // a service has no winget
			}
		case "brew":
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				continue // it refuses root
			}
		default:
			if runtime.GOOS != "linux" || os.Geteuid() != 0 && !sudoReady() {
				continue
			}
		}
		out = append(out, m)
	}
	return out
})

func sudoReady() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "sudo", "-n", "true").Run() == nil
}

var packageMu sync.Mutex // managers lock their lists: one package at a time

// installPackage asks the manager of the device for one package. Called with
// packageMu locked.
func installPackage(ctx context.Context, manager, name string) error {
	steps := packageManagers[manager]
	if steps == nil || !systemPackage.MatchString(name) || !slices.Contains(readyManagers(), manager) {
		return errors.New("менеджер пакетов " + clipName(manager, 20) + " на устройстве недоступен")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	log.Printf("installing the package %s with %s", name, manager)
	for i, args := range steps(name) {
		if args == nil {
			continue
		}
		if runtime.GOOS == "linux" && manager != "brew" && os.Geteuid() != 0 {
			args = append([]string{"sudo", "-n", "DEBIAN_FRONTEND=noninteractive"}, args...)
		}
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Env = append(cleanEnviron(), "DEBIAN_FRONTEND=noninteractive", "HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_ANALYTICS=1")
		cmd.WaitDelay = 5 * time.Second
		b, err := cmd.CombinedOutput()
		if err != nil && i > 0 {
			return errors.New(manager + ": " + orText(lastWords(string(b)), err.Error()))
		}
	}
	readSystemPath()
	return nil
}

// lastWords is the end of an output: what went wrong stands there.
func lastWords(s string) string {
	var out []string
	for _, line := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if line = strings.TrimSpace(line); len(line) > 3 {
			out = append(out, line)
		}
	}
	return clip(strings.Join(out[max(0, len(out)-3):], "; "), 300)
}
