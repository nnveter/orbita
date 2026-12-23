package main

import "time"

func testProcs() []proc {
	return parsePS(output(3*time.Second, "ps", "-A", "-o", "pid=,ppid=,rss=,time="))
}
