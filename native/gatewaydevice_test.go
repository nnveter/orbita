package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeviceBecomesGateway(t *testing.T) {
	q, _ := newQueue(t)
	q.chunkMaster = []byte("master")
	now := time.Now()
	for _, n := range []Node{{Name: "pc", Session: "pc-session-0000000", CanGateway: true}, {Name: "two", Session: "two-session-000000", CanGateway: true}, {Name: "phone", Session: "phone-session-0000"}} {
		q.nodes[n.Session] = presence{Node: n, Seen: now, IP: "203.0.113.9"}
	}
	q.Keys = map[string]string{"pc": "h", "two": "h2", "phone": "h3"}
	q.Agents = map[string]AgentSettings{"pc": {Trusted: true}, "two": {Trusted: true}, "phone": {Trusted: true}}
	q.Settings.PublicURL = "https://main.example.com"
	set := func(name, host string) error {
		q.Lock() // as the server does
		defer q.Unlock()
		_, err := q.action(request{Action: "gateway-device", Task: Task{Name: name, Input: host}}, now)
		return err
	}
	for _, c := range [][2]string{{"pc", "gw"}, {"pc", "a b.com"}, {"pc", "gw.example.com:444"}, {"pc", "10.0.0.1"}, {"pc", "main.example.com"}, {"phone", "gw.example.com"}, {"nobody", "gw.example.com"}} {
		if set(c[0], c[1]) == nil {
			t.Error("accepted", c)
		}
	}
	if err := set("pc", " GW.Example.com. "); err != nil {
		t.Fatal(err)
	}
	if set("two", "gw.example.com") == nil {
		t.Error("one domain for two devices")
	}
	q.Lock()
	defer q.Unlock()
	o := q.gatewayOrder("pc")
	if o == nil || o.Host != "gw.example.com" || len(o.Controllers) != 1 || o.Controllers[0] != "https://main.example.com" {
		t.Fatal(o)
	}
	if name, ok := q.gatewayName(o.Key); !ok || name != "pc" {
		t.Fatal("the key does not open Main", name, ok)
	}
	if q.gatewayOrder("two") != nil || q.gatewayOrder("phone") != nil {
		t.Fatal("others must not receive a key")
	}
	// Settings, also a reset to those of the start, keep the gateway.
	for _, r := range []request{{Action: "configure", Task: Task{Name: "pc"}, Agent: &AgentSettings{CPU: 1}}, {Action: "configure-reset", Task: Task{Name: "pc"}}} {
		_, err := q.action(r, now)
		if err != nil || q.Agents["pc"].Gateway != "gw.example.com" {
			t.Fatal(r.Action, err, q.Agents["pc"])
		}
	}
	// The key dies with the key of the device and with the domain.
	keys := q.Keys
	q.Keys = map[string]string{}
	if _, ok := q.gatewayName(o.Key); ok {
		t.Fatal("a revoked device is still a gateway")
	}
	q.Keys = keys
	q.Unlock()
	err := set("pc", "other.example.com")
	q.Lock()
	if _, ok := q.gatewayName(o.Key); err != nil || ok {
		t.Fatal("the old key works after a change of the domain", err)
	}
	q.Unlock()
	err = set("pc", "")
	q.Lock()
	if err != nil || q.gatewayOrder("pc") != nil {
		t.Fatal("still a gateway", err)
	}
	// Visitors of the public address come through the gateway: no direct one.
	q.Agents["pc"] = AgentSettings{Gateway: "main.example.com"}
	if d := q.directMains(); d != nil {
		t.Fatal("a gateway would talk to itself", d)
	}
}

