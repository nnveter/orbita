package main

// Versions of plugins by SemVer 2.0 and the requirements manifests put on
// them: ">=1.10.1 <2", "^1.4", "~1.4.2 || 2.0.0".

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

type semver struct {
	major, minor, patch int
	pre                 string
}

var semverPattern = regexp.MustCompile(`^(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z.-]+)?$`)

func parseSemver(s string) (semver, bool) {
	m := semverPattern.FindStringSubmatch(s)
	if m == nil || len(s) > 100 {
		return semver{}, false
	}
	var v semver
	v.major, _ = strconv.Atoi(m[1])
	v.minor, _ = strconv.Atoi(m[2])
	v.patch, _ = strconv.Atoi(m[3])
	v.pre = m[4]
	for _, x := range strings.Split(v.pre, ".") {
		if len(x) > 1 && x[0] == '0' && allDigits(x) {
			return semver{}, false
		}
	}
	return v, true
}

// tagSemver reads the version of a tag: v1.2.0 and 1.2.0 are the same.
func tagSemver(tag string) (semver, bool) { return parseSemver(strings.TrimPrefix(tag, "v")) }

func allDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func (a semver) compare(b semver) int {
	for _, x := range [][2]int{{a.major, b.major}, {a.minor, b.minor}, {a.patch, b.patch}} {
		if x[0] != x[1] {
			return x[0] - x[1]
		}
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1 // a release follows its previews
	case b.pre == "":
		return -1
	}
	x, y := strings.Split(a.pre, "."), strings.Split(b.pre, ".")
	for i := range min(len(x), len(y)) {
		if x[i] == y[i] {
			continue
		}
		n, m := allDigits(x[i]), allDigits(y[i])
		switch {
		case n && m:
			if len(x[i]) != len(y[i]) {
				return len(x[i]) - len(y[i])
			}
		case n:
			return -1
		case m:
			return 1
		}
		return strings.Compare(x[i], y[i])
	}
	return len(x) - len(y)
}

var rangeTerm = regexp.MustCompile(`^(>=|<=|>|<|=|==|\^|~)?\s*v?(\d{1,9})(?:\.(\d{1,9}))?(?:\.(\d{1,9}))?(-[0-9A-Za-z.-]+)?$`)
var rangeSpace = regexp.MustCompile(`(>=|<=|>|<|==|=|\^|~)\s+`)

var errVersionRange = errors.New("требование к версии вида «>=1.10.1», «^1.4» или «>=1.10 <2»")

// semverFits tells whether v meets a requirement. An empty one fits all.
func semverFits(v semver, want string) (bool, error) {
	if strings.TrimSpace(want) == "" {
		return true, nil
	}
	if len(want) > 200 {
		return false, errVersionRange
	}
	fits := false
	for _, one := range strings.Split(want, "||") {
		terms := strings.FieldsFunc(rangeSpace.ReplaceAllString(one, "$1"), func(r rune) bool { return r == ' ' || r == ',' })
		if len(terms) == 0 {
			return false, errVersionRange
		}
		all := true
		for _, t := range terms {
			m := rangeTerm.FindStringSubmatch(t)
			if m == nil {
				return false, errVersionRange
			}
			var low semver
			low.major, _ = strconv.Atoi(m[2])
			low.minor, _ = strconv.Atoi(m[3])
			low.patch, _ = strconv.Atoi(m[4])
			low.pre = strings.TrimPrefix(m[5], "-")
			// The first version past what a short or caret form covers.
			next := semver{major: low.major + 1}
			switch {
			case m[1] == "^" && low.major == 0 && low.minor > 0, m[1] != "^" && m[3] != "":
				next = semver{major: low.major, minor: low.minor + 1}
			case m[1] == "^" && low.major == 0 && m[4] != "":
				next = semver{patch: low.patch + 1}
			}
			c := v.compare(low)
			switch m[1] {
			case ">=":
				all = all && c >= 0
			case "<=":
				all = all && (c <= 0 || m[4] == "" && v.compare(next) < 0)
			case ">":
				all = all && c > 0 && (m[4] != "" || v.compare(next) >= 0)
			case "<":
				all = all && c < 0
			case "^", "~":
				all = all && c >= 0 && v.compare(next) < 0
			default:
				if m[4] == "" {
					all = all && c >= 0 && v.compare(next) < 0
				} else {
					all = all && c == 0
				}
			}
		}
		fits = fits || all
	}
	return fits, nil
}
