package main

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
)

// TestPanelKeepsNodes: blocks that live data draws again go through put. A
// block written whole loses unfolded details, focus, typed text and running
// animations.
func TestPanelKeepsNodes(t *testing.T) {
	whole := regexp.MustCompile(`\.innerHTML\s*=[^=]\s*`)
	// Small pieces drawn once: icons, tooltips, menus, the entrance screens.
	once := []string{"$('theme')", "$('reveal')", "$('loginLead')", "$('appQR')", "w.innerHTML", "(n.innerHTML", "tip.innerHTML", "box.innerHTML = `<div class=\"mark\"", "el.innerHTML = '<span class=\"okText\"", "m.innerHTML", "o.innerHTML", "t.innerHTML"}
	files, err := fs.Glob(assets, "web/*.js")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		b, err := fs.ReadFile(assets, f)
		if err != nil {
			t.Fatal(err)
		}
	lines:
		for i, l := range strings.Split(string(b), "\n") {
			if !whole.MatchString(l) {
				continue
			}
			for _, x := range once {
				if strings.Contains(l, x) {
					continue lines
				}
			}
			t.Errorf("%s:%d: используйте put(): %s", path.Base(f), i+1, strings.TrimSpace(l))
		}
	}
}
