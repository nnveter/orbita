package main

import "syscall"

func lowThread() { syscall.Setpriority(syscall.PRIO_PROCESS, syscall.Gettid(), taskNice) }
