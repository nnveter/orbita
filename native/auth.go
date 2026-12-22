package main

// Two-step login: a 6-digit code from an authenticator app (TOTP, RFC 6238)
// on top of the key. With it on, the key alone opens nothing: the panel
// trades key and code for a session, and scripts use access tokens created
// in the panel. The owner of the admin key and every invited user have a
// factor, sessions and tokens of their own.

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

// AdminSecurity is the second factor and access tokens of the owner or of
// a user.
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

// pendingFactor waits for the first code from the app.
type pendingFactor struct {
	secret []byte
	until  time.Time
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

// refuse answers 401; for a bare key it explains what is missing.
func (q *queue) refuse(w http.ResponseWriter, r *http.Request, admin, text string) {
	if q.needsCode(bearer(r), admin) || codeMissing(r) {
		w.Header().Set("X-Orbita-2FA", "required")
		http.Error(w, "Включён вход с кодом подтверждения: войдите в панели с кодом из приложения-аутентификатора или используйте токен доступа (его можно создать в разделе «Безопасность» или «Мой доступ»)", http.StatusUnauthorized)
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
func (q *queue) checkCode(sec AdminSecurity, code string, now time.Time) (AdminSecurity, bool) {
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

// throttled: too many wrong codes recently for this person, "" is the owner.
// Called with q locked.
func (q *queue) throttled(id string, now time.Time) bool {
	left := slices.DeleteFunc(q.codeFails[id], func(t time.Time) bool { return now.Sub(t) > 5*time.Minute })
	if len(left) == 0 {
		delete(q.codeFails, id)
	} else {
		q.codeFails[id] = left
	}
	return len(left) >= codeAttempts
}

func (q *queue) codeFailed(id string, now time.Time) {
	if q.codeFails == nil {
		q.codeFails = map[string][]time.Time{}
	}
	q.codeFails[id] = append(q.codeFails[id], now)
}

/* Users */

// userSession signs expiry, epoch, a nonce and the user's ID. The prefix
// inside the signature keeps it apart from the owner's sessions.
func (q *queue) userSession(t *Tenant, admin string, now time.Time) (string, time.Time) {
	exp := now.Add(sessionTTL)
	p := make([]byte, 20, 20+len(t.ID))
	binary.BigEndian.PutUint64(p, uint64(exp.Unix()))
	binary.BigEndian.PutUint32(p[8:], t.Security.Epoch)
	rand.Read(p[12:])
	p = append(p, t.ID...)
	return "us_" + hex.EncodeToString(p) + "_" + hex.EncodeToString(sessionMAC(admin, append([]byte("user:"), p...))), exp
}

// credential is how a user proved who they are.
type credential int

const (
	byKey     credential = iota // the key, enough without two-step login
	byBareKey                   // the key, but a code is required
	bySession
	byToken
)

// userBy finds the user of a key, session or access token. A caller must
// refuse byBareKey. Called with q locked.
func (q *queue) userBy(key, admin string, now time.Time) (*Tenant, credential) {
	if key == "" || len(key) > 256 {
		return nil, byKey
	}
	if rest, ok := strings.CutPrefix(key, "us_"); ok {
		body, sig, _ := strings.Cut(rest, "_")
		p, err1 := hex.DecodeString(body)
		mac, err2 := hex.DecodeString(sig)
		if err1 != nil || err2 != nil || len(p) <= 20 || !hmac.Equal(mac, sessionMAC(admin, append([]byte("user:"), p...))) {
			return nil, bySession
		}
		t := q.tenant(string(p[20:]))
		if t == nil || int64(binary.BigEndian.Uint64(p)) <= now.Unix() || binary.BigEndian.Uint32(p[8:]) != t.Security.Epoch {
			return nil, bySession
		}
		return t, bySession
	}
	h := digest([]byte(key))
	same := func(a string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(h)) == 1 }
	for i := range q.Tenants {
		t := &q.Tenants[i]
		if strings.HasPrefix(key, "ot_") {
			if slices.ContainsFunc(t.Security.Tokens, func(x AdminToken) bool { return same(x.Hash) }) {
				return t, byToken
			}
		} else if same(t.Key) {
			if t.Security.TOTP != "" {
				return t, byBareKey
			}
			return t, byKey
		}
	}
	return nil, byKey
}

func securityView(sec AdminSecurity) map[string]any {
	tokens := []map[string]any{}
	for _, t := range sec.Tokens {
		tokens = append(tokens, map[string]any{"ID": t.ID, "Name": t.Name, "Created": t.Created})
	}
	return map[string]any{"TwoFactor": sec.TOTP != "", "Since": sec.Since, "RecoveryLeft": len(sec.Recovery), "Tokens": tokens}
}

// totpURI is what the authenticator app reads from the QR code.
func (q *queue) totpURI(secret string, t *Tenant) string {
	issuer := "Orbita"
	account := q.Settings.Name
	if t != nil {
		account = t.Name
	} else if account == "" {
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
	owner := q.interactive(key, admin)
	var id string // the user, empty for the owner
	if !owner && !sameKey(key, admin) {
		q.Lock()
		t, how := q.userBy(key, admin, now)
		if t != nil {
			id = t.ID
			setActor(r, t.Name)
			markCode(r, how == byBareKey)
		}
		q.Unlock()
		switch {
		case t == nil && !(strings.HasPrefix(key, "ot_") && q.admits(key, admin)):
			q.deny(r)
			http.Error(w, "Неверный ключ", 401)
			return
		case t == nil || how == byToken:
			http.Error(w, "Токен доступа не управляет безопасностью: войдите в панель", http.StatusForbidden)
			return
		case path == "login" && how != byKey && how != byBareKey:
			http.Error(w, "Для входа нужен ключ", 401)
			return
		case path != "login" && how == byBareKey:
			q.refuse(w, r, admin, "Неверный ключ")
			return
		}
	} else if !owner && path != "login" {
		q.refuse(w, r, admin, "Неверный ключ")
		return
	}
	if path == "login" && id == "" && !sameKey(key, admin) {
		q.deny(r)
		http.Error(w, "Неверный ключ", 401)
		return
	}
	q.Lock()
	defer q.Unlock()
	t := q.tenant(id)
	if id != "" && t == nil {
		http.Error(w, "Неверный ключ", 401)
		return
	}
	if path == "login" {
		q.login(w, r, in.Code, admin, t, now)
		return
	}
	out, err := q.securityAction(r, path, in.Code, in.Name, in.ID, key, admin, t, now)
	writeReply(w, out, err)
}

// security returns the login settings of a user, or the owner's for nil.
func (q *queue) security(t *Tenant) AdminSecurity {
	if t == nil {
		return q.Security
	}
	return t.Security
}

// saveSecurity stores them. Called with q locked.
func (q *queue) saveSecurity(t *Tenant, sec AdminSecurity) error {
	db := q.database
	if t == nil {
		db.Security = sec
	} else {
		db.Tenants = slices.Clone(q.Tenants)
		for i := range db.Tenants {
			if db.Tenants[i].ID == t.ID {
				db.Tenants[i].Security = sec
			}
		}
	}
	if err := q.save(db); err != nil {
		return err
	}
	q.refreshAuth()
	return nil
}

// sessionFor opens a session of the owner (nil) or a user. Called with q
// locked; the user's record is read again, as it may just have changed.
func (q *queue) sessionFor(t *Tenant, admin string, now time.Time) (string, time.Time) {
	if t == nil {
		return q.newSession(admin, now)
	}
	return q.userSession(q.tenant(t.ID), admin, now)
}

// login trades a key and a code for a session. Called with q locked.
func (q *queue) login(w http.ResponseWriter, r *http.Request, code, admin string, t *Tenant, now time.Time) {
	id := ""
	if t != nil {
		id = t.ID
	}
	sec := q.security(t)
	left := len(sec.Recovery)
	if sec.TOTP != "" {
		if q.throttled(id, now) {
			http.Error(w, "Слишком много неверных кодов. Повторите через несколько минут.", http.StatusTooManyRequests)
			return
		}
		next, ok := q.checkCode(sec, code, now)
		if !ok {
			q.codeFailed(id, now)
			q.record(r, "denied", "/auth/login", "", "неверный код подтверждения")
			http.Error(w, "Неверный код подтверждения", 401)
			return
		}
		if err := q.saveSecurity(t, next); err != nil {
			writeReply(w, nil, err)
			return
		}
		detail := ""
		if len(next.Recovery) < left {
			detail = "по резервному коду"
		}
		left = len(next.Recovery)
		q.record(r, "login", "", "", detail)
	}
	token, exp := q.sessionFor(t, admin, now)
	writeReply(w, map[string]any{"Token": token, "Expires": exp.Unix(), "RecoveryLeft": left}, nil)
}

// securityAction changes the login settings of the owner (t is nil) or of a
// user. Called with q locked.
func (q *queue) securityAction(r *http.Request, path, code, name, id, key, admin string, t *Tenant, now time.Time) (any, error) {
	sec, who := q.security(t), ""
	if t != nil {
		who = t.ID
	}
	sec.Recovery = slices.Clone(sec.Recovery)
	sec.Tokens = slices.Clone(sec.Tokens)
	on := sec.TOTP != ""
	// verify checks a code for an action that weakens or replaces the factor.
	verify := func() error {
		if q.throttled(who, now) {
			return bad("Слишком много неверных кодов. Повторите через несколько минут.")
		}
		next, ok := q.checkCode(sec, code, now)
		if !ok {
			q.codeFailed(who, now)
			return bad("Неверный код подтверждения")
		}
		sec = next
		return nil
	}
	commit := func(action, detail string, out any) (any, error) {
		if err := q.saveSecurity(t, sec); err != nil {
			return nil, err
		}
		q.record(r, action, "", name, detail)
		return out, nil
	}
	switch path {
	case "state":
		return securityView(sec), nil
	case "setup":
		if on {
			return nil, bad("Вход с кодом уже включён")
		}
		secret := make([]byte, 20)
		rand.Read(secret)
		if q.pendingTOTP == nil {
			q.pendingTOTP = map[string]pendingFactor{}
		}
		q.pendingTOTP[who] = pendingFactor{secret, now.Add(pendingTTL)}
		s := b32.EncodeToString(secret)
		uri := q.totpURI(s, t)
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
		pending := q.pendingTOTP[who]
		if pending.secret == nil || now.After(pending.until) {
			return nil, bad("Срок настройки истёк, начните заново")
		}
		step := totpMatch(pending.secret, normCode(code), now, 0)
		if step == 0 {
			return nil, bad("Код не подошёл. Проверьте время на телефоне и введите текущий код.")
		}
		plain, digests := recoveryCodes()
		sec.TOTP, sec.Since, sec.LastStep, sec.Recovery = q.seal.seal(b32.EncodeToString(pending.secret)), now.Unix(), step, digests
		sec.Epoch++ // sessions opened with the bare key end
		delete(q.pendingTOTP, who)
		if _, err := commit("2fa-on", "", nil); err != nil {
			return nil, err
		}
		token, exp := q.sessionFor(t, admin, now)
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
		added := AdminToken{ID: strings.ToLower(rand.Text()[:10]), Name: name, Hash: digest([]byte(token)), Created: now.Unix()}
		sec.Tokens = append(sec.Tokens, added)
		return commit("token-create", "", map[string]any{"ID": added.ID, "Token": token})
	case "token-delete":
		i := slices.IndexFunc(sec.Tokens, func(x AdminToken) bool { return x.ID == id })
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
		if strings.HasPrefix(key, "os_") || strings.HasPrefix(key, "us_") {
			token, exp := q.sessionFor(t, admin, now)
			out["Token"], out["Expires"] = token, exp.Unix()
		}
		return out, nil
	}
	return nil, bad("Неизвестное действие")
}
