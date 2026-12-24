package main

import (
	"os"
	"strconv"
	"strings"
)

func processAlive(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	end := strings.LastIndex(string(raw), ")")
	return end > 0 && end+2 < len(raw) && raw[end+2] != 'Z'
}
