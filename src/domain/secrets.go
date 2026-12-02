package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ErrBadForwardURL is returned for a Forward URL the tool refuses to use.
var ErrBadForwardURL = errors.New("domain: FWD_URL must be an https URL with a host and no credentials")

// Redacted is what Redact leaves in place of a secret.
const Redacted = "[redacted]"

// MinSecretLength is the shortest secret the tool accepts: shorter ones could
// not be told from ordinary text when redacting.
const MinSecretLength = 8

var (
	authHeaderLine = regexp.MustCompile(`(?im)^([ \t]*authorization[ \t]*:[ \t]*).*$`)
	authJSONField  = authorizationFieldPattern()
	jsonString     = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	jsonEscape     = regexp.MustCompile(`\\u[dD][89aAbB][[:xdigit:]]{2}\\u[dD][c-fC-F][[:xdigit:]]{2}|\\u[[:xdigit:]]{4}|\\["\\/bfnrt]`)
	percentEscape  = regexp.MustCompile(`%[[:xdigit:]]{2}`)
	queryEscape    = regexp.MustCompile(`%[[:xdigit:]]{2}|\+`)
	echoedHeader   = regexp.MustCompile(`(?i)(?:\b|\\[nr])authorization[ \t]*:[ \t]*`)
)

// Each ASCII letter in the field name can also be a JSON Unicode escape.
func authorizationFieldPattern() *regexp.Regexp {
	var pattern strings.Builder
	pattern.WriteString(`(?i)"`)
	for _, letter := range "authorization" {
		fmt.Fprintf(&pattern, `(?:%c|\\u%04x|\\u%04x)`, letter, letter, letter-'a'+'A')
	}
	pattern.WriteString(`"\s*:\s*`)
	return regexp.MustCompile(pattern.String())
}

type secretSpan struct{ start, end int }

// Redact collects spans against the original text so overlapping matches
// cannot hide each other. Authorization fields may contain any JSON value.
func Redact(s string, secrets []string) string {
	var spans []secretSpan
	for _, m := range authHeaderLine.FindAllStringSubmatchIndex(s, -1) {
		spans = append(spans, secretSpan{m[3], m[1]})
	}
	// broken is set by the first value that does not parse. From there on no
	// value is decoded, so that damaged input costs no more than one pass.
	broken, lineEnd := false, -1
	for pos := 0; pos < len(s); {
		m := authJSONField.FindStringIndex(s[pos:])
		if m == nil {
			break
		}
		start := pos + m[1]
		pos = start
		if !broken {
			var raw json.RawMessage
			dec := json.NewDecoder(strings.NewReader(s[start:]))
			if dec.Decode(&raw) == nil {
				end := start + int(dec.InputOffset())
				pos = end
				if s[start] == '"' {
					start++
					end--
				}
				spans = append(spans, secretSpan{start, end})
				continue
			}
			broken = true
		}
		// Fail closed: redact to the end of the line, and a quoted value at
		// least as far as its next quote. The scan goes on right after the
		// key, so a later field inside this span is still found.
		if lineEnd < start {
			lineEnd = len(s)
			if offset := strings.IndexAny(s[start:], "\r\n"); offset >= 0 {
				lineEnd = start + offset
			}
		}
		end := lineEnd
		if start < len(s) && s[start] == '"' {
			if quote := strings.IndexByte(s[start+1:], '"'); quote >= 0 {
				end = max(end, start+1+quote)
			}
		}
		spans = append(spans, secretSpan{start, end})
	}
	for scan := 0; scan < len(s); {
		loc := jsonString.FindStringIndex(s[scan:])
		if loc == nil {
			break
		}
		m := []int{scan + loc[0], scan + loc[1]}
		scan = m[1]
		token := s[m[0]+1 : m[1]-1]
		for pos := 0; pos < len(token); {
			h := echoedHeader.FindStringIndex(token[pos:])
			if h == nil {
				break
			}
			start := pos + h[1]
			end := start
			for end < len(token) {
				if token[end] == '\\' && end+1 < len(token) {
					if token[end+1] == 'r' || token[end+1] == 'n' {
						break
					}
					end++
				}
				end++
			}
			spans = append(spans, secretSpan{m[0] + 1 + start, m[0] + 1 + end})
			pos = end
		}
	}
	spans = appendSecretMatches(spans, s, secrets, nil)
	var table, table2 []decodedEscape // shared by the single-layer passes below
	jsonDecode := decodeJSONEscape
	queryDecode := func(escape string) string { decoded, _ := url.QueryUnescape(escape); return decoded }
	hasJSON, hasURL := strings.Contains(s, "\\"), strings.ContainsAny(s, "%+")
	if len(secrets) > 0 && hasJSON {
		spans = encodedMatches(spans, s, secrets, jsonEscape, nil, [2]func(string) string{jsonDecode}, &table, nil)
	}
	if len(secrets) > 0 && hasURL {
		spans = encodedMatches(spans, s, secrets, queryEscape, nil, [2]func(string) string{queryDecode}, &table, nil)
		if strings.Contains(s, "+") && strings.Contains(s, "%") {
			spans = encodedMatches(spans, s, secrets, percentEscape, nil, [2]func(string) string{queryDecode}, &table, nil)
		}
	}
	// JSON escapes, then percent escapes: a secret escaped for a URL and then for
	// JSON, as when the percent sign itself is written \u0025.
	if len(secrets) > 0 && hasJSON && (strings.Contains(s, "%") || strings.Contains(s, `\u0025`)) {
		spans = encodedMatches(spans, s, secrets, jsonEscape, percentEscape, [2]func(string) string{jsonDecode, queryDecode}, &table, &table2)
	}
	// A backslash that came from %5C: percent escapes, then JSON escapes.
	// A browser leaves a raw backslash and encodes the quote after it (my\%22x).
	if len(secrets) > 0 && ((hasJSON && strings.Contains(s, "%")) || strings.Contains(s, "%5C") || strings.Contains(s, "%5c")) {
		// URL-decoding first, then JSON: a plus is a space in one reading and a
		// plus in the other, as in the single-layer passes above.
		spans = encodedMatches(spans, s, secrets, queryEscape, jsonEscape, [2]func(string) string{queryDecode, jsonDecode}, &table, &table2)
		if strings.Contains(s, "+") {
			spans = encodedMatches(spans, s, secrets, percentEscape, jsonEscape, [2]func(string) string{queryDecode, jsonDecode}, &table, &table2)
		}
	}
	slices.SortFunc(spans, func(a, b secretSpan) int { return a.start - b.start })
	var out strings.Builder
	pos := 0
	for i := 0; i < len(spans); {
		span := spans[i]
		i++
		for i < len(spans) && spans[i].start < span.end {
			span.end = max(span.end, spans[i].end)
			i++
		}
		out.WriteString(s[pos:span.start])
		out.WriteString(Redacted)
		pos = span.end
	}
	out.WriteString(s[pos:])
	return out.String()
}

