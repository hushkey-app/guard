package assistant

// What is taken out of telemetry before a model sees it.
//
// Logs hold what somebody printed, and somebody always prints a header. This runs
// once, over the finished text of every tool's answer, so it covers a message, an
// attribute, a field nobody has thought of and a tool nobody has written yet.
//
// It is a filter for shapes, and it cannot know that "Ada Lovelace" is a customer.
// The settings page says what is and is not taken out in those words.

import (
	"net/netip"
	"regexp"
	"strings"
)

// secretName is what a credential tends to be called.
const secretName = `[A-Za-z0-9_.\-]*(?:passw(?:or)?d|passphrase|secret|token|api[_\-]?key|apikey|access[_\-]?key|private[_\-]?key|authorization|cookie|credential|session[_\-]?key|signature|dsn)[A-Za-z0-9_.\-]*`

var (
	pemBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----[\s\S]*?(?:-----END [A-Z0-9 ]+-----|$)`)
	// {"password":"x"}, to the quote that ends the value and not to an escaped one
	// inside it.
	quotedPair = regexp.MustCompile(`(?i)("` + secretName + `"\s*:\s*\[?\s*")(?:[^"\\]|\\.)*"`)
	// The same with every quote escaped, which is JSON logged inside a message.
	escapedPair = regexp.MustCompile(`(?i)(\\"` + secretName + `\\"\s*:\s*\[?\s*\\")(?:[^"\\]|\\\\\\"|\\\\)*\\"`)
	// password=x, --token x and Authorization: x, up to whatever ends a word.
	barePair = regexp.MustCompile(`(?i)\b(` + secretName + `)(\s*[=:]\s*)(?:(?:bearer|basic|token)\s+)?[^\s"'&,;\\)}\]]+`)
	// A cookie is many pairs and any of them may be the one that matters.
	cookies     = regexp.MustCompile(`(?i)\b((?:set-)?cookie)(\s*[=:]\s*)[^\n"\\]+`)
	credential  = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=\-]{8,}`)
	jsonWebKey  = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{6,}\.[A-Za-z0-9_\-]{6,}\.?[A-Za-z0-9_\-]*`)
	knownPrefix = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_\-]{12,}|(?:gsk|gak|ghp|gho|ghs|ghu|glpat|xox[abprs]|rk_live|sk_live|pk_live|whsec|npm|dop_v1|shpat)[_\-][A-Za-z0-9_\-]{8,}|github_pat_[A-Za-z0-9_]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|AIza[A-Za-z0-9_\-]{30,})`)
	userInURL   = regexp.MustCompile(`([a-z][a-z0-9+.\-]*://)[^\s/@:"']*:[^\s/@"']+@`)
	// The last part has to be letters, or left-pad@1.2.3 is somebody's address.
	email = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@(?:[A-Za-z0-9\-]+\.)+[A-Za-z]{2,}`)
	// Not after a point: the digits of 12.4539148803436467 are not a card.
	card = regexp.MustCompile(`(^|[^\d.A-Za-z])([2-6](?:[ \-]?\d){12,18})\b`)
	// What is called a version is one. Four parts and a public address look the
	// same, and "which release is this" is a question worth answering.
	ipv4 = regexp.MustCompile(`(?i)((?:version|tag|release)["'\\:=\s]{1,6}v?)?\b((?:\d{1,3}\.){3}\d{1,3})\b`)
	ipv6 = regexp.MustCompile(`\b[0-9A-Fa-f]{1,4}(?::[0-9A-Fa-f]{0,4}){2,7}`)
)

const hidden = "[hidden]"

func scrub(text string) string {
	text = pemBlock.ReplaceAllString(text, hidden)
	text = userInURL.ReplaceAllString(text, "${1}"+hidden+"@")
	text = quotedPair.ReplaceAllString(text, "${1}"+hidden+`"`)
	text = escapedPair.ReplaceAllString(text, "${1}"+hidden+`\"`)
	text = cookies.ReplaceAllString(text, "${1}${2}"+hidden)
	text = barePair.ReplaceAllStringFunc(text, func(match string) string {
		parts := barePair.FindStringSubmatch(match)
		return parts[1] + parts[2] + hidden
	})
	text = credential.ReplaceAllString(text, "${1} "+hidden)
	text = jsonWebKey.ReplaceAllString(text, hidden)
	text = knownPrefix.ReplaceAllString(text, hidden)
	text = email.ReplaceAllString(text, "[email]")
	text = card.ReplaceAllStringFunc(text, func(match string) string {
		parts := card.FindStringSubmatch(match)
		if luhn(parts[2]) {
			return parts[1] + "[card number]"
		}
		return match
	})
	text = ipv4.ReplaceAllStringFunc(text, func(match string) string {
		parts := ipv4.FindStringSubmatch(match)
		if parts[1] != "" {
			return match
		}
		return maskAddress(parts[2])
	})
	return ipv6.ReplaceAllStringFunc(text, maskAddress)
}

// maskAddress takes the end off a public address and leaves a private one, which
// names a machine of theirs and nobody's home.
func maskAddress(text string) string {
	address, err := netip.ParseAddr(text)
	if err != nil || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() ||
		address.IsUnspecified() || address.IsMulticast() {
		return text
	}
	if address.Is4() {
		return text[:strings.LastIndexByte(text, '.')+1] + "x"
	}
	prefix, err := address.Prefix(48)
	if err != nil {
		return "[address]"
	}
	return strings.TrimSuffix(prefix.Addr().String(), "::") + ":x"
}

// luhn tells a card number from any other long number: one in ten of those passes
// too, and one in ten order numbers hidden is the right way round.
func luhn(text string) bool {
	sum, double, digits := 0, false, 0
	for i := len(text) - 1; i >= 0; i-- {
		if text[i] < '0' || text[i] > '9' {
			continue
		}
		digit := int(text[i] - '0')
		digits++
		if double {
			if digit *= 2; digit > 9 {
				digit -= 9
			}
		}
		sum, double = sum+digit, !double
	}
	return digits >= 13 && digits <= 19 && sum%10 == 0
}
