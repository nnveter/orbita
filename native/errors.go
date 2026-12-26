package main

import "errors"

// fieldError is a mistake in a request that belongs to one of its fields, so
// the panel shows it next to that field.
type fieldError struct{ Field, Text string }

func (e fieldError) Error() string { return e.Text }

func badAt(field, text string) error { return fieldError{field, text} }

// isBad tells a mistake of the sender, whose text may be shown, from a
// failure of Main.
func isBad(err error) bool {
	var b bad
	var f fieldError
	var l limitError
	var s specErrors
	var g ghError
	return errors.As(err, &b) || errors.As(err, &f) || errors.As(err, &l) || errors.As(err, &s) || errors.As(err, &g)
}
