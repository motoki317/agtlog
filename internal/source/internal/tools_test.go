package sourceinternal

import (
	"strings"
	"testing"
)

func TestPrettyToolInputKeepsRawBeyondFormattingLimits(t *testing.T) {
	for _, input := range []string{
		`{"query":` + strings.Repeat("[", 100) + "0" + strings.Repeat("]", 100) + "}",
		`{"payload":"` + strings.Repeat("x", 5_000) + `"}`,
	} {
		if got := PrettyToolInput(input); got != input {
			t.Errorf("changed %d-byte input to %d bytes", len(input), len(got))
		}
	}
}

func TestReplacementDiffElidesBeforeAddingPrefixes(t *testing.T) {
	token := "gAAAA" + strings.Repeat("x", 59)
	if got := ReplacementDiff(token, token); got != "-<encrypted 64 chars>\n+<encrypted 64 chars>" {
		t.Errorf("diff = %q", got)
	}
}
