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

// Clean removes escape sequences, control characters and invisible formatting
// characters such as direction overrides. Line breaks and tabs stay.
func Clean(s string) string {
	s = escapeSequence.ReplaceAllString(lineEnds.Replace(s), "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			return -1
		}
		return r
	}, s)
}

// Line is Clean for text that belongs on one line.
func Line(s string) string {
	return strings.Join(strings.Fields(Clean(s)), " ")
}
