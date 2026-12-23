//go:build !windows

package main

import "errors"

func background() error {
	return errors.New("-detach is for Windows; use systemd, launchd or nohup here")
}
