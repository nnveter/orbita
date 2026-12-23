package main

// Whether the disk under the agent's work folder is encrypted by the
// operating system: BitLocker on Windows, FileVault on macOS, dm-crypt
// (LUKS, also under LVM) on Linux, the data partition on Android. Code that runs must lie in the clear for
// the operating system to start it, as with BitLocker itself: the disk
// encryption of the device is what keeps it unreadable at rest. Main can
// run code only on devices that report "on".

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// diskEncryption returns "on", "off" or "" when it cannot tell.
func diskEncryption(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "windows":
		vol := filepath.VolumeName(abs)
		if len(vol) != 2 || vol[1] != ':' {
			return ""
		}
		// Readable without administrator rights, unlike manage-bde.
		out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
			"(New-Object -ComObject Shell.Application).NameSpace('"+vol+"').Self.ExtendedProperty('System.Volume.BitLockerProtection')").Output()
		if err != nil {
			return ""
		}
		return bitLockerState(strings.TrimSpace(string(out)))
	case "darwin":
		out, err := exec.CommandContext(ctx, "fdesetup", "status").Output()
		if err != nil {
			return ""
		}
		if strings.Contains(string(out), "FileVault is On") {
			return "on"
		}
		return "off"
	case "linux":
		return linuxCrypt(abs)
	case "android":
		// Android encrypts its data partition by itself since version 10.
		return map[string]string{"encrypted": "on", "unencrypted": "off"}[output(5*time.Second, "/system/bin/getprop", "ro.crypto.state")]
	}
	return ""
}

// bitLockerState reads System.Volume.BitLockerProtection: 1 on, 3
// encrypting, 6 on and locked; the rest is off or not encryptable.
func bitLockerState(v string) string {
	switch v {
	case "1", "6":
		return "on"
	case "0", "2", "3", "4", "5", "8":
		return "off"
	}
	return ""
}

// linuxCrypt finds the device mounted under path and looks for dm-crypt
// in it and in the devices it is built on.
func linuxCrypt(path string) string {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	best, source, fstype := "", "", ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		sep := -1
		for i, x := range fields {
			if x == "-" {
				sep = i
				break
			}
		}
		if len(fields) < 5 || sep < 0 || sep+2 >= len(fields) {
			continue
		}
		mount := fields[4]
		if (path == mount || strings.HasPrefix(path, strings.TrimSuffix(mount, "/")+"/")) && len(mount) >= len(best) {
			best, fstype, source = mount, fields[sep+1], fields[sep+2]
		}
	}
	switch fstype {
	case "tmpfs", "ramfs":
		return "on" // memory: nothing stays at rest
	case "overlay", "fuse.overlayfs", "9p", "virtiofs", "nfs", "nfs4", "cifs", "fuse":
		return "" // a container or a network share: the host decides
	}
	dev, err := filepath.EvalSymlinks(source)
	if err != nil || !strings.HasPrefix(dev, "/dev/") {
		return ""
	}
	return cryptBelow(filepath.Base(dev), 0)
}

// cryptBelow reports "on" when a block device or one it is built on is
// dm-crypt.
func cryptBelow(name string, depth int) string {
	if depth > 8 {
		return ""
	}
	sys := "/sys/class/block/" + name
	if uuid, err := os.ReadFile(sys + "/dm/uuid"); err == nil && strings.HasPrefix(string(uuid), "CRYPT-") {
		return "on"
	}
	slaves, _ := os.ReadDir(sys + "/slaves")
	for _, s := range slaves {
		if cryptBelow(s.Name(), depth+1) == "on" {
			return "on"
		}
	}
	if _, err := os.Stat(sys); err != nil {
		return ""
	}
	return "off"
}
