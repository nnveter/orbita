package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

func TestGatewaysShareCertificates(t *testing.T) {
	q, _ := newQueue(t)
	q.gatewayKey = strings.Repeat("g", 40)
	q.Domains = []Domain{{Name: "shop.example", Verified: true, Routes: []Route{{Prefix: "/", Project: "p"}}}}
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	open := func(key string) *sharedCache {
		g := newGateway([]string{s.URL}, key, time.Minute)
		g.state.Store(&gatewayState{origin: s.URL, until: time.Now().Add(time.Hour)})
		return &sharedCache{g, autocert.DirCache(t.TempDir())}
	}
	a, b, stranger := open(q.gatewayKey), open(q.gatewayKey), open(strings.Repeat("x", 40))
	ctx := context.Background()
	secret := []byte("-----BEGIN EC PRIVATE KEY-----")
	for _, name := range []string{"shop.example", "abc_-+http-01", "acme_account+key"} {
		if err := a.Put(ctx, name, secret); err != nil {
			t.Fatal(name, err)
		}
		if got, err := b.Get(ctx, name); err != nil || !bytes.Equal(got, secret) {
			t.Fatal(name, "not shared", err)
		}
	}
	if _, err := stranger.Get(ctx, "shop.example"); !errors.Is(err, autocert.ErrCacheMiss) {
		t.Fatal("a certificate went to a stranger", err)
	}
	// Nothing readable on the disk of Main, and a file fits only its name.
	files, _ := filepath.Glob(q.file + ".certificates/*")
	if len(files) != 3 {
		t.Fatal(files)
	}
	for _, f := range files {
		if raw, _ := os.ReadFile(f); bytes.Contains(raw, []byte("PRIVATE KEY")) {
			t.Fatal("a key lies open")
		}
	}
	raw, _ := os.ReadFile(q.certificateFile("shop.example"))
	os.WriteFile(q.certificateFile("evil.example"), raw, 0o600)
	if r, _ := q.certificateAction(certificateRequest{Op: "get", Name: "evil.example"}, time.Now()); r.OK {
		t.Fatal("a file under another name was accepted")
	}
	// Main is away: gateways go on with their copies; answers are not kept.
	b.g.state.Store(&gatewayState{})
	if got, err := b.Get(ctx, "shop.example"); err != nil || !bytes.Equal(got, secret) {
		t.Fatal("no copy", err)
	}
	if _, err := b.Get(ctx, "abc_-+http-01"); err == nil {
		t.Fatal("an answer was kept")
	}
	// Main lost its files: the next look gives the certificate back.
	b.g.state.Store(&gatewayState{origin: s.URL})
	os.RemoveAll(q.file + ".certificates")
	b.Get(ctx, "shop.example")
	if r, _ := q.certificateAction(certificateRequest{Op: "get", Name: "shop.example"}, time.Now()); !r.OK {
		t.Fatal("not restored")
	}
	for _, name := range []string{"../jobs", "a/b", "", strings.Repeat("a", 301)} {
		w := httptest.NewRecorder()
		q.gatewayCertificate(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"Op":"get","Name":"`+name+`"}`)))
		if w.Code != 400 {
			t.Error("accepted", name)
		}
	}
	// Answers do not pile up.
	old := q.certificateFile("old+token")
	os.WriteFile(old, []byte("x"), 0o600)
	os.Chtimes(old, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour))
	a.Put(ctx, "new+token", secret)
	if fileExists(old) {
		t.Error("an old answer stays")
	}
}

func TestOneGatewayAsksForACertificate(t *testing.T) {
	q, _ := newQueue(t)
	now := time.Now()
	do := func(op, gw string, at time.Time) bool {
		r, err := q.certificateAction(certificateRequest{Op: op, Name: "shop.example", Gateway: gw}, at)
		if err != nil {
			t.Fatal(err)
		}
		return r.OK
	}
	if !do("lease", "a", now) || do("lease", "b", now) || !do("lease", "a", now) {
		t.Fatal("two at once")
	}
	if do("release", "b", now); do("lease", "b", now) {
		t.Fatal("released by another")
	}
	if !do("lease", "b", now.Add(leaseIssue+time.Second)) {
		t.Fatal("a gateway that vanished blocks the name")
	}
	if do("release", "b", now); !do("lease", "a", now) {
		t.Fatal("not released")
	}
	q.certificateAction(certificateRequest{Op: "lease", Name: "shop.example", Gateway: "a", Hold: 600}, now)
	if do("lease", "b", now.Add(9*time.Minute)) || !do("lease", "b", now.Add(11*time.Minute)) {
		t.Fatal("a pause after a failure")
	}
}

// Visitors of a name whose certificate fails do not use up the attempts.
func TestFailedCertificatePauses(t *testing.T) {
	g := newGateway([]string{"http://127.0.0.1:1"}, "k", time.Minute)
	g.url = "https://gw.example.com"
	s := newIssuer(g, t.TempDir(), nil)
	now := time.Now()
	for _, want := range []time.Duration{time.Minute, 3 * time.Minute, 9 * time.Minute, 27 * time.Minute, time.Hour, time.Hour} {
		if s.keep("gw.example.com", errElsewhere, now); s.fails["gw.example.com"].pause != want {
			t.Fatal(s.fails)
		}
	}
	if _, err := s.certificate(&tls.ClientHelloInfo{ServerName: "gw.example.com"}); !errors.Is(err, errElsewhere) {
		t.Fatal(err)
	}
	if _, err := s.certificate(&tls.ClientHelloInfo{ServerName: "stranger.example"}); err == nil || errors.Is(err, errElsewhere) {
		t.Fatal(err)
	}
}

func TestSiteRecordsNameEveryGateway(t *testing.T) {
	q, _ := newQueue(t)
	q.Settings.PublicURL, q.mainIPs = "https://main.example.com", []string{"203.0.113.1"}
	if r := q.siteRecords("shop.example", nil); len(r) != 1 || r[0].Value != "203.0.113.1" || r[0].Gateway != "" {
		t.Fatal(r)
	}
	q.Agents = map[string]AgentSettings{"a": {Gateway: "gw1.example.com"}, "b": {Gateway: "gw2.example.com"}, "c": {Gateway: "gw3.example.com"}}
	q.edgeChecks = map[string]gatewayCheck{"a": {Host: "gw1.example.com", Open: true, DNS: []string{"203.0.113.11", "2001:db8::1"}}, "b": {Host: "gw2.example.com", Open: true, DNS: []string{"203.0.113.12"}}, "c": {Host: "gw3.example.com", DNS: []string{"203.0.113.13"}}}
	q.gateways = map[string]*gatewayInfo{"1": {Name: "a"}, "2": {Name: "b"}, "3": {Name: "c"}}
	r := q.siteRecords("www.shop.example", []string{"203.0.113.12"})
	if len(r) != 2 || r[0].Value != "203.0.113.11" || r[0].Found || !r[1].Found || r[1].Host != "www" || r[0].Type != "A" {
		t.Fatal(r)
	}
	q.gateways["1"].lost = true
	if r = q.siteRecords("shop.example", nil); len(r) != 1 || r[0].Value != "203.0.113.12" {
		t.Fatal("a gateway that is gone is still advised", r)
	}
}
