package domain_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/forwardnetworks/forward-1keyes/src/domain"
)

// A body that is mostly Authorization fields must cost memory in proportion to
// its size too: each field's value is decoded, and that must not cost much
// more than the field is long.
func TestRedactMemoryManyAuthorizationFields(t *testing.T) {
	const size = 8 << 20
	for name, unit := range map[string]string{
		"short strings": `"authorization":"x",`,
		"numbers":       `"authorization":1,`,
		"empty objects": `"authorization":{},`,
		"long strings":  `"authorization":"` + strings.Repeat("y", 200) + `",`,
		"literals":      `"authorization":true,"authorization":null,`,
		"nested":        `"authorization":{"a":["]}\"",{"b":1}]},`,
		"pretty":        "\"authorization\": {\n  \"t\": \"y\"\n},\n",
		"broken values": `"authorization":tru,`,
	} {
		body := "{" + strings.Repeat(unit, size/len(unit)) + `"end":1}`
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		out := domain.Redact(body, nil)
		runtime.ReadMemStats(&after)
		if strings.Contains(out, `"x"`) || strings.Contains(out, "yyyy") || strings.Contains(out, `"y"`) {
			t.Fatalf("%s: a value is still in the output", name)
		}
		// Fail-closed would redact the tail too: this one holds where the values are parsed.
		if name != "broken values" && !strings.HasSuffix(out, `"end":1}`) {
			t.Errorf("%s: the body after the values was redacted too", name)
		}
		used := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: %.1fx", name, float64(used)/float64(len(body)))
		if used > 24*uint64(len(body)) {
			t.Errorf("%s: redacting %d bytes allocated %.1fx; want at most 24x", name, len(body), float64(used)/float64(len(body)))
		}
	}
}

// A number or literal followed by other text still ends where a JSON decoder
// ends it, so the value after it, here a pretty-printed object, is found whole.
func TestRedactAfterAGluedLiteral(t *testing.T) {
	for _, glued := range []string{"12x", "null;", "true)", "0123", "1:", `1"`, "-5e2z", "1.5abc"} {
		body := "{\n  \"authorization\": " + glued + ",\n  \"authorization\": {\n    \"t\": \"PRIVATE\"\n  }\n}"
		if out := domain.Redact(body, nil); strings.Contains(out, "PRIVATE") {
			t.Errorf("after %q the object value is still in the output: %q", glued, out)
		}
	}
}

// Text glued to a number or literal is part of the value as far as a log is
// concerned. No secret is configured here, so nothing else can hide it.
func TestRedactTextGluedToALiteral(t *testing.T) {
	for _, body := range []string{
		`{"Authorization": 12UNKNOWNTOKEN}`,
		`{"Authorization": true9UNKNOWNTOKEN, "x": 1}`,
		"{\n \"Authorization\": 0deadbeefUNKNOWNTOKEN\n}",
	} {
		if out := domain.Redact(body, nil); strings.Contains(out, "UNKNOWNTOKEN") || strings.Contains(out, "deadbeef") {
			t.Errorf("text glued to a literal is in the output: %q", out)
		}
	}
	// Later fields on the same line are still found, and the line after is kept.
	out := domain.Redact("{\"authorization\": 1x, \"authorization\": \"S\"}\nnext line", nil)
	if strings.Contains(out, `"S"`) || !strings.HasSuffix(out, "next line") {
		t.Errorf("got %q", out)
	}
}

// A value that is not JSON at all fails closed: it is redacted to the end of
// the line, and a pretty-printed object after it is not parsed.
func TestRedactFailsClosedOnAnInvalidLiteral(t *testing.T) {
	for _, bad := range []string{"tru", "-", "0.", "1e+", ".5", "+1", "nul"} {
		body := "{\n  \"authorization\": " + bad + ",\n  \"authorization\": {\n    \"t\": \"PRIVATE\"\n  }\n}"
		out := domain.Redact(body, nil)
		if strings.Contains(out, bad+",") {
			t.Errorf("%q: the value is in the output: %q", bad, out)
		}
	}
}
