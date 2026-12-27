package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// readSystemPath adds folders that installers have put on PATH since the
// agent started: a running program does not see them by itself.
func readSystemPath() {
	have := filepath.SplitList(os.Getenv("PATH"))
	known := func(dir string) bool {
		return slices.ContainsFunc(have, func(x string) bool {
			return strings.EqualFold(strings.TrimRight(x, `\`), strings.TrimRight(dir, `\`))
		})
	}
	n := len(have)
	for _, x := range []struct {
		root registry.Key
		path string
	}{{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`}, {registry.CURRENT_USER, `Environment`}} {
		k, err := registry.OpenKey(x.root, x.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		text, _, err := k.GetStringValue("Path")
		k.Close()
		if err != nil {
			continue
		}
		if full, err := registry.ExpandString(text); err == nil {
			text = full
		}
		for _, dir := range filepath.SplitList(text) {
			if filepath.IsAbs(dir) && !known(dir) {
				have = append(have, dir)
			}
		}
	}
	if len(have) > n {
		os.Setenv("PATH", strings.Join(have, string(os.PathListSeparator)))
	}
}
