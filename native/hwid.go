package main

// Hardware identity. An agent reports hashes of the identifiers of the
// computer it runs on; Main treats agents that share any of them as one
// physical computer, so copies of data never end up on the same machine.
//
// Windows: MachineGuid; Linux: /etc/machine-id; macOS: IOPlatformUUID. In a
// container the host's machine-id is mounted at /etc/host-machine-id. On
// Windows and macOS Docker runs in a virtual machine with its own
// machine-id; an agent there also reports that one, which links it with the
// agents in Docker containers on the same computer.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

func hwidHash(raw string) string {
	sum := sha256.Sum256([]byte("orbita-hwid:" + strings.ToLower(strings.TrimSpace(raw))))
	return hex.EncodeToString(sum[:8])
}

var guidPattern = regexp.MustCompile(`[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`)

func output(timeout time.Duration, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	b, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// hardwareIDs returns hashed identifiers of this computer; override replaces
// detection (flag -hwid or ORBITA_HWID).
func hardwareIDs(override string) []string {
	if override == "" {
		override = os.Getenv("ORBITA_HWID")
	}
	if override != "" {
		return []string{hwidHash(override)}
	}
	var ids []string
	add := func(raw string) {
		if raw = strings.TrimSpace(raw); len(raw) >= 8 {
			if h := hwidHash(raw); !slices.Contains(ids, h) {
				ids = append(ids, h)
			}
		}
	}
	for _, path := range []string{"/etc/host-machine-id", "/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(path); err == nil {
			add(string(b))
			break
		}
	}
	switch runtime.GOOS {
	case "windows":
		add(guidPattern.FindString(output(5*time.Second, "reg", "query", `HKLM\SOFTWARE\Microsoft\Cryptography`, "/v", "MachineGuid")))
	case "darwin":
		if m := regexp.MustCompile(`"IOPlatformUUID" = "([^"]+)"`).FindStringSubmatch(output(5*time.Second, "ioreg", "-rd1", "-c", "IOPlatformExpertDevice")); m != nil {
			add(m[1])
		}
	}
	if runtime.GOOS != "linux" {
		add(dockerVMID())
	}
	return ids
}

// dockerVMID reads the machine-id of Docker's virtual machine, if Docker and
// the agent image are on this computer.
func dockerVMID() string {
	if _, err := exec.LookPath("docker"); err != nil {
		return ""
	}
	image := ""
	for _, i := range []string{agentImage, "local/cluster-node:" + version} {
		if exec.Command("docker", "image", "inspect", i).Run() == nil {
			image = i
			break
		}
	}
	if image == "" {
		return ""
	}
	return output(20*time.Second, "docker", "run", "--rm", "--network", "none", "-v", "/etc/machine-id:/host-id:ro", "--entrypoint", "cat", image, "/host-id")
}

// machines groups online devices into physical computers: devices that
// share a hardware ID, or carry the same label from the administrator.
// Called with q locked.
func (q *queue) machines() map[string]string {
	names := []string{}
	ids := map[string][]string{}
	for _, p := range q.nodes {
		if _, ok := ids[p.Name]; ok {
			continue
		}
		names = append(names, p.Name)
		var keys []string
		if m := q.Agents[p.Name].Machine; m != "" {
			keys = []string{"label:" + m}
		} else {
			for _, h := range p.HWIDs {
				keys = append(keys, "hwid:"+h)
			}
		}
		if len(keys) == 0 {
			keys = []string{"device:" + p.Name}
		}
		ids[p.Name] = keys
	}
	sort.Strings(names)
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if parent[x] == "" || parent[x] == x {
			parent[x] = x
			return x
		}
		parent[x] = find(parent[x])
		return parent[x]
	}
	for _, n := range names {
		for _, k := range ids[n][1:] {
			a, b := find(ids[n][0]), find(k)
			if a != b {
				parent[max(a, b)] = min(a, b)
			}
		}
	}
	out := map[string]string{}
	for _, n := range names {
		out[n] = find(ids[n][0])
	}
	return out
}