// decodedEscape records one escape: where its decoded form sits in the decoded
// text and which source bytes it came from. Text between escapes maps byte for
// byte, so the cost follows the number of escapes, not the size of the body.
type decodedEscape struct{ decoded, length, source, sourceEnd int }

// decodeLayer decodes every escape in s and returns the decoded text with a
// function that maps a span of it back to the source bytes that made it. It
// returns false when s holds no escape. table is a buffer to reuse, or nil; the
// returned function reads it, so it must not be reused while that is in use.
func decodeLayer(s string, escapes *regexp.Regexp, decode func(string) string, table *[]decodedEscape) (string, func(secretSpan) secretSpan, bool) {
	var decoded strings.Builder
	var found []decodedEscape
	if table != nil {
		found = (*table)[:0]
	}
	pos, any := 0, false
	for rest := 0; rest < len(s); {
		m := escapes.FindStringIndex(s[rest:])
		if m == nil {
			break
		}
		if !any {
			decoded.Grow(len(s))
			any = true
		}
		start, end := rest+m[0], rest+m[1]
		decoded.WriteString(s[pos:start])
		value := decode(s[start:end])
		if len(value) != end-start { // an escape of the same length (a plus for a space) shifts nothing
			found = append(found, decodedEscape{decoded.Len(), len(value), start, end})
		}
		decoded.WriteString(value)
		pos, rest = end, end
	}
	if table != nil {
		*table = found
	}
	if !any {
		return "", nil, false
	}
	decoded.WriteString(s[pos:])
	// at returns the source span of one decoded byte: the last escape that
	// starts at or before it either holds it or is the last one passed.
	at := func(i int) secretSpan {
		n, _ := slices.BinarySearchFunc(found, i, func(e decodedEscape, i int) int {
			if e.decoded > i {
				return 1
			}
			return -1
		})
		if n == 0 {
			return secretSpan{i, i + 1}
		}
		e := found[n-1]
		if i < e.decoded+e.length {
			return secretSpan{e.source, e.sourceEnd}
		}
		src := i + e.sourceEnd - (e.decoded + e.length)
		return secretSpan{src, src + 1}
	}
	return decoded.String(), func(span secretSpan) secretSpan {
		return secretSpan{at(span.start).start, at(span.end - 1).end}
	}, true
}

