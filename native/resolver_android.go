package main

import (
	"bufio"
	"context"
	"net"
	"os"
	"strings"
	"time"
)

// Android has no /etc/resolv.conf, and without it Go asks this computer
// itself. Termux keeps its own file; public servers are the fallback.
func init() {
	var servers []string
	if f, err := os.Open(os.Getenv("PREFIX") + "/etc/resolv.conf"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if p := strings.Fields(sc.Text()); len(p) >= 2 && p[0] == "nameserver" {
				servers = append(servers, p[1])
			}
		}
		f.Close()
	}
	servers = append(servers, "1.1.1.1", "8.8.8.8", "77.88.8.8")
	next := 0
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 3 * time.Second}
		s := servers[next%len(servers)]
		next++
		return d.DialContext(ctx, network, net.JoinHostPort(s, "53"))
	}}
}
