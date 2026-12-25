package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

func readUsage() usage {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return usage{}
	}
	cpuMicros := ru.Utime.Sec*1_000_000 + ru.Utime.Usec + ru.Stime.Sec*1_000_000 + ru.Stime.Usec
	u := usage{MaxRSSBytes: ru.Maxrss * 1024, CPUMillis: cpuMicros / 1000}
	if b, err := os.ReadFile("/sys/fs/cgroup/memory.peak"); err == nil {
		u.CgroupPeakBytes, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	}
	return u
}
