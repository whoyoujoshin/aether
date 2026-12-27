package paywall

import (
	"strings"
	"unicode/utf8"
)

// maxPathDecodes is how many times CleanUpstreamPath percent-decodes a path
// looking for a dot segment: more nesting than this is refused.
const maxPathDecodes = 8

// CleanUpstreamPath checks the part of a request's path that a paywall or
// gateway sends to the seller's upstream (already percent-decoded once by
// net/http) and returns it with a leading slash and no empty segments.
// cmd/paywall and the x402 gateway both apply it before a payment is
// asked for or looked at. It reports false
// for a path that could resolve outside the upstream path the seller
// configured, at any origin, however lenient:
//
//   - a "." or ".." segment, in any spelling: percent-encoded any number
//     of times (%2e, %252e, ...), delimited by "/" or by "\" (which some
//     servers take for a separator), written or encoded (%2f, %5c),
//     followed by a ";" path parameter (which some servers drop before
//     resolving), or padded with trailing dots or spaces (which Windows
//     file names drop);
//   - control characters (a NUL ends a path early for some origins) and
//     bytes that aren't UTF-8 (overlong encodings of "." and "/").
//
// Dots inside a name ("a.b", "..hidden", ".well-known") are not segments
// and pass. Empty segments are dropped rather than refused: "//host/x"
// under an upstream with no path would otherwise be sent as a request
// target that some origins read as naming another host.
func CleanUpstreamPath(rest string) (string, bool) {
	if !utf8.ValidString(rest) {
		return "", false
	}
	form := rest
	for i := 0; ; i++ {
		if hasDotSegment(form) {
			return "", false
		}
		next := unescapeLenient(form)
		if next == form {
			break
		}
		if i == maxPathDecodes {
			return "", false
		}
		form = next
	}
	var segs []string
	for _, seg := range strings.Split(rest, "/") {
		if seg != "" {
			segs = append(segs, seg)
		}
	}
	clean := "/" + strings.Join(segs, "/")
	if len(segs) > 0 && strings.HasSuffix(rest, "/") {
		clean += "/"
	}
	return clean, true
}

// hasDotSegment reports a control character, or a segment that is, or
// that an origin could take for, "." or "..".
func hasDotSegment(p string) bool {
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return true
		}
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		seg, _, _ = strings.Cut(seg, ";")
		if strings.Contains(seg, ".") && strings.Trim(seg, ". ") == "" {
			return true
		}
	}
	return false
}

// unescapeLenient percent-decodes every well-formed %XX in s and leaves
// anything else as it is, as a forgiving origin would.
func unescapeLenient(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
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
