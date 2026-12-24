package policy

import (
	"fmt"
	"strings"
	"testing"
)

func TestPatternsFromRequestsDoNotPileUpInTheCache(t *testing.T) {
	long := strings.Repeat("a", cachedPatternBytes+1)
	if got := ParsePattern(long); len(got.Tokens) != 1 || got.Tokens[0].Text != long {
		t.Fatalf("%d tokens", len(got.Tokens))
	}
	if _, kept := parsedPatterns[long]; kept {
		t.Error("a long pattern is kept")
	}
	for i := range 2*cachedPatterns + 1 {
		ParsePattern(fmt.Sprintf("echo %d", i))
	}
	if len(parsedPatterns) > cachedPatterns {
		t.Errorf("%d patterns are kept", len(parsedPatterns))
	}
}
