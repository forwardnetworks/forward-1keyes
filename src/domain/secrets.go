package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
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
	for _, m := range jsonString.FindAllStringIndex(s, -1) {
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
	if len(secrets) > 0 && strings.Contains(s, "\\") {
		spans = encodedMatches(spans, s, secrets, jsonEscape, func(escape string) string {
			var decoded string
			if err := json.Unmarshal([]byte(`"`+escape+`"`), &decoded); err != nil {
				return escape
			}
			return decoded
		})
	}
	if len(secrets) > 0 && strings.ContainsAny(s, "%+") {
		decode := func(escape string) string { decoded, _ := url.QueryUnescape(escape); return decoded }
		spans = encodedMatches(spans, s, secrets, queryEscape, decode)
		if strings.Contains(s, "+") && strings.Contains(s, "%") {
			spans = encodedMatches(spans, s, secrets, percentEscape, decode)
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

// encodedMatches maps each decoded byte to the source bytes that produced it.
func encodedMatches(spans []secretSpan, s string, secrets []string, escapes *regexp.Regexp, decode func(string) string) []secretSpan {
	matches := escapes.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return spans
	}
	var decoded strings.Builder
	var offsets []secretSpan
	pos := 0
	literal := func(end int) {
		decoded.WriteString(s[pos:end])
		for ; pos < end; pos++ {
			offsets = append(offsets, secretSpan{pos, pos + 1})
		}
	}
	for _, m := range matches {
		literal(m[0])
		value := decode(s[m[0]:m[1]])
		decoded.WriteString(value)
		for i := 0; i < len(value); i++ {
			offsets = append(offsets, secretSpan{m[0], m[1]})
		}
		pos = m[1]
	}
	literal(len(s))
	return appendSecretMatches(spans, decoded.String(), secrets, offsets)
}

func appendSecretMatches(spans []secretSpan, text string, secrets []string, offsets []secretSpan) []secretSpan {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		for pos := 0; pos < len(text); {
			idx := strings.Index(text[pos:], secret)
			if idx < 0 {
				break
			}
			start := pos + idx
			span := secretSpan{start, start + len(secret)}
			if offsets != nil {
				span = secretSpan{offsets[span.start].start, offsets[span.end-1].end}
			}
			spans = append(spans, span)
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
