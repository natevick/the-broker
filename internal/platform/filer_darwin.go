package platform

import "strconv"

func FilerUnit(peer Peer) (string, bool) {
	return "/uid/" + strconv.FormatUint(uint64(peer.UID), 10), true
}