func TestGatewayWaitsForDNS(t *testing.T) {
	q, _ := newQueue(t)
	q.chunkMaster = []byte("master")
	q.nodes["pc-session-0000000"] = presence{Node: Node{Name: "pc", Session: "pc-session-0000000", CanGateway: true}, IP: "203.0.113.9"}
	q.Agents = map[string]AgentSettings{"pc": {Gateway: "gw.invalid"}}
	q.checkGateways(time.Now(), "")
	q.Lock()
	c := q.edgeChecks["pc"]
	ready := q.gatewayOrder("pc").Ready
	q.Agents["pc"] = AgentSettings{Gateway: "gw.invalid", GatewayForce: true}
	forced := q.gatewayOrder("pc").Ready
	q.Unlock()
	if c.Host != "gw.invalid" || c.Want != "203.0.113.9" || c.Ready || c.Open || ready || !forced {
		t.Fatalf("%+v %v %v", c, ready, forced)
	}
	for ip, want := range map[string]string{"192.168.1.5": "", "100.64.3.3": "", "127.0.0.1": "", "8.8.8.8": "8.8.8.8", "x": ""} {
		if publicIP(ip) != want {
			t.Error(ip, publicIP(ip))
		}
	}
}

func TestGatewayCertificateNames(t *testing.T) {
	g := newGateway([]string{"https://main.example.com"}, "k", time.Minute)
	g.url = "https://gw.example.com"
	g.install("", gatewayTable{Domain: "apps.example.com", Domains: []Domain{{Name: "shop.example", Verified: true, Routes: []Route{{Prefix: "/", Project: "p"}}}},
		Projects: []Project{{ID: "p", Name: "shop", Production: "d"}}}, time.Now())
	for name, want := range map[string]bool{"gw.example.com": true, "shop.example": true, "shop.apps.example.com": true, "other.apps.example.com": false, "evil.example": false, "": false} {
		if got := g.allowsName(context.Background(), name) == nil; got != want {
			t.Error(name, got)
		}
	}
}

// Main sees the visitor's address behind any proxies, but only from a gateway.
func TestGatewayTellsTheVisitor(t *testing.T) {
	q, _ := newQueue(t)
	q.gatewayKey = "secret"
	ask := func(key, client string) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "198.51.100.1:5"
		r.Header.Set(gatewayKeyHeader, key)
		r.Header.Set(gatewayClientHeader, client)
		q.fromGateway(r)
		if r.Header.Get(gatewayClientHeader)+r.Header.Get(gatewayKeyHeader) != "" {
			t.Error("headers went on")
		}
		return remoteAddr(r)
	}
	if a := ask("secret", "203.0.113.7"); a != "203.0.113.7" {
		t.Error(a)
	}
	if a := ask("wrong", "203.0.113.7"); a != "198.51.100.1" {
		t.Error("anyone can name an address:", a)
	}
	if a := ask("secret", "127.0.0.1"); a != "198.51.100.1" {
		t.Error("a visitor became local:", a)
	}
}

func TestGatewayRunnerReportsPorts(t *testing.T) {
	l := httptest.NewServer(http.NotFoundHandler())
	defer l.Close()
	addr := l.Listener.Addr().String()
	t.Setenv("ORBITA_GATEWAY_HTTPS", addr)
	var r gatewayRunner
	r.follow(&gatewayOrder{Host: "gw.example.com", Key: "k"}, "http://127.0.0.1:1")
	if s := r.report(); s.State != "wait" || s.Host != "gw.example.com" {
		t.Fatal(s)
	}
	r.follow(&gatewayOrder{Host: "gw.example.com", Key: "k", Ready: true}, "http://127.0.0.1:1")
	for i := 0; i < 50 && r.report().State != "busy"; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if s := r.report(); s.State != "busy" || s.Detail != addr {
		t.Fatal(s)
	}
	r.follow(nil, "")
	if s := r.report(); s != (gatewayStatus{}) {
		t.Fatal(s)
	}
	dir, err := certificateDir(filepath.Join(t.TempDir(), "c"))
	if info, e := os.Stat(dir); err != nil || e != nil || !info.IsDir() {
		t.Fatal(err, e)
	}
}
