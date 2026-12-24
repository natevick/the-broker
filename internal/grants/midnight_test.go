package grants

import (
	"bufio"
	"compress/gzip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUntilMidnightMatchesTheTypeScriptAnswersInTenTimeZones(t *testing.T) {
	file, err := os.Open(filepath.Join("testdata", "midnights.tsv.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	saved := time.Local
	defer func() { time.Local = saved }()

	zones, instants := 0, 0
	lines := bufio.NewScanner(unzipped)
	for lines.Scan() {
		at, midnight, found := strings.Cut(lines.Text(), "\t")
		if !found {
			if time.Local, err = time.LoadLocation(at); err != nil {
				t.Fatal(err)
			}
			zones++
			continue
		}
		now, err1 := strconv.ParseFloat(at, 64)
		want, err2 := strconv.ParseFloat(midnight, 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("bad line %q", lines.Text())
		}
		if got := ExpiryFor("until-midnight", now); got != (Expiry{Valid: true, At: want}) {
			t.Fatalf("%s at %s: got %+v want %s", time.Local, at, got, midnight)
		}
		instants++
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if zones != 10 || instants != 31490 {
		t.Errorf("checked %d instants in %d zones, want 31490 in 10", instants, zones)
	}
}
