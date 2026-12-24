package jscompat

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"
)

const maxTimeClip = 8.64e15

var isoDate = regexp.MustCompile(`^([+-]\d{6}|\d{4})(?:-(\d{2})(?:-(\d{2}))?)?(?:T(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?(Z|[+-]\d{2}:\d{2})?)?$`)

func ISOString(ms float64) (string, bool) {
	if math.IsNaN(ms) || math.IsInf(ms, 0) || math.Abs(ms) > maxTimeClip {
		return "", false
	}
	t := time.UnixMilli(int64(math.Trunc(ms))).UTC()
	year := t.Year()
	var y string
	switch {
	case year >= 0 && year <= 9999:
		y = fmt.Sprintf("%04d", year)
	case year < 0:
		y = fmt.Sprintf("-%06d", -year)
	default:
		y = fmt.Sprintf("+%06d", year)
	}
	return fmt.Sprintf("%s-%02d-%02dT%02d:%02d:%02d.%03dZ", y, int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond()/1e6), true
}

func ParseDate(s string) float64 {
	m := isoDate.FindStringSubmatch(s)
	if m == nil {
		return math.NaN()
	}
	if m[1] == "-000000" {
		return math.NaN()
	}
	year, _ := strconv.Atoi(m[1])
	month, day := 1, 1
	if m[2] != "" {
		month, _ = strconv.Atoi(m[2])
	}
	if m[3] != "" {
		day, _ = strconv.Atoi(m[3])
	}
	hour, minute, second, millis := 0, 0, 0, 0
	if m[4] != "" {
		hour, _ = strconv.Atoi(m[4])
		minute, _ = strconv.Atoi(m[5])
	}
	if m[6] != "" {
		second, _ = strconv.Atoi(m[6])
	}
	if m[7] != "" {
		fraction := m[7]
		if len(fraction) > 3 {
			fraction = fraction[:3]
		}
		for len(fraction) < 3 {
			fraction += "0"
		}
		millis, _ = strconv.Atoi(fraction)
	}
	if month < 1 || month > 12 || day < 1 || day > daysIn(year, month) || minute > 59 || second > 59 {
		return math.NaN()
	}
	if hour > 24 || (hour == 24 && (minute != 0 || second != 0 || millis != 0)) {
		return math.NaN()
	}
	days := daysFromCivil(year, month, day)
	total := float64(days)*86400000 + float64(hour)*3600000 + float64(minute)*60000 + float64(second)*1000 + float64(millis)
	zone := m[8]
	switch {
	case zone == "":
		if m[4] != "" {
			total -= float64(localOffsetMillis(total))
		}
	case zone != "Z":
		zh, _ := strconv.Atoi(zone[1:3])
		zm, _ := strconv.Atoi(zone[4:6])
		if zh > 23 || zm > 59 {
			return math.NaN()
		}
		offset := float64(zh*60+zm) * 60000
		if zone[0] == '-' {
			offset = -offset
		}
		total -= offset
	}
	if math.Abs(total) > maxTimeClip {
		return math.NaN()
	}
	return total
}

func localOffsetMillis(utcGuess float64) int64 {
	t := time.UnixMilli(int64(utcGuess)).In(time.Local)
	_, offset := t.Zone()
	return int64(offset) * 1000
}

func daysIn(year, month int) int {
	switch month {
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

func daysFromCivil(y, m, d int) int64 {
	if m <= 2 {
		y--
	}
	era := y / 400
	if y < 0 {
		era = (y - 399) / 400
	}
	yoe := y - era*400
	mp := (m + 9) % 12
	doy := (153*mp+2)/5 + d - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return int64(era)*146097 + int64(doe) - 719468
}

func offsetAt(ms int64) int64 {
	_, offset := time.UnixMilli(ms).In(time.Local).Zone()
	return int64(offset) * 1000
}

func localWallAt(ms int64) int64 { return ms + offsetAt(ms) }

func LocalMidnightAfter(ms float64) float64 {
	if math.IsNaN(ms) || math.Abs(ms) > maxTimeClip {
		return math.NaN()
	}
	t := time.UnixMilli(int64(ms)).In(time.Local)
	wall := time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC).UnixMilli()
	before := wall - offsetAt(wall-86_400_000)
	after := wall - offsetAt(wall+86_400_000)
	validBefore, validAfter := localWallAt(before) == wall, localWallAt(after) == wall
	var result int64
	switch {
	case validBefore && validAfter:
		result = min(before, after)
	case validBefore:
		result = before
	case validAfter:
		result = after
	default:
		result = before
	}
	if math.Abs(float64(result)) > maxTimeClip {
		return math.NaN()
	}
	return float64(result)
}
