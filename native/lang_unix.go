//go:build !windows

package main

// userLanguage: elsewhere the environment has already told.
func userLanguage() string { return "" }
