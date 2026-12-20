package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDomainHelpers(t *testing.T) {
	for in, want := range map[string]string{"example.com": "www.example.com", "www.example.com": "example.com", "app.example.com": "www.app.example.com", "www.com": ""} {
		if got := pairDomain(in); got != want {
			t.Errorf("pairDomain(%s) = %q", in, got)
		}
	}
	cases := []struct{ name, main, kind, host, value string }{
		{"example.com", "cluster.example.net", "A", "@", "203.0.113.5"},
		{"api.example.com", "cluster.example.net", "CNAME", "api", "cluster.example.net"},
		{"a.b.example.com", "203.0.113.9", "A", "a.b", "203.0.113.9"},
	}
	for _, c := range cases {
		k, h, v := dnsRecord(c.name, c.main, []string{"203.0.113.5"})
		if k != c.kind || h != c.host || v != c.value {
			t.Errorf("%s: %s %s %s", c.name, k, h, v)
		}
	}
}

func TestWWWRedirectAndRemoval(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin", "worker"))
	defer s.Close()
	site := zipOf(t, map[string]string{"index.html": "hi"})
	var created map[string]string
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "create", Name: "site", Kind: "static", Binary: site, File: "s.zip", Resources: Resources{0, 32}, Replicas: 1}, &created); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "domain-add", ID: created["ID"], Domain: "example.com", Prefix: "/", WWW: true}, &ok); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"example.com", "www.example.com"} {
		if err := projectCall(t, s.URL, "admin", projectRequest{Action: "domain-verify", ID: created["ID"], Domain: d, Force: true}, &ok); err != nil {
			t.Fatal(err)
		}
	}
	q.Lock()
	if len(q.Domains) != 2 || q.Domains[1].Redirect != "example.com" || q.projectUsage(q.Projects, q.Services, q.Domains, "").Domains != 1 {
		t.Fatal("the www twin redirects and is not counted", q.Domains)
	}
	q.Unlock()
	req, _ := http.NewRequest("GET", s.URL+"/docs?x=1", nil)
	req.Host = "www.example.com"
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != "https://example.com/docs?x=1" {
		t.Fatal("redirect", resp.StatusCode, resp.Header.Get("Location"))
	}
	var view hostingView
	hostingCall(t, s.URL, "admin", "state", nil, &view)
	if ds := view.Projects[0].Domains; len(ds) != 2 || ds[1].Redirect != "example.com" {
		t.Fatal("the project lists its redirect", ds)
	}
	// Removing the main domain removes its redirect as well.
	if err := projectCall(t, s.URL, "admin", projectRequest{Action: "domain-remove", ID: created["ID"], Domain: "example.com", Prefix: "/"}, &ok); err != nil {
		t.Fatal(err)
	}
	q.Lock()
	defer q.Unlock()
	if len(q.Domains) != 0 {
		t.Fatal("orphaned redirect left", q.Domains)
	}
}
