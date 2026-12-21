package main

// Two-step login for the administrator: a 6-digit code from an
// authenticator app (TOTP, RFC 6238) on top of the admin key. With it on,
// the key alone opens nothing: the panel trades key and code for a session,
// and scripts use access tokens created in the settings.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// AdminSecurity is the administrator's second factor and access tokens.
type AdminSecurity struct {
	TOTP     string `json:",omitempty"` // sealed base32 secret; empty: two-step login off
	Since    int64  `json:",omitempty"`
	LastStep int64  `json:",omitempty"` // a code is accepted once
	// Recovery keeps digests of unused one-time recovery codes.
	Recovery []string `json:",omitempty"`
	// Epoch: sessions issued before the last "sign out everywhere" are void.
	Epoch  uint32       `json:",omitempty"`
	Tokens []AdminToken `json:",omitempty"`
}

// AdminToken is an access token for scripts, the CLI, WebDAV and metrics.
type AdminToken struct {
	ID, Name, Hash string
	Created        int64
}

const (
	sessionTTL     = 12 * time.Hour
	totpPeriod     = 30
	pendingTTL     = 15 * time.Minute
	recoveryCount  = 10
	maxAdminTokens = 50
	codeAttempts   = 5 // wrong codes per 5 minutes
)

// authSnap is what each request checks, read without the lock.
type authSnap struct {
	twoFactor bool
	epoch     uint32
	tokens    map[string]bool // digests
}

// refreshAuth publishes the security settings. Called with q locked.
func (q *queue) refreshAuth() {
	s := &authSnap{twoFactor: q.Security.TOTP != "", epoch: q.Security.Epoch, tokens: map[string]bool{}}
	for _, t := range q.Security.Tokens {
		s.tokens[t.Hash] = true
	}
	q.authState.Store(s)
}

func (q *queue) auth() *authSnap {
	if s := q.authState.Load(); s != nil {
		return s
	}
	return &authSnap{}
}

func bearer(r *http.Request) string {
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return key
}

func sameKey(a, b string) bool {
	return a != "" && len(a) <= 256 && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// admits tells whether the key acts as the administrator: the admin key
// while two-step login is off, a session or an access token.
func (q *queue) admits(key, admin string) bool {
	if key == "" || len(key) > 256 {
		return false
	}
	s := q.auth()
	switch {
	case sameKey(key, admin):
		return !s.twoFactor
	case strings.HasPrefix(key, "os_"):
		return q.validSession(key, admin, time.Now())
	case strings.HasPrefix(key, "ot_"):
		return s.tokens[digest([]byte(key))]
	}
	return false
}

// interactive admits the administrator in person, not a script token:
// only they manage the second factor and tokens.
func (q *queue) interactive(key, admin string) bool {
	return strings.HasPrefix(key, "os_") && q.validSession(key, admin, time.Now()) || sameKey(key, admin) && !q.auth().twoFactor
}

// needsCode: the right admin key, but a code is required.
func (q *queue) needsCode(key, admin string) bool {
	return sameKey(key, admin) && q.auth().twoFactor
}

// refuse answers 401; for the bare admin key it explains what is missing.
func (q *queue) refuse(w http.ResponseWriter, r *http.Request, admin, text string) {
	if q.needsCode(bearer(r), admin) {
		w.Header().Set("X-Orbita-2FA", "required")
		http.Error(w, "Включён вход с кодом подтверждения: войдите в панели с кодом из приложения-аутентификатора или используйте токен доступа (Настройки → Безопасность)", http.StatusUnauthorized)
		return
	}
	q.deny(r)
	http.Error(w, text, http.StatusUnauthorized)
}

func sessionMAC(admin string, payload []byte) []byte {
	k := sha256.Sum256([]byte("orbita-session:" + admin))
	m := hmac.New(sha256.New, k[:])
	m.Write(payload)
	return m.Sum(nil)[:16]
}

// newSession signs expiry, epoch and a nonce with a key derived from the
// admin key, so sessions survive restarts and die with a new admin key.
func (q *queue) newSession(admin string, now time.Time) (string, time.Time) {
	exp := now.Add(sessionTTL)
	p := make([]byte, 20)
	binary.BigEndian.PutUint64(p, uint64(exp.Unix()))
	binary.BigEndian.PutUint32(p[8:], q.auth().epoch)
	rand.Read(p[12:])
	return "os_" + hex.EncodeToString(p) + "_" + hex.EncodeToString(sessionMAC(admin, p)), exp
}

func (q *queue) validSession(key, admin string, now time.Time) bool {
	body, sig, ok := strings.Cut(strings.TrimPrefix(key, "os_"), "_")
	p, err1 := hex.DecodeString(body)
	mac, err2 := hex.DecodeString(sig)
	if !ok || err1 != nil || err2 != nil || len(p) != 20 || !hmac.Equal(mac, sessionMAC(admin, p)) {
		return false
	}
	return int64(binary.BigEndian.Uint64(p)) > now.Unix() && binary.BigEndian.Uint32(p[8:]) == q.auth().epoch
}

func totpCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	h := m.Sum(nil)
	o := h[len(h)-1] & 15
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(h[o:])&0x7fffffff%1000000)
}

