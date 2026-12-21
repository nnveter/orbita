package main

import "errors"

// execSelf is not used on Windows: the new agent runs as a child.
func execSelf(string) error { return errors.New("not on Windows") }
