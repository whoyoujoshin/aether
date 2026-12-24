package agentprofile

import (
	"fmt"
	"html"
	"unicode/utf8"
)

// Badge is a small SVG an agent can show in its README or registration,
// linking back to its profile: "Aether | <name> · <summary>". The name is
// the account's claim and is escaped; the summary is read from the chain.
func Badge(p Profile) []byte {
	left := "Aether agent"
	right := p.Label() + " · " + p.Summary()
	if utf8.RuneCountInString(right) > 72 {
		r := []rune(right)
		right = string(r[:71]) + "…"
	}
	color := "#4c6ef5"
	for _, f := range p.Facts {
		if f.Kind == "warn" {
			color = "#b08400"
			break
		}
	}
	lw := textWidth(left) + 16
	rw := textWidth(right) + 16
	w := lw + rw
	l, r := html.EscapeString(left), html.EscapeString(right)
	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="20" role="img" aria-label="%s: %s">`+
		`<title>%s: %s</title>`+
		`<linearGradient id="s" x2="0" y2="100%%"><stop offset="0" stop-color="#bbb" stop-opacity=".1"/><stop offset="1" stop-opacity=".1"/></linearGradient>`+
		`<clipPath id="r"><rect width="%d" height="20" rx="3" fill="#fff"/></clipPath>`+
		`<g clip-path="url(#r)"><rect width="%d" height="20" fill="#1b1f2a"/><rect x="%d" width="%d" height="20" fill="%s"/><rect width="%d" height="20" fill="url(#s)"/></g>`+
		`<g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" font-size="11">`+
		`<text x="%d" y="14">%s</text><text x="%d" y="14">%s</text></g></svg>`,
		w, l, r, l, r, w, lw, lw, rw, color, w, lw/2, l, lw+rw/2, r))
}

// textWidth approximates Verdana 11px: about 7 pixels a character.
func textWidth(s string) int { return utf8.RuneCountInString(s) * 7 }
