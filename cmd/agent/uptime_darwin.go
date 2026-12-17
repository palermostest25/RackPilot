package main

import (
	"golang.org/x/sys/unix"
	"time"
)

func uptime() int64 {
	t, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return 0
	}
	return time.Now().Unix() - t.Sec
}
