package jscompat

import (
	"math"
	"testing"
)

func TestISOStringFormatsLikeToISOString(t *testing.T) {
	cases := map[float64]string{
		0:               "1970-01-01T00:00:00.000Z",
		-1:              "1969-12-31T23:59:59.999Z",
		1797760800123:   "2026-12-20T10:00:00.123Z",
		8.64e15:         "+275760-09-13T00:00:00.000Z",
		-8.64e15:        "-271821-04-20T00:00:00.000Z",
		253402300800000: "+010000-01-01T00:00:00.000Z",
		-62198755200000: "-000001-01-01T00:00:00.000Z",
		-62167219200000: "0000-01-01T00:00:00.000Z",
		253402300799999: "9999-12-31T23:59:59.999Z",
	}
	for ms, want := range cases {
		got, ok := ISOString(ms)
		if !ok || got != want {
			t.Errorf("ISOString(%v) = %q, %v; want %q", ms, got, ok, want)
		}
	}
}

func TestISOStringRefusesWhatToISOStringThrowsOn(t *testing.T) {
	for _, ms := range []float64{math.NaN(), math.Inf(1), 8.64e15 + 1, -8.64e15 - 1, 1e300} {
		if _, ok := ISOString(ms); ok {
			t.Errorf("ISOString(%v) must be refused", ms)
		}
	}
}

func TestParseDateReadsTheISOFormsTheBrokerWrites(t *testing.T) {
	cases := map[string]float64{
		"2026-12-20T10:00:00.123Z":       1797760800123,
		"2026-12-20T10:00:00Z":           1797760800000,
		"2026-12-20T10:00Z":              1797760800000,
		"2026-12-20":                     1797724800000,
		"2026-12-20T10:00:00+02:00":      1797753600000,
		"+275760-09-13T00:00:00.000Z":    8.64e15,
		"-271821-04-20T00:00:00.000Z":    -8.64e15,
		"2026-12-20T10:00:00.123456789Z": 1797760800123,
	}
	for in, want := range cases {
		if got := ParseDate(in); got != want {
			t.Errorf("ParseDate(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseDateIsNaNForWhatIsNotISO(t *testing.T) {
	for _, in := range []string{"", "x", "2026-13-01", "2026-12-20T24:00:01Z", "+275760-09-13T00:00:00.001Z", "-000000-01-01T00:00:00Z", "2026-12-20T10:00:00,123Z"} {
		if got := ParseDate(in); !math.IsNaN(got) {
			t.Errorf("ParseDate(%q) = %v, want NaN", in, got)
		}
	}
}

func TestLocalMidnightAfterIsNaNOutsideTheDateRange(t *testing.T) {
	for _, ms := range []float64{math.NaN(), 9007199254740991, 8.64e15, -8.64e15 - 1} {
		if got := LocalMidnightAfter(ms); !math.IsNaN(got) {
			t.Errorf("LocalMidnightAfter(%v) = %v, want NaN", ms, got)
		}
	}
}

func TestMarshalIndent2MatchesJSONStringifyWithTwoSpaces(t *testing.T) {
	cases := map[string]string{
		`{"a":[],"b":{},"c":[1,{"d":null}]}`: "{\n  \"a\": [],\n  \"b\": {},\n  \"c\": [\n    1,\n    {\n      \"d\": null\n    }\n  ]\n}",
		`[]`:                                 "[]",
		`"é\u2028"`:                          "\"é\u2028\"",
	}
	for in, want := range cases {
		v, err := Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		got, err := MarshalIndent2(v)
		if err != nil || got != want {
			t.Errorf("MarshalIndent2(%s) = %q (%v), want %q", in, got, err, want)
		}
	}
}
