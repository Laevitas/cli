package termtext

import "testing"

func TestClean(t *testing.T) {
	cases := map[string][2]string{
		"colour":                {"\x1b[31mred\x1b[0m", "red"},
		"cursor and erase":      {"old\x1b[2K\x1b[1Gnew", "oldnew"},
		"OSC ended by BEL":      {"a\x1b]0;x\x07b", "ab"},
		"OSC ended by ST":       {"\x1b]8;;x\x1b\\a\x1b]8;;\x1b\\", "a"},
		"OSC never closed":      {"a\x1b]0;x\nb", "a\nb"},
		"device control string": {"a\x1bP1$r0m\x1b\\b", "ab"},
		"one-byte CSI and OSC":  {"a\u009b31mb\u009d0;x\u009cc", "abc"},
		"reset and lone escape": {"a\x1bcb\x1b", "ab"},
		"split by a control":    {"\x1b\x00[31mred", "[31mred"},
		"bell and backspace":    {"ab\x07\x08\x7fc", "abc"},
		"carriage return":       {"good\rbad\r\nnext", "goodbad\nnext"},
		"direction override":    {"a\u202eb\u2066c\u200bd\ufeff", "abcd"},
		"kept":                  {"Δ −0,5 %\t✓ 日本\n| a | b |", "Δ −0,5 %\t✓ 日本\n| a | b |"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := Clean(c[0]); got != c[1] {
				t.Fatalf("Clean(%q) = %q, want %q", c[0], got, c[1])
			}
		})
	}
}

func TestLine(t *testing.T) {
	if got := Line(" a\n\x1b[1mb\x1b[0m\t c "); got != "a b c" {
		t.Fatalf("Line = %q", got)
	}
}
