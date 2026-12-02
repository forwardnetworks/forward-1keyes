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
	"unicode"
	"unicode/utf16"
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

// literalEnd is where the number, true, false or null at s[i] ends. Like a JSON
// decoder it stops at the first byte that cannot continue the literal and does
// not look at it (12x ends after 12, 0123 after 0); -1 when it is not one.
func literalEnd(s string, i int) int {
	for _, word := range []string{"true", "false", "null"} {
		if strings.HasPrefix(s[i:], word) {
			return i + len(word)
		}
	}
	digits := func(i int) int {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i
	}
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i >= len(s) || s[i] < '0' || s[i] > '9' {
		return -1
	}
	if s[i] == '0' {
		i++
	} else {
		i = digits(i)
	}
	if i < len(s) && s[i] == '.' {
		if j := digits(i + 1); j > i+1 {
			i = j
		} else {
			return -1
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if k := digits(j); k > j {
			i = k
		} else {
			return -1
		}
	}
	return i
}

// jsonValueEnd is where the JSON value that starts at s[start] ends, found by
// matching quotes and brackets, not by parsing it: -1 when nothing closes it or
// there is no value there (the caller then fails closed). A
// decoder per value costs far more memory than the value is long.
func jsonValueEnd(s string, start int) int {
	if start >= len(s) {
		return -1
	}
	depth := 0
	for i := start; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
			if i >= len(s) {
				return -1
			}
			if depth == 0 {
				return i + 1
			}
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
			if depth == 0 {
				return i + 1
			}
			if depth < 0 {
				return -1
			}
		case depth == 0:
			return literalEnd(s, i)
		}
	}
	return -1
}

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
			if end := jsonValueEnd(s, start); end > start && json.Valid([]byte(s[start:end])) {
				pos = end
				if s[start] == '"' {
					start++
					end--
				} else if c := s[start]; c != '{' && c != '[' && end < len(s) && !strings.ContainsRune(",}] \t\r\n", rune(s[end])) {
					// A literal with text glued to it (12tok3n): the text is part of
					// what the log must not show. Redact to the end of the line; the
					// scan goes on after the literal, so a later field is still found.
					if lineEnd < end {
						lineEnd = len(s)
						if offset := strings.IndexAny(s[end:], "\r\n"); offset >= 0 {
							lineEnd = end + offset
						}
					}
					spans = append(spans, secretSpan{start, lineEnd})
					continue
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
	hasJSON, hasURL := strings.Contains(s, "\\"), strings.ContainsAny(s, "%+")
	if len(secrets) > 0 && hasJSON {
		spans = encodedMatches(spans, s, secrets, jsonLayer, nil)
	}
	if len(secrets) > 0 && hasURL {
		spans = encodedMatches(spans, s, secrets, queryLayer, nil)
		if strings.Contains(s, "+") && strings.Contains(s, "%") {
			spans = encodedMatches(spans, s, secrets, percentLayer, nil)
		}
	}
	// JSON escapes, then percent escapes: a secret escaped for a URL and then for
	// JSON, as when the percent sign itself is written \u0025.
	if len(secrets) > 0 && hasJSON && (strings.Contains(s, "%") || strings.Contains(s, `\u0025`)) {
		spans = encodedMatches(spans, s, secrets, jsonLayer, &percentLayer)
	}
	// A backslash that came from %5C: percent escapes, then JSON escapes.
	// A browser leaves a raw backslash and encodes the quote after it (my\%22x).
	if len(secrets) > 0 && ((hasJSON && strings.Contains(s, "%")) || strings.Contains(s, "%5C") || strings.Contains(s, "%5c")) {
		// URL-decoding first, then JSON: a plus is a space in one reading and a
		// plus in the other, as in the single-layer passes above.
		spans = encodedMatches(spans, s, secrets, queryLayer, &jsonLayer)
		if strings.Contains(s, "+") {
			spans = encodedMatches(spans, s, secrets, percentLayer, &jsonLayer)
		}
	}
	// Percent-encoded twice, as a URL inside a URL: the first layer leaves %25,
	// the encoded percent sign. Only a body that holds one pays for this.
	if len(secrets) > 0 {
		encodedPercent := strings.Contains(s, "%25")
		encodedPlus := strings.Contains(s, "%2B") || strings.Contains(s, "%2b")
		if encodedPercent {
			spans = encodedMatches(spans, s, secrets, percentLayer, &percentLayer)
		}
		// A plus is a space in a query layer and a plus in a percent layer. A
		// space written twice is %2B (the first layer's plus, escaped) and has
		// no %25 in it.
		if encodedPercent && strings.Contains(s, "+") || encodedPlus {
			spans = encodedMatches(spans, s, secrets, queryLayer, &queryLayer)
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

// A layer is one encoding of text: next finds the next escape at or after a
// position, and decode says what an escape stands for. Scanning by hand, not by
// regular expression, keeps a body that is mostly escapes cheap.
type layer struct {
	next   func(s string, from int) (start, end int) // -1, -1 when there is none
	decode func(escape string) string
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func hexRun(s string, n int) bool {
	if len(s) < n {
		return false
	}
	for i := 0; i < n; i++ {
		if !isHex(s[i]) {
			return false
		}
	}
	return true
}

func nextJSONEscape(s string, from int) (int, int) {
	for i := from; i < len(s); i++ {
		j := strings.IndexByte(s[i:], '\\')
		if j < 0 || i+j+1 >= len(s) {
			return -1, -1
		}
		i += j
		switch s[i+1] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			return i, i + 2
		case 'u':
			if !hexRun(s[i+2:], 4) {
				continue
			}
			// a high surrogate followed by a low one is one escape
			if (s[i+2] == 'd' || s[i+2] == 'D') && strings.IndexByte("89aAbB", s[i+3]) >= 0 &&
				len(s) >= i+12 && s[i+6] == '\\' && s[i+7] == 'u' && (s[i+8] == 'd' || s[i+8] == 'D') &&
				strings.IndexByte("cdefCDEF", s[i+9]) >= 0 && hexRun(s[i+10:], 2) {
				return i, i + 12
			}
			return i, i + 6
		}
	}
	return -1, -1
}

func nextPercentEscape(s string, from int) (int, int) {
	for i := from; i < len(s); i++ {
		j := strings.IndexByte(s[i:], '%')
		if j < 0 {
			return -1, -1
		}
		i += j
		if hexRun(s[i+1:], 2) {
			return i, i + 3
		}
	}
	return -1, -1
}

func nextQueryEscape(s string, from int) (int, int) {
	for i := from; i < len(s); i++ {
		j := strings.IndexAny(s[i:], "%+")
		if j < 0 {
			return -1, -1
		}
		i += j
		if s[i] == '+' {
			return i, i + 1
		}
		if hexRun(s[i+1:], 2) {
			return i, i + 3
		}
	}
	return -1, -1
}

var (
	jsonLayer    = layer{nextJSONEscape, decodeJSONEscape}
	percentLayer = layer{nextPercentEscape, queryDecode}
	queryLayer   = layer{nextQueryEscape, queryDecode}
)

// queryDecode decodes one escape that nextQueryEscape or nextPercentEscape found:
// a plus is a space, %XX is that byte. A one-byte string costs no allocation.
func queryDecode(escape string) string {
	if escape == "+" {
		return " "
	}
	return string([]byte{unhex(escape[1])<<4 | unhex(escape[2])})
}

func unhex(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

// decodeLayer decodes every escape in s; false when there is none.
func decodeLayer(s string, l layer) (string, bool) {
	var decoded strings.Builder
	pos, any := 0, false
	for start, end := l.next(s, 0); start >= 0; start, end = l.next(s, end) {
		if !any {
			decoded.Grow(len(s))
			any = true
		}
		decoded.WriteString(s[pos:start])
		decoded.WriteString(l.decode(s[start:end]))
		pos = end
	}
	if !any {
		return "", false
	}
	decoded.WriteString(s[pos:])
	return decoded.String(), true
}

// mapBack maps spans of the decoded form of s back to the bytes of s that made
// them: a span that touches part of an escape takes the whole escape. It walks
// s once beside the sorted ends of the spans, so no table of escapes is kept
// and the cost follows the number of spans, not the number of escapes.
func mapBack(s string, l layer, spans []secretSpan) []secretSpan {
	type point struct {
		pos, span int
		end       bool
	}
	points := make([]point, 0, 2*len(spans))
	for i, sp := range spans {
		points = append(points, point{sp.start, i, false}, point{sp.end - 1, i, true})
	}
	slices.SortFunc(points, func(a, b point) int { return a.pos - b.pos })
	out := make([]secretSpan, len(spans))
	resolve := func(p point, src secretSpan) {
		if p.end {
			out[p.span].end = src.end
		} else {
			out[p.span].start = src.start
		}
	}
	next := 0
	srcPos, decPos := 0, 0
	plain := func(to int) { // plain text s[srcPos:to] sits byte for byte at decPos
		for next < len(points) && points[next].pos < decPos+(to-srcPos) {
			src := srcPos + points[next].pos - decPos
			resolve(points[next], secretSpan{src, src + 1})
			next++
		}
		decPos += to - srcPos
		srcPos = to
	}
	for start, end := l.next(s, 0); start >= 0 && next < len(points); start, end = l.next(s, end) {
		plain(start)
		n := len(l.decode(s[start:end]))
		for next < len(points) && points[next].pos < decPos+n {
			resolve(points[next], secretSpan{start, end})
			next++
		}
		decPos += n
		srcPos = end
	}
	plain(len(s))
	return out
}

// encodedMatches finds the secrets in the decoded form of s and maps each match
// back to the source bytes that produced it. A second layer, when given, is
// decoded from the result of the first: a secret escaped for one encoding and
// then for the other.
func encodedMatches(spans []secretSpan, s string, secrets []string, first layer, second *layer) []secretSpan {
	text, ok := decodeLayer(s, first)
	if !ok {
		return spans
	}
	if second == nil {
		return appendSecretMatches(spans, text, secrets, func(found []secretSpan) []secretSpan { return mapBack(s, first, found) })
	}
	text2, ok := decodeLayer(text, *second)
	if !ok {
		return spans
	}
	return appendSecretMatches(spans, text2, secrets, func(found []secretSpan) []secretSpan {
		return mapBack(s, first, mapBack(text, *second, found))
	})
}

func appendSecretMatches(spans []secretSpan, text string, secrets []string, toSource func([]secretSpan) []secretSpan) []secretSpan {
	var found []secretSpan
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		mine := len(found) // spans before this index belong to other secrets
		for pos := 0; pos < len(text); {
			idx := strings.Index(text[pos:], secret)
			if idx < 0 {
				break
			}
			start := pos + idx
			span := secretSpan{start, start + len(secret)}
			// A match that overlaps the one before extends it: one span per run, not per byte.
			if n := len(found); n > mine && span.start < found[n-1].end {
				found[n-1].end = max(found[n-1].end, span.end)
			} else {
				found = append(found, span)
			}
			pos = start + 1
		}
	}
	if toSource != nil && len(found) > 0 {
		found = toSource(found)
	}
	return append(spans, found...)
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
		if n, err := strconv.ParseUint(escape[2:], 16, 16); err == nil {
			// a lone surrogate is the replacement character, as encoding/json has it
			return string(rune(n)) // string(rune) already maps a surrogate to U+FFFD
		}
	}
	if len(escape) == 12 && escape[1] == 'u' && escape[7] == 'u' {
		hi, err1 := strconv.ParseUint(escape[2:6], 16, 16)
		lo, err2 := strconv.ParseUint(escape[8:], 16, 16)
		if err1 == nil && err2 == nil {
			if r := utf16.DecodeRune(rune(hi), rune(lo)); r != unicode.ReplacementChar {
				return string(r)
			}
		}
	}
	var decoded string
	if err := json.Unmarshal([]byte(`"`+escape+`"`), &decoded); err != nil {
		return escape
	}
	return decoded
}
