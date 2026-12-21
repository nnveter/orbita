package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTOTPVectors(t *testing.T) {
	// RFC 6238, SHA-1, the last six digits of the eight-digit values.
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		if got := totpCode(secret, unix/30); got != want {
			t.Fatalf("t=%d: %s, want %s", unix, got, want)
		}
	}
	now := time.Unix(1111111109, 0)
	if totpMatch(secret, "081804", now, 0) == 0 || totpMatch(secret, "081804", now.Add(30*time.Second), 0) == 0 {
		t.Fatal("current and previous step must match")
	}
	if totpMatch(secret, "081804", now.Add(90*time.Second), 0) != 0 {
		t.Fatal("an old code matched")
	}
	if totpMatch(secret, "081804", now, now.Unix()/30) != 0 {
		t.Fatal("a used step matched again")
	}
}

func TestQRMatrix(t *testing.T) {
	for text, size := range map[string]int{"hello": 21, strings.Repeat("x", 100): 41, strings.Repeat("y", 200): 57} {
		m, err := qrMatrix(text)
		if err != nil || len(m) != size {
			t.Fatal(len(text), len(m), err)
		}
	}
	if _, err := qrMatrix(strings.Repeat("z", 300)); err == nil {
		t.Fatal("too long text encoded")
	}
}

func TestInstallerHealthWithTwoStep(t *testing.T) {
	q, _ := newQueue(t)
	q.Security.TOTP = "configured"
	q.refreshAuth()
	for _, backend := range []string{"JSON", "PostgreSQL"} {
		if backend == "PostgreSQL" {
			q.pg = &postgresStore{}
		}
		w := httptest.NewRecorder()
		q.api("admin", "worker").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var data map[string]string
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil || len(data) != 2 || data["Version"] != version || data["Database"] != backend {
			t.Fatal("invalid installer response", w.Code)
		}
	}
}