// totpMatch returns the time step of a valid code newer than after, 0 if
// none; a step of clock drift either way is allowed.
func totpMatch(secret []byte, code string, now time.Time, after int64) int64 {
	s := now.Unix() / totpPeriod
	for _, step := range []int64{s, s - 1, s + 1} {
		if step > after && hmac.Equal([]byte(totpCode(secret, step)), []byte(code)) {
			return step
		}
	}
	return 0
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func normCode(code string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "", " ", "").Replace(strings.TrimSpace(code)))
}

func recoveryCodes() (plain, digests []string) {
	for range recoveryCount {
		c := strings.ToLower(rand.Text()[:10])
		plain = append(plain, c[:5]+"-"+c[5:])
		digests = append(digests, digest([]byte(c)))
	}
	return
}

// checkCode accepts a 6-digit code or a recovery code and returns the
// updated security state to save. Called with q locked.
func (q *queue) checkCode(code string, now time.Time) (AdminSecurity, bool) {
	sec := q.Security
	sec.Recovery = slices.Clone(sec.Recovery)
	sec.Tokens = slices.Clone(sec.Tokens)
	c := normCode(code)
	if len(c) == 6 {
		secret, err := b32.DecodeString(q.seal.open(sec.TOTP))
		if err != nil || len(secret) == 0 {
			return sec, false
		}
		if step := totpMatch(secret, c, now, sec.LastStep); step != 0 {
			sec.LastStep = step
			return sec, true
		}
		return sec, false
	}
	h := digest([]byte(c))
	for i, d := range sec.Recovery {
		if len(c) == 10 && subtle.ConstantTimeCompare([]byte(d), []byte(h)) == 1 {
			sec.Recovery = slices.Delete(sec.Recovery, i, i+1)
			return sec, true
		}
	}
	return sec, false
}

// throttled: too many wrong codes recently. Called with q locked.
func (q *queue) throttled(now time.Time) bool {
	q.codeFails = slices.DeleteFunc(q.codeFails, func(t time.Time) bool { return now.Sub(t) > 5*time.Minute })
	return len(q.codeFails) >= codeAttempts
}

func (q *queue) securityView() map[string]any {
	tokens := []map[string]any{}
	for _, t := range q.Security.Tokens {
		tokens = append(tokens, map[string]any{"ID": t.ID, "Name": t.Name, "Created": t.Created})
	}
	return map[string]any{"TwoFactor": q.Security.TOTP != "", "Since": q.Security.Since, "RecoveryLeft": len(q.Security.Recovery), "Tokens": tokens}
}

// totpURI is what the authenticator app reads from the QR code.
func (q *queue) totpURI(secret string) string {
	issuer := "Orbita"
	account := q.Settings.Name
	if account == "" {
		account = "admin"
	}
	if utf8.RuneCountInString(account) > 24 {
		account = string([]rune(account)[:24])
	}
	return "otpauth://totp/" + url.PathEscape(issuer+":"+account) + "?secret=" + secret + "&issuer=" + issuer + "&algorithm=SHA1&digits=6&period=30"
}

// authAPI serves /auth/: login with a code, enrolment, recovery codes,
// access tokens and signing out everywhere.
func (q *queue) authAPI(w http.ResponseWriter, r *http.Request, admin string) {
	path := strings.TrimPrefix(r.URL.Path, "/auth/")
	if r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	var in struct{ Code, Name, ID string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&in); err != nil && err.Error() != "EOF" {
		http.Error(w, "Некорректный запрос", 400)
		return
	}
	key, now := bearer(r), time.Now()
	if path == "login" {
		if !sameKey(key, admin) {
			q.deny(r)
			http.Error(w, "Неверный ключ", 401)
			return
		}
		q.Lock()
		defer q.Unlock()
		if q.Security.TOTP != "" {
			if q.throttled(now) {
				http.Error(w, "Слишком много неверных кодов. Повторите через несколько минут.", http.StatusTooManyRequests)
				return
			}
			sec, ok := q.checkCode(in.Code, now)
			if !ok {
				q.codeFails = append(q.codeFails, now)
				q.record(r, "denied", "/auth/login", "", "неверный код подтверждения")
				http.Error(w, "Неверный код подтверждения", 401)
				return
			}
			db := q.database
			db.Security = sec
			if err := q.save(db); err != nil {
				writeReply(w, nil, err)
				return
			}
			q.refreshAuth()
			detail := ""
			if len(sec.Recovery) < len(q.Security.Recovery) {
				detail = "по резервному коду"
			}
			q.record(r, "login", "", "", detail)
		}
		token, exp := q.newSession(admin, now)
		writeReply(w, map[string]any{"Token": token, "Expires": exp.Unix(), "RecoveryLeft": len(q.Security.Recovery)}, nil)
		return
	}
	if !q.interactive(key, admin) {
		if strings.HasPrefix(key, "ot_") && q.admits(key, admin) {
			http.Error(w, "Токен доступа не управляет безопасностью: войдите в панель", http.StatusForbidden)
			return
		}
		q.refuse(w, r, admin, "Неверный ключ")
		return
	}
	q.Lock()
	defer q.Unlock()
	out, err := q.securityAction(r, path, in.Code, in.Name, in.ID, key, admin, now)
	writeReply(w, out, err)
}

