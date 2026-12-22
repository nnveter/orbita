package main

// WebDAV locks: who may change a file while someone else edits it. Kept in
// memory: they last an hour at most, and clients renew them.

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const davLockTime = time.Hour

type davLockInfo struct {
	owner, path, token, who string
	deep, shared            bool
	until                   time.Time
}

// covers reports whether the lock protects p.
func (l *davLockInfo) covers(owner, p string) bool {
	return l.owner == owner && (l.path == p || l.deep && under(p, l.path))
}

// locksOn lists live locks that protect p and, with below, anything inside.
// Called with q locked.
func (q *queue) locksOn(owner, p string, below bool, now time.Time) []*davLockInfo {
	var out []*davLockInfo
	for token, l := range q.davLocks {
		if now.After(l.until) {
			delete(q.davLocks, token)
			continue
		}
		if l.covers(owner, p) || below && l.owner == owner && under(l.path, p) {
			out = append(out, l)
		}
	}
	return out
}

type davCond struct {
	not         bool
	token, etag string
}
type davList struct {
	path  string // "" the requested one
	conds []davCond
}

// parseIf reads an If header: [<resource>] ([Not] <token> ["etag"] ...) ...
func parseIf(h string) (lists []davList, ok bool) {
	tag := ""
	for h = strings.TrimSpace(h); h != ""; h = strings.TrimSpace(h) {
		if rest, found := strings.CutPrefix(h, "<"); found {
			u, after, closed := strings.Cut(rest, ">")
			parsed, err := url.Parse(u)
			if !closed || err != nil {
				return nil, false
			}
			tag, h = parsed.Path, after
			continue
		}
		rest, found := strings.CutPrefix(h, "(")
		if !found {
			return nil, false
		}
		l := davList{path: tag}
		not := false
		for closed := false; !closed; {
			rest = strings.TrimSpace(rest)
			switch {
			case strings.HasPrefix(rest, ")"):
				closed, rest = true, rest[1:]
			case strings.HasPrefix(rest, "Not"):
				not, rest = true, rest[3:]
			case strings.HasPrefix(rest, "<"), strings.HasPrefix(rest, "["):
				end := map[byte]string{'<': ">", '[': "]"}[rest[0]]
				v, after, good := strings.Cut(rest[1:], end)
				if !good {
					return nil, false
				}
				c := davCond{not: not}
				if end == ">" {
					c.token = v
				} else {
					c.etag = v
				}
				l.conds, not, rest = append(l.conds, c), false, after
			default:
				return nil, false
			}
		}
		if len(l.conds) == 0 {
			return nil, false
		}
		lists, h = append(lists, l), rest
	}
	return lists, true
}

// davGuard checks the conditions of a request and the locks on the paths it
// changes; it returns the status to answer, 0 when the change may go on.
// Called with q locked.
func (q *queue) davGuard(r *http.Request, owner string, now time.Time, below bool, paths ...string) int {
	sent := map[string]bool{}
	if h := r.Header.Get("If"); h != "" {
		lists, ok := parseIf(h)
		if !ok {
			return http.StatusBadRequest
		}
		holds := false
		for _, l := range lists {
			p := paths[0]
			if l.path != "" {
				var valid bool
				if p, valid = davPath(l.path); !valid {
					continue
				}
			}
			all := true
			for _, c := range l.conds {
				good := false
				if c.token != "" {
					sent[c.token] = true
					lock := q.davLocks[c.token]
					good = lock != nil && now.Before(lock.until) && lock.covers(owner, p)
					// Main restarted and forgot its locks: editors that hold
					// one must still be able to save.
					if lock == nil && strings.HasPrefix(c.token, "opaquelocktoken:") && now.Sub(q.started) < davLockTime {
						good = true
					}
				} else if e, exists := q.davStat(owner, p); exists && !e.folder {
					good = s3ETag(e.file) == c.etag
				}
				all = all && good != c.not
			}
			holds = holds || all
		}
		if !holds {
			return http.StatusPreconditionFailed
		}
	}
	for _, p := range paths {
		shared, held := false, false
		for _, l := range q.locksOn(owner, p, below, now) {
			switch {
			case sent[l.token]:
				held = true
			case l.shared:
				shared = true
			default:
				return http.StatusLocked
			}
		}
		if shared && !held {
			return http.StatusLocked
		}
	}
	return 0
}

// dropLocks forgets locks of what was deleted or moved away.
func (q *queue) dropLocks(owner, p string) {
	for token, l := range q.davLocks {
		if l.owner == owner && under(l.path, p) {
			delete(q.davLocks, token)
		}
	}
}

func davTimeout(h string) time.Duration {
	for _, t := range strings.Split(h, ",") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(t), "Second-"); ok {
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				return min(time.Duration(n)*time.Second, davLockTime)
			}
		}
	}
	return davLockTime
}

func (l *davLockInfo) xml(now time.Time) string {
	scope, depth := "exclusive", "0"
	if l.shared {
		scope = "shared"
	}
	if l.deep {
		depth = "infinity"
	}
	return "<D:activelock><D:locktype><D:write/></D:locktype><D:lockscope><D:" + scope + "/></D:lockscope><D:depth>" + depth + "</D:depth>" + l.who +
		"<D:timeout>Second-" + strconv.Itoa(int(l.until.Sub(now).Seconds())) + "</D:timeout><D:locktoken><D:href>" + l.token + "</D:href></D:locktoken><D:lockroot><D:href>" +
		xmlText(davHref(l.path, false)) + "</D:href></D:lockroot></D:activelock>"
}

func xmlText(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// validXML reports whether a request body, if any, is well-formed.
func validXML(b []byte) bool {
	if len(strings.TrimSpace(string(b))) == 0 {
		return true
	}
	dec := xml.NewDecoder(strings.NewReader(string(b)))
	for {
		tok, err := dec.Token()
		if err != nil {
			return err.Error() == "EOF"
		}
		if t, ok := tok.(xml.StartElement); ok {
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" && a.Value == "" {
					return false // a prefix may not be bound to nothing
				}
			}
		}
	}
}