// encodedMatches finds the secrets in the decoded form of s and maps each match
// back to the source bytes that produced it. A second layer, when given, is
// decoded from the result of the first: a secret escaped for one encoding and
// then for the other.
func encodedMatches(spans []secretSpan, s string, secrets []string, first, second *regexp.Regexp, decode [2]func(string) string, table, table2 *[]decodedEscape) []secretSpan {
	if second == nil {
		text, toSource, ok := decodeLayer(s, first, decode[0], table)
		if !ok {
			return spans
		}
		return appendSecretMatches(spans, text, secrets, toSource)
	}
	// The first layer alone is not reported here: the single-layer passes in
	// Redact already report it.
	text, toSource, ok := decodeLayer(s, first, decode[0], table)
	if !ok {
		return spans
	}
	text2, toFirst, ok := decodeLayer(text, second, decode[1], table2)
	if !ok {
		return spans
	}
	return appendSecretMatches(spans, text2, secrets, func(span secretSpan) secretSpan { return toSource(toFirst(span)) })
}

func appendSecretMatches(spans []secretSpan, text string, secrets []string, toSource func(secretSpan) secretSpan) []secretSpan {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		mine := len(spans) // spans before this index belong to other secrets
		for pos := 0; pos < len(text); {
			idx := strings.Index(text[pos:], secret)
			if idx < 0 {
				break
			}
			start := pos + idx
			span := secretSpan{start, start + len(secret)}
			if toSource != nil {
				span = toSource(span)
			}
			// A match that overlaps the one before extends it: one span per run, not per byte.
			if n := len(spans); n > mine && span.start < spans[n-1].end {
				spans[n-1].end = max(spans[n-1].end, span.end)
			} else {
				spans = append(spans, span)
			}
			pos = start + 1
		}
	}
	return spans
}

// errBadNotifyURL is returned for a NOTIFY_URL that cannot be used. It never
// carries the value.
var errBadNotifyURL = errors.New("domain: it must be an https URL with a host and no user information")

// ValidateNotifyURL checks NOTIFY_URL and returns it as it will be requested.
func ValidateNotifyURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", errBadNotifyURL
	}
	return u.String(), nil
}

// ValidateForwardURL checks FWD_URL: https, a host, no user information, no
// query or fragment, and no path beyond "/". It returns the URL without a
// trailing slash.
func ValidateForwardURL(raw string) (string, error) {
	if strings.ContainsAny(raw, "?#") {
		return "", ErrBadForwardURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") {
		return "", ErrBadForwardURL
	}
	return "https://" + u.Host, nil
}

// canonicalHost is the host and port a URL points at, lower-cased, with the
// default https port made explicit.
func canonicalHost(u *url.URL) string {
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = "443"
	}
	return host + ":" + port
}

// HostAllowed says whether a client whose base URL is base may follow or send
// to target: only its own host and port, over https, with no credentials in
// the URL. A relative target resolves against base; an empty one is refused.
func HostAllowed(base, target string) bool {
	if target == "" {
		return false
	}
	b, err := url.Parse(base)
	if err != nil || b.Scheme != "https" || b.Host == "" {
		return false
	}
	t, err := b.Parse(target)
	if err != nil || t.Scheme != "https" || t.User != nil || t.Host == "" {
		return false
	}
	return canonicalHost(t) == canonicalHost(b)
}

// RequestPathAllowed says whether a Forward request path may be sent: it must
// be /api or start with /api/, with no dot segments, empty segments (a trailing
// slash is fine), backslashes or percent-encoded dots and slashes.
func RequestPathAllowed(path string) bool {
	if path != "/api" && !strings.HasPrefix(path, "/api/") {
		return false
	}
	if strings.Contains(path, "\\") {
		return false
	}
	lower := strings.ToLower(path)
	for _, enc := range []string{"%2e", "%2f", "%5c"} {
		if strings.Contains(lower, enc) {
			return false
		}
	}
	segments := strings.Split(path[1:], "/")
	for i, s := range segments {
		if s == "." || s == ".." || (s == "" && i != len(segments)-1) {
			return false
		}
	}
	return true
}

// decodeJSONEscape decodes one JSON string escape as encoding/json does, without
// the cost of a call to it for the common ones; a surrogate pair, and anything
// that does not parse, goes to encoding/json.
func decodeJSONEscape(escape string) string {
	if len(escape) == 2 {
		switch escape[1] {
		case '"', '\\', '/':
			return escape[1:]
		case 'b':
			return "\b"
		case 'f':
			return "\f"
		case 'n':
			return "\n"
		case 'r':
			return "\r"
		case 't':
			return "\t"
		}
	}
	if len(escape) == 6 && escape[1] == 'u' {
		if n, err := strconv.ParseUint(escape[2:], 16, 16); err == nil && (n < 0xD800 || n > 0xDFFF) {
			return string(rune(n))
		}
	}
	var decoded string
	if err := json.Unmarshal([]byte(`"`+escape+`"`), &decoded); err != nil {
		return escape
	}
	return decoded
}
