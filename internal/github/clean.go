package github

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// Everything GitHub returns is written by strangers and ends up in a terminal.

// block cleans multi-line text.
func block(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n", "\t", "    ").Replace(ansi.Strip(s))
	return strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return -1
		}
		return r
	}, s)
}

// line cleans single-line text.
func line(s string) string {
	return strings.ReplaceAll(block(s), "\n", " ")
}
