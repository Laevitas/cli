// Package termtext cleans text from a server or a model before it is printed in a
// terminal: what stays is readable text.
package termtext

import (
	"regexp"
	"strings"
	"unicode"
)

var escapeSequence = regexp.MustCompile(
	// Strings that run until BEL or ST: OSC, DCS, SOS, PM, APC.
	"(?:\x1b[\\]PX^_]|[\u0090\u0098\u009d\u009e\u009f])[^\x07\x1b\u009c\n]*(?:\x07|\x1b\\\\|\u009c)?" +
		// CSI.
		"|(?:\x1b\\[|\u009b)[0-?]*[ -/]*[@-~]?" +
		// Every other escape.
		"|\x1b[ -/]*[0-~]?")

var lineEnds = strings.NewReplacer("\r\n", "\n", "\u2028", "\n", "\u2029", "\n")

const zeroWidthNonJoiner, zeroWidthJoiner = '\u200c', '\u200d'

func isJoiner(r rune) bool { return r == zeroWidthNonJoiner || r == zeroWidthJoiner }

// Clean removes escape sequences, control characters and invisible formatting
// characters such as direction overrides. Line breaks and tabs stay, and so do the
// joiners inside joined emoji and inside Persian or Hindi words.
func Clean(s string) string {
	runes := []rune(removeControls(s))
	var out strings.Builder
	for i, r := range runes {
		if isJoiner(r) && !(i > 0 && isJoined(runes[i-1]) && i+1 < len(runes) && isJoined(runes[i+1])) {
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// isJoined reports whether a joiner beside r can matter. Beside plain ASCII it could
// only hide something.
func isJoined(r rune) bool { return r > unicode.MaxASCII && !isJoiner(r) }

func removeControls(s string) string {
	s = escapeSequence.ReplaceAllString(lineEnds.Replace(s), "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || isJoiner(r) {
			return r
		}
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			return -1
		}
		return r
	}, s)
}

var noJoiners = strings.NewReplacer(string(zeroWidthNonJoiner), "", string(zeroWidthJoiner), "")

// Line is for ids, links and labels: Clean on one line, without any invisible character.
func Line(s string) string {
	return strings.Join(strings.Fields(noJoiners.Replace(Clean(s))), " ")
}
