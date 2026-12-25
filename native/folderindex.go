package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// folderIndex is the tree of folders of every owner with the totals of each,
// so that a folder opens at once however many files lie elsewhere. It holds
// files that are neither deleted nor replaced, and follows every change
// (commitAll). It belongs to one q.Files slice; another one is the sign that
// it has to be made anew.
type folderIndex struct {
	of    []StoredFile
	roots map[string]*folderNode // by owner
}

type folderNode struct {
	size          int64
	count, chunks int // at any depth
	folders       map[string]*folderNode
	files         map[string]struct{} // IDs of those right here
}

// folderIndex returns an up to date index. Called with q locked.
func (q *queue) folderIndex() *folderIndex {
	if x := q.catalog.folders; x != nil && sameSlice(x.of, q.Files) {
		return x
	}
	q.catalog.folders = newFolderIndex(q.Files)
	return q.catalog.folders
}

func newFolderIndex(files []StoredFile) *folderIndex {
	x := &folderIndex{of: files, roots: map[string]*folderNode{}}
	for i := range files {
		x.add(&files[i])
	}
	return x
}

func (x *folderIndex) add(f *StoredFile) {
	if !f.live() {
		return
	}
	n := x.roots[f.Owner]
	if n == nil {
		n = &folderNode{}
		x.roots[f.Owner] = n
	}
	for rest := f.Name; ; {
		n.size += f.Size
		n.count++
		n.chunks += len(f.Chunks)
		name, more, deeper := strings.Cut(rest, "/")
		if !deeper {
			break
		}
		next := n.folders[name]
		if next == nil {
			next = &folderNode{}
			if n.folders == nil {
				n.folders = map[string]*folderNode{}
			}
			n.folders[strings.Clone(name)] = next
		}
		n, rest = next, more
	}
	if n.files == nil {
		n.files = map[string]struct{}{}
	}
	n.files[f.ID] = struct{}{}
}

func (x *folderIndex) remove(f *StoredFile) {
	if !f.live() {
		return
	}
	if n := x.roots[f.Owner]; n != nil && n.remove(f, f.Name) {
		delete(x.roots, f.Owner)
	}
}

// remove tells whether nothing is left.
func (n *folderNode) remove(f *StoredFile, rest string) bool {
	n.size -= f.Size
	n.count--
	n.chunks -= len(f.Chunks)
	if name, more, deeper := strings.Cut(rest, "/"); !deeper {
		delete(n.files, f.ID)
	} else if next := n.folders[name]; next != nil && next.remove(f, more) {
		delete(n.folders, name)
	}
	return n.count == 0
}

// verify is for the tests: the index followed every change.
func (x *folderIndex) verify() {
	if fresh := newFolderIndex(x.of); !reflect.DeepEqual(x.plain(), fresh.plain()) {
		panic("the index of folders went astray")
	}
}

func (x *folderIndex) plain() map[string]string {
	out := map[string]string{}
	var walk func(at string, n *folderNode)
	walk = func(at string, n *folderNode) {
		out[at] = fmt.Sprint(n.size, n.count, n.chunks, slices.Sorted(maps.Keys(n.files)))
		for name, f := range n.folders {
			walk(at+"/"+name, f)
		}
	}
	for owner, n := range x.roots {
		walk(owner+":", n)
	}
	return out
}

func (x *folderIndex) node(owner, folder string) *folderNode {
	n := x.roots[owner]
	for folder != "" && n != nil {
		name, rest, _ := strings.Cut(folder, "/")
		n, folder = n.folders[name], rest
	}
	return n
}

// folderScope is what a viewer sees of the files of an owner.
type folderScope struct {
	every bool // of every owner
	owner string
	path  string // a folder or a file, "" for all
}

// foldersSeen are the scopes of a section; none covers another.
func foldersSeen(section string, owner *string, grants []Grant) []folderScope {
	var out []folderScope
	if section != "shared" {
		if owner == nil {
			return []folderScope{{every: true}}
		}
		out = append(out, folderScope{owner: *owner})
	}
	if owner == nil || section == "" || section == "mine" {
		return out
	}
	for i, g := range grants {
		if g.Owner == *owner || slices.ContainsFunc(grants[:i], func(o Grant) bool { return o.Owner == g.Owner && o.Path == g.Path }) ||
			slices.ContainsFunc(grants, func(o Grant) bool { return o.Owner == g.Owner && o.Path != g.Path && under(g.Path, o.Path) }) {
			continue
		}
		out = append(out, folderScope{owner: g.Owner, path: g.Path})
	}
	return out
}

// list calls folder for the folders right in dir, perhaps several times for
// one name, and file for the files right there. find looks a file up by name.
func (x *folderIndex) list(dir string, scopes []folderScope, folder func(name string, n *folderNode), file func(id string), find func(owner, name string) *StoredFile) {
	all := func(owner string) {
		n := x.node(owner, dir)
		if n == nil {
			return
		}
		for name, f := range n.folders {
			folder(name, f)
		}
		for id := range n.files {
			file(id)
		}
	}
	for _, s := range scopes {
		switch {
		case s.every:
			for owner := range x.roots {
				all(owner)
			}
		case under(dir, s.path):
			all(s.owner)
		case under(s.path, dir):
			// Only a part of dir is shared: the folder on the way to it shows
			// what lies there.
			name, _, deeper := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(s.path, dir), "/"), "/")
			if n := x.node(s.owner, s.path); n != nil {
				folder(name, n)
			}
			if f := find(s.owner, s.path); f != nil { // the path may be that of a file
				if !deeper {
					file(f.ID)
				} else {
					folder(name, &folderNode{size: f.Size, count: 1, chunks: len(f.Chunks)})
				}
			}
		}
	}
}
