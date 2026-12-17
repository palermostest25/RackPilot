package main

import "golang.org/x/sys/unix"

func uptime() int64 {
	var s unix.Sysinfo_t
	if unix.Sysinfo(&s) != nil {
		return 0
	}
	return int64(s.Uptime)
}