func TestAdminTwoStep(t *testing.T) {
	q, _ := newQueue(t)
	s := httptest.NewServer(q.api("admin-key", "worker-key-worker-key-worker-key"))
	defer s.Close()
	call := func(path, key string, body any) (int, map[string]any, http.Header) {
		b, _ := json.Marshal(body)
		r, _ := http.NewRequest("POST", s.URL+path, bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		out := map[string]any{}
		json.Unmarshal(raw, &out)
		if res.StatusCode != 200 {
			out["error"] = string(raw)
		}
		return res.StatusCode, out, res.Header
	}
	code := func(at time.Time) string {
		q.Lock()
		defer q.Unlock()
		secret, _ := b32.DecodeString(q.seal.open(q.Security.TOTP))
		return totpCode(secret, at.Unix()/totpPeriod)
	}

	// Off: the key works, a token can be issued, the setup starts.
	if st, _, _ := call("/status", "admin-key", nil); st != 200 {
		t.Fatal("admin key before 2FA", st)
	}
	_, tok, _ := call("/auth/token-create", "admin-key", map[string]string{"Name": "CI"})
	token, _ := tok["Token"].(string)
	if !strings.HasPrefix(token, "ot_") {
		t.Fatal("token", tok)
	}
	st, setup, _ := call("/auth/setup", "admin-key", nil)
	if st != 200 || !strings.HasPrefix(setup["URI"].(string), "otpauth://totp/") || !strings.HasPrefix(setup["QR"].(string), "<svg") {
		t.Fatal("setup", st, setup)
	}
	secret, _ := b32.DecodeString(strings.ReplaceAll(setup["Secret"].(string), " ", ""))
	if st, _, _ := call("/auth/enable", "admin-key", map[string]string{"Code": "000000"}); st != 400 {
		t.Fatal("wrong code enabled 2FA", st)
	}
	now := time.Now()
	st, on, _ := call("/auth/enable", "admin-key", map[string]string{"Code": totpCode(secret, now.Unix()/totpPeriod)})
	if st != 200 || len(on["Recovery"].([]any)) != recoveryCount {
		t.Fatal("enable", st, on)
	}
	session := on["Token"].(string)

	// On: the bare key is refused everywhere with a hint, the session and the token work.
	st, _, h := call("/status", "admin-key", nil)
	if st != 401 || h.Get("X-Orbita-2FA") != "required" {
		t.Fatal("bare key after 2FA", st)
	}
	if st, _, _ := call("/hosting/whoami", "admin-key", nil); st != 401 {
		t.Fatal("whoami with the bare key", st)
	}
	r, _ := http.NewRequest("PROPFIND", s.URL+"/dav/", nil)
	r.SetBasicAuth("admin", "admin-key")
	if res, _ := http.DefaultClient.Do(r); res.StatusCode != 401 {
		t.Fatal("WebDAV with the bare key", res.StatusCode)
	}
	r, _ = http.NewRequest("PROPFIND", s.URL+"/dav/", nil)
	r.SetBasicAuth("admin", token)
	r.Header.Set("Depth", "0")
	if res, _ := http.DefaultClient.Do(r); res.StatusCode != 207 {
		t.Fatal("WebDAV with a token", res.StatusCode)
	}
	for _, k := range []string{session, token} {
		if st, _, _ := call("/status", k, nil); st != 200 {
			t.Fatal("status with", k[:3], st)
		}
	}
	if st, _, _ := call("/auth/token-create", token, map[string]string{"Name": "x"}); st != 403 {
		t.Fatal("a token manages security", st)
	}

	// Login: the code is needed, used once; wrong codes are throttled.
	if st, _, _ := call("/auth/login", "admin-key", map[string]string{"Code": "123"}); st != 401 {
		t.Fatal("login without a code", st)
	}
	c := code(now.Add(totpPeriod * time.Second))
	st, in, _ := call("/auth/login", "admin-key", map[string]string{"Code": c})
	if st != 200 {
		t.Fatal("login", st, in)
	}
	if st, _, _ := call("/status", in["Token"].(string), nil); st != 200 {
		t.Fatal("new session", st)
	}
	if st, _, _ := call("/auth/login", "admin-key", map[string]string{"Code": c}); st != 401 {
		t.Fatal("a code was accepted twice", st)
	}
	if st, _, _ := call("/auth/login", "wrong-key", map[string]string{"Code": c}); st != 401 {
		t.Fatal("wrong key", st)
	}
	rec := on["Recovery"].([]any)[0].(string)
	if st, out, _ := call("/auth/login", "admin-key", map[string]string{"Code": strings.ToUpper(rec)}); st != 200 || out["RecoveryLeft"].(float64) != recoveryCount-1 {
		t.Fatal("recovery code", st, out)
	}
	if st, _, _ := call("/auth/login", "admin-key", map[string]string{"Code": rec}); st != 401 {
		t.Fatal("a recovery code was accepted twice", st)
	}
	for range codeAttempts {
		call("/auth/login", "admin-key", map[string]string{"Code": "000001"})
	}
	if st, _, _ := call("/auth/login", "admin-key", map[string]string{"Code": code(time.Now())}); st != http.StatusTooManyRequests {
		t.Fatal("not throttled", st)
	}
	q.Lock()
	q.codeFails = nil
	q.Unlock()

	// Signing out everywhere ends other sessions and keeps the caller's.
	st, out, _ := call("/auth/logout-all", session, nil)
	if st != 200 {
		t.Fatal("logout-all", st, out)
	}
	if st, _, _ := call("/status", session, nil); st != 401 {
		t.Fatal("old session after logout-all", st)
	}
	session = out["Token"].(string)

	// Sessions survive a restart of Main and die with another admin key.
	q2, err := openQueue(q.file)
	if err != nil {
		t.Fatal(err)
	}
	if !q2.admits(session, "admin-key") || q2.admits(session, "other-key") || q2.admits("admin-key", "admin-key") {
		t.Fatal("state after restart")
	}

	// Turning it off needs a code.
	if st, _, _ := call("/auth/disable", session, map[string]string{"Code": "000000"}); st != 400 {
		t.Fatal("disabled without a code", st)
	}
	if st, out, _ := call("/auth/disable", session, map[string]string{"Code": on["Recovery"].([]any)[1].(string)}); st != 200 {
		t.Fatal("disable", st, out)
	}
	if st, _, _ := call("/status", "admin-key", nil); st != 200 {
		t.Fatal("admin key after 2FA is off", st)
	}
}
