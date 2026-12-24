package config

import (
	"math"
	"strings"

	"broker/internal/jscompat"
)

const defaultCallerUser = "agent"

func ParseUIDList(raw string) []uint64 {
	uids := []uint64{}
	for _, part := range strings.Split(raw, ",") {
		part = jscompat.Trim(part)
		if part == "" {
			continue
		}
		n := jscompat.ToNumber(part)
		if n != math.Trunc(n) || n < 0 || n > 1<<53-1 {
			return []uint64{}
		}
		uids = append(uids, uint64(n))
	}
	return uids
}

func (c *Config) ExpectedUIDs(lookupUID func(name string) (uint64, bool)) []uint64 {
	if c.CallerUIDs != nil {
		return ParseUIDList(*c.CallerUIDs)
	}
	if uid, ok := lookupUID(defaultCallerUser); ok {
		return []uint64{uid}
	}
	return []uint64{}
}
