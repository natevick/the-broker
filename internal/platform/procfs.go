package platform

import (
	"math"
	"os"
	"strconv"
	"strings"

	"broker/internal/jscompat"
)

const (
	UserHZ          = 100
	deletedSuffix   = " (deleted)"
	maxSafeInteger  = 1<<53 - 1
	bootIDLength    = 36
	statFieldsAfter = 20
)

type StatInfo struct {
	PID       int64
	Comm      string
	PPID      int64
	StartTime int64
}

func safeInteger(f float64) (int64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) || math.Abs(f) > maxSafeInteger {
		return 0, false
	}
	return int64(f), true
}

func ParseStat(stat string) (StatInfo, bool) {
	open := strings.IndexByte(stat, '(')
	closing := strings.LastIndexByte(stat, ')')
	if open < 1 || closing < open {
		return StatInfo{}, false
	}
	pid, pidOK := safeInteger(jscompat.ToNumber(stat[:open]))
	comm := stat[open+1 : closing]
	rest := strings.FieldsFunc(jscompat.Trim(stat[closing+1:]), jscompat.IsSpace)
	if len(rest) < statFieldsAfter {
		return StatInfo{}, false
	}
	ppid, ppidOK := safeInteger(jscompat.ToNumber(rest[1]))
	start, startOK := safeInteger(jscompat.ToNumber(rest[19]))
	if !pidOK || pid <= 0 || !ppidOK || ppid < 0 || !startOK || start < 0 {
		return StatInfo{}, false
	}
	return StatInfo{PID: pid, Comm: comm, PPID: ppid, StartTime: start}, true
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func leadingDigits(s string) string {
	n := 0
	for n < len(s) && isDigit(s[n]) {
		n++
	}
	return s[:n]
}

func ParseUptimeTicks(text string) (int64, bool) {
	rest := jscompat.TrimLeft(text)
	whole := leadingDigits(rest)
	if whole == "" {
		return 0, false
	}
	fraction := ""
	if after, ok := strings.CutPrefix(rest[len(whole):], "."); ok {
		fraction = leadingDigits(after)
	}
	for len(fraction) < 2 {
		fraction += "0"
	}
	wholeNumber := jscompat.ToNumber(whole)
	centi := jscompat.ToNumber(fraction[:2])
	if _, ok := safeInteger(wholeNumber); !ok {
		return 0, false
	}
	ticks, ok := safeInteger(wholeNumber*UserHZ + centi)
	if !ok || ticks < 0 {
		return 0, false
	}
	return ticks, true
}

func NormalizeBootID(text string) (string, bool) {
	id := jscompat.Trim(text)
	if len(id) != bootIDLength {
		return "", false
	}
	lower := []byte(id)
	for i, c := range lower {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return "", false
			}
		case c >= 'A' && c <= 'F':
			lower[i] = c + 'a' - 'A'
		case !isDigit(c) && (c < 'a' || c > 'f'):
			return "", false
		}
	}
	return string(lower), true
}

func CmdlineArgv(raw []byte) []string {
	argv := []string{}
	start := 0
	for i, b := range raw {
		if b != 0 {
			continue
		}
		if i > start {
			argv = append(argv, jscompat.DecodeUTF8(raw[start:i]))
		}
		start = i + 1
	}
	if start < len(raw) {
		argv = append(argv, jscompat.DecodeUTF8(raw[start:]))
	}
	return argv
}

func CgroupUnit(raw string) (string, bool) {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		unit := jscompat.Trim(line[3:])
		return unit, strings.HasPrefix(unit, "/")
	}
	return "", false
}

func ReadProcFS(root string, pid int) *Snapshot {
	if pid <= 0 {
		return nil
	}
	dir := root + "/" + strconv.Itoa(pid)
	text, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return nil
	}
	stat, ok := ParseStat(jscompat.DecodeUTF8(text))
	if !ok || stat.PID != int64(pid) {
		return nil
	}
	argv := []string{}
	if raw, err := os.ReadFile(dir + "/cmdline"); err == nil {
		argv = CmdlineArgv(raw)
	}
	exe, err := os.Readlink(dir + "/exe")
	if err != nil {
		exe = ""
	}
	exe = strings.TrimSuffix(exe, deletedSuffix)
	return &Snapshot{PID: pid, Comm: stat.Comm, Argv: argv, ArgvExact: true, Exe: exe, PPID: int(stat.PPID), StartTime: stat.StartTime}
}

func ReadBootIDFS(root string) (string, error) {
	text, err := os.ReadFile(root + "/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id, ok := NormalizeBootID(jscompat.DecodeUTF8(text))
	if !ok {
		return "", ErrBadBootID
	}
	return id, nil
}

func ReadUptimeTicksFS(root string) (int64, error) {
	text, err := os.ReadFile(root + "/uptime")
	if err != nil {
		return 0, ErrNoClock
	}
	ticks, ok := ParseUptimeTicks(jscompat.DecodeUTF8(text))
	if !ok {
		return 0, ErrNoClock
	}
	return ticks, nil
}
