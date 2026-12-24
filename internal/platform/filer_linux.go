package platform

import (
	"os"
	"strconv"
)

func FilerUnit(peer Peer) (string, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(peer.PID) + "/cgroup")
	if err != nil {
		return "", false
	}
	return CgroupUnit(string(raw))
}
