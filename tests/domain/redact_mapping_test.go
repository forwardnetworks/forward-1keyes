package domain_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/forwardnetworks/forward-1keyes/src/domain"
)

// A secret found in the decoded form of a text is redacted as the source bytes
// that make it, and no more: the text on either side, escapes included, stays.
func TestRedactMappingCoversTheSecretAndNothingAround(t *testing.T) {
	const secret = "pä ss+1" // has a multi-byte letter, a space and a plus
	for _, c := range []struct{ name, in, want string }{
		{"json escape of the letter", `a\"b pre p\u00e4 ss+1 post \"z`, `a\"b pre [redacted] post \"z`},
		{"escape right before", `\"p\u00e4 ss+1`, `\"[redacted]`},
		{"escape right after", `p\u00e4 ss+1\"x`, `[redacted]\"x`},
		{"two escapes back to back around", `\n\tp\u00e4 ss+1\n\t`, `\n\t[redacted]\n\t`},
		{"url encoded", `q=1&p=p%C3%A4+ss%2B1&r=2`, `q=1&p=[redacted]&r=2`},
		{"url encoded with text around", `x%20p%C3%A4+ss%2B1%20y`, `x%20[redacted]%20y`},
		{"plain next to escapes", `\"p ä`, `\"p ä`},
	} {
		if got := domain.Redact(c.in, []string{secret}); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// A secret that overlaps itself in a long run must not cost a span per byte.
func TestRedactOverlappingMatchesStayCheap(t *testing.T) {
	const size = 8 << 20
	text := strings.Repeat("a", size)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	out := domain.Redact(text, []string{"aaaaaaaa"})
	runtime.ReadMemStats(&after)
	if out != domain.Redacted {
		t.Fatalf("a run of the secret's letters gave %d bytes, want exactly %q", len(out), domain.Redacted)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 6*size {
		t.Errorf("redacting %d bytes allocated %d bytes (%.1fx); want at most 6x", size, used, float64(used)/size)
	}
}