// securityAction changes the administrator's security. Called with q
// locked.
func (q *queue) securityAction(r *http.Request, path, code, name, id, key, admin string, now time.Time) (any, error) {
	db := q.database
	sec := q.Security
	sec.Recovery = slices.Clone(sec.Recovery)
	sec.Tokens = slices.Clone(sec.Tokens)
	on := sec.TOTP != ""
	// verify checks a code for an action that weakens or replaces the factor.
	verify := func() error {
		if q.throttled(now) {
			return bad("Слишком много неверных кодов. Повторите через несколько минут.")
		}
		next, ok := q.checkCode(code, now)
		if !ok {
			q.codeFails = append(q.codeFails, now)
			return bad("Неверный код подтверждения")
		}
		sec = next
		return nil
	}
	commit := func(action, detail string, out any) (any, error) {
		db.Security = sec
		if err := q.save(db); err != nil {
			return nil, err
		}
		q.refreshAuth()
		q.record(r, action, "", name, detail)
		return out, nil
	}
	switch path {
	case "state":
		return q.securityView(), nil
	case "setup":
		if on {
			return nil, bad("Вход с кодом уже включён")
		}
		secret := make([]byte, 20)
		rand.Read(secret)
		q.pendingTOTP, q.pendingUntil = secret, now.Add(pendingTTL)
		s := b32.EncodeToString(secret)
		uri := q.totpURI(s)
		svg, err := qrSVG(uri)
		if err != nil {
			return nil, err
		}
		groups := []string{}
		for i := 0; i < len(s); i += 4 {
			groups = append(groups, s[i:min(i+4, len(s))])
		}
		return map[string]any{"Secret": strings.Join(groups, " "), "URI": uri, "QR": svg}, nil
	case "enable":
		if on {
			return nil, bad("Вход с кодом уже включён")
		}
		if q.pendingTOTP == nil || now.After(q.pendingUntil) {
			return nil, bad("Срок настройки истёк, начните заново")
		}
		step := totpMatch(q.pendingTOTP, normCode(code), now, 0)
		if step == 0 {
			return nil, bad("Код не подошёл. Проверьте время на телефоне и введите текущий код.")
		}
		plain, digests := recoveryCodes()
		sec.TOTP, sec.Since, sec.LastStep, sec.Recovery = q.seal.seal(b32.EncodeToString(q.pendingTOTP)), now.Unix(), step, digests
		sec.Epoch++ // sessions opened with the bare key end
		q.pendingTOTP = nil
		if _, err := commit("2fa-on", "", nil); err != nil {
			return nil, err
		}
		token, exp := q.newSession(admin, now)
		return map[string]any{"Recovery": plain, "Token": token, "Expires": exp.Unix()}, nil
	case "disable":
		if !on {
			return nil, bad("Вход с кодом не включён")
		}
		if err := verify(); err != nil {
			return nil, err
		}
		sec.TOTP, sec.Since, sec.LastStep, sec.Recovery = "", 0, 0, nil
		return commit("2fa-off", "", map[string]any{})
	case "recovery":
		if !on {
			return nil, bad("Вход с кодом не включён")
		}
		if err := verify(); err != nil {
			return nil, err
		}
		plain, digests := recoveryCodes()
		sec.Recovery = digests
		return commit("2fa-recovery", "", map[string]any{"Recovery": plain})
	case "token-create":
		name = strings.TrimSpace(name)
		if name == "" || utf8.RuneCountInString(name) > 64 || strings.ContainsAny(name, "<>\"'&\x00\n\r") {
			return nil, bad("Название токена — до 64 символов")
		}
		if len(sec.Tokens) >= maxAdminTokens {
			return nil, bad(fmt.Sprintf("Не более %d токенов", maxAdminTokens))
		}
		token := "ot_" + rand.Text() + rand.Text()
		t := AdminToken{ID: strings.ToLower(rand.Text()[:10]), Name: name, Hash: digest([]byte(token)), Created: now.Unix()}
		sec.Tokens = append(sec.Tokens, t)
		return commit("token-create", "", map[string]any{"ID": t.ID, "Token": token})
	case "token-delete":
		i := slices.IndexFunc(sec.Tokens, func(t AdminToken) bool { return t.ID == id })
		if i < 0 {
			return nil, bad("Токен не найден")
		}
		name = sec.Tokens[i].Name
		sec.Tokens = slices.Delete(sec.Tokens, i, i+1)
		return commit("token-delete", "", map[string]any{})
	case "logout-all":
		sec.Epoch++
		if _, err := commit("logout-all", "", nil); err != nil {
			return nil, err
		}
		out := map[string]any{}
		if strings.HasPrefix(key, "os_") {
			token, exp := q.newSession(admin, now)
			out["Token"], out["Expires"] = token, exp.Unix()
		}
		return out, nil
	}
	return nil, bad("Неизвестное действие")
}
