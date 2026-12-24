package main

import (
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const termiosRequest = unix.TCGETS

func processGone(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}
