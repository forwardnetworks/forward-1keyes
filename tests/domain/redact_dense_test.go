package domain_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/forwardnetworks/forward-1keyes/src/domain"
)

// A body that is mostly escapes must cost memory in proportion to its size too.
func TestRedactMemoryDense(t *testing.T) {
	const size = 8 << 20
	secret := "s3cr3t-value-abcdef"
	fill := func(unit string) string {
		return strings.Repeat(unit, size/len(unit)) + " " + secret
	}
	for name, text := range map[string]string{
		"plus signs":          fill("+"),
		"plus between words":  fill("a+"),
		"quoted":              fill(`\"`),
		"percent escapes":     fill("%20"),
		"unicode escapes":     fill(`\u4e2d`),
		"surrogate pairs":     fill(`\ud83d\ude00`),
		"lone surrogates":     fill(`\udc00`),
		"percent backslashes": fill("%5C"),
		"percent and quote":   fill(`%20\"`),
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
			t.Errorf("%s: redacting %d bytes allocated %.1fx; want at most 24x", name, len(text), float64(used)/float64(len(text)))
		}
	}
}
