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

// A secret with a space and a quote, JSON-escaped and then form-encoded (a space
// is a plus), as url.Values.Encode writes it: found, in both letter cases of %5C.
func TestRedactFormEncodedAfterJSON(t *testing.T) {
	const secret = `my pass"word`
	for _, c := range []struct{ name, in, want string }{
		{"form encoded json", `x=my+pass%5C%22word&y=1`, `x=[redacted]&y=1`},
		{"form encoded json, lowercase hex", `x=my+pass%5c%22word&y=1`, `x=[redacted]&y=1`},
		{"form encoded json with a quote on each side", `%22my+pass%5C%22word%22`, `%22[redacted]%22`},
	} {
		if got := domain.Redact(c.in, []string{secret}); got != c.want {
			t.Errorf("%s: Redact(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// Lowercase hex in the backslash's percent escape starts the stacked pass too.
func TestRedactLowercaseBackslashEscape(t *testing.T) {
	const secret = `tok3n-value-xyz`
	if got := domain.Redact(`x=tok3n%5cu002dvalue-xyz&y=1`, []string{secret}); got != `x=[redacted]&y=1` {
		t.Errorf("got %q", got)
	}
}

// A literal plus in a secret still matches when the text keeps it as a plus.
func TestRedactPlusKeptAfterJSON(t *testing.T) {
	const secret = `a+b"cdefgh`
	for _, in := range []string{`x=a+b%5C%22cdefgh`, `x=a%2Bb%5C%22cdefgh`} {
		if got := domain.Redact(in, []string{secret}); got != `x=[redacted]` {
			t.Errorf("Redact(%q) = %q, want x=[redacted]", in, got)
		}
	}
}

// Fourth review: the two orders with a plus, and a backslash a browser leaves raw.
func TestRedactStackedOrders(t *testing.T) {
	for _, c := range []struct{ name, secret, in, want string }{
		{"form-encoded, then the percent sign JSON-escaped", `my pass/word`, `x=my+pass%2Fword&y=1`, `x=[redacted]&y=1`},
		{"a literal plus kept, percent JSON-escaped", `a+b/cdefgh`, `x=a+b%2Fcdefgh`, `x=[redacted]`},
		{"a raw backslash before a percent-encoded quote", `my"secret1`, `x=my\%22secret1&y=1`, `x=[redacted]&y=1`},
	} {
		if got := domain.Redact(c.in, []string{c.secret}); got != c.want {
			t.Errorf("%s: Redact(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}
