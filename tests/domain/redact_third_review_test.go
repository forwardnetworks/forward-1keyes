package domain_test

import (
	"strings"
	"testing"

	"github.com/forwardnetworks/forward-1keyes/src/domain"
)

// Things that must never survive redaction, however the text around them is damaged.
func TestRedactThirdReviewLeaks(t *testing.T) {
	const secret = "tok3n-value-xyz"
	for _, c := range []struct{ name, in string }{
		{"a number glued to text after the key", `{"Authorization": 12` + secret + `}`},
		{"a number then letters", `{"Authorization":123abc` + secret + `,"x":1}`},
		{"an unterminated quoted value over a line break", "{\"Authorization\": \"Bearer abc\n" + secret + "\"}"},
		{"an unterminated value then more lines", "{\"authorization\": \"Basic zz\r\n" + secret + "\r\nmore"},
		{"a literal glued to text", `{"Authorization": true` + secret + `}`},
		{"a secret held only by the secrets list", "plain " + secret + " plain"},
	} {
		if got := domain.Redact(c.in, []string{secret}); strings.Contains(got, secret) || strings.Contains(got, "xyz") {
			t.Errorf("%s: %q still holds the secret after redaction: %q", c.name, c.in, got)
		}
	}
	// A secret that is escaped for JSON and again for a URL, in either order, is
	// replaced exactly: nothing of it is left, and nothing around it is lost.
	for _, c := range []struct{ name, in, want string }{
		{"json escape inside a percent escape", `x=tok3n%5Cu002dvalue-xyz&y=1`, `x=[redacted]&y=1`},
		{"percent escape inside a json string", `"tok3n\u002dvalue%2Dxyz"`, `"[redacted]"`},
		{"both mixed", `a tok3n%5Cu002dvalue%2Dxyz b`, `a [redacted] b`},
		{"the percent sign itself json-escaped", `x=tok3n\u00252Dvalue-xyz&y=1`, `x=[redacted]&y=1`},
	} {
		if got := domain.Redact(c.in, []string{secret}); got != c.want {
			t.Errorf("%s: Redact(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}
