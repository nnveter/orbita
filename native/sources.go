package main

// The code of earlier tasks. Text written in the panel comes back into the
// editor; programs and archives can be reused or replaced.

import (
	"io"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxEditable = 1 << 20

// taskSource is the program of a task for the editor.
type taskSource struct {
	File, Command, Editor string
	Size                  int64
	// Text is empty with Binary: a file the editor cannot show.
	Text   string `json:",omitempty"`
	Binary bool   `json:",omitempty"`
	// Gone: Main no longer keeps the program.
	Gone bool `json:",omitempty"`
	// Files are the others of the program, those for some systems under
	// their name.
	Files []codeFile `json:",omitempty"`
}

// editorOf guesses the language of a script by its name.
func editorOf(file string) string {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".py":
		return "py"
	case ".js", ".mjs", ".cjs":
		return "js"
	case ".ts", ".mts":
		return "ts"
	case ".go":
		return "go"
	case ".rb":
		return "rb"
	case ".php":
		return "php"
	case ".sh":
		return "sh"
	case ".ps1":
		return "ps1"
	}
	return ""
}

// sourceOf returns the program of a task. The caller checks the rights. It
// takes the lock.
func (q *queue) sourceOf(j Job) (any, error) {
	if j.Kind != "program" && j.Kind != "wasm" {
		return nil, bad("У этой задачи нет собственного кода")
	}
	s := taskSource{File: j.File, Command: j.Command, Editor: j.Editor}
	if s.Editor == "" {
		s.Editor = editorOf(j.File)
	}
	rd, size, err := q.openModule(j.Module)
	if err != nil {
		s.Gone = true
		return s, nil
	}
	defer rd.Close()
	s.Size = size
	if j.Kind == "wasm" || size > maxEditable || s.Editor == "" {
		s.Binary = true
		return s, nil
	}
	b, err := io.ReadAll(io.LimitReader(rd, maxEditable))
	if err != nil {
		return nil, err
	}
	if j.Entry != "" {
		b, s.Files = unpackCode(b, j)
		s.File = path.Base(j.Entry)
	}
	if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		s.Binary = true
		return s, nil
	}
	s.Text = strings.TrimPrefix(string(b), byteMark)
	return s, nil
}

// sourceHidden tells whether a user may run a task without seeing its code.
// Called with q locked.
func (q *queue) sourceHidden(j Job, viewer string) bool { return q.templateHidden(j.Template, viewer) }

// withoutSource removes the code and secrets of a task from its details for
// someone who may only look at the task.
func (q *queue) withoutSource(out any, viewer string) any {
	hide := func(j *Job) {
		j.Doc = ""
		if j.Owner == viewer && !q.sourceHidden(*j, viewer) {
			return
		}
		j.Command, j.Args, j.Files, j.Env, j.Setup, j.Module = "", nil, nil, hideValues(j.Env), "", ""
	}
	switch v := out.(type) {
	case Job:
		hide(&v)
		return v
	case runningJob:
		hide(&v.Job)
		return v
	case GroupView:
		hide(&v.Job)
		return v
	}
	return out
}
