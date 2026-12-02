package domain_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/forwardnetworks/forward-1keyes/src/domain"
)

// Redacting a body must cost memory in proportion to the body, with a small
// constant, not a few words for every byte: a 64 MiB body logged with bodies on
// must not take a gigabyte. Three decoded copies of the body and the escape
// tables are the cost; measured 12x (Go 1.27) and 17x (Go 1.24); the bound is 24x, where the per-byte tables cost 183x.
func TestRedactMemoryStaysNearTheBodySize(t *testing.T) {
	const size = 8 << 20
	secret := "s3cr3t-value-abcdef"
	var b strings.Builder
	for b.Len() < size {
		b.WriteString(`{"name":"plain text line \"quoted\" with a%20space","n":12345}` + "\n")
	}
	body := b.String() + `{"password":"` + secret + `"}`
	for name, text := range map[string]string{
		"with escapes": body,
		// one stray %5C or \u0025 starts the two-layer passes over the whole body
		"with a stacked-encoding hint": body + " %5C \\u0025",
		"without escapes":              strings.ReplaceAll(strings.ReplaceAll(body, `\"`, "'"), "%20", " "),
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		out := domain.Redact(text, []string{secret})
		runtime.ReadMemStats(&after)
		if strings.Contains(out, secret) {
			t.Fatalf("%s: the secret is still in the output", name)
		}
		used := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: %.1fx", name, float64(used)/float64(len(text)))
		if used > 24*uint64(len(text)) {
			t.Errorf("%s: redacting %d bytes allocated %d bytes (%.1fx); want at most 24x", name, len(text), used, float64(used)/float64(len(text)))
		}
	}
}
