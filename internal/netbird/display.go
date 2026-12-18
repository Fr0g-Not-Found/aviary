package netbird

import (
	"strconv"
	"strings"
	"unicode"
)

// TextField escapes control characters within a single terminal table cell.
// The original data stays untouched for JSON output and route analysis.
func TextField(value string) string {
	return display(value, false)
}

// TextBlock preserves the CLI's line breaks and tabs in a network listing.
func TextBlock(value string) string {
	return display(value, true)
}

func display(value string, multiline bool) string {
	var b strings.Builder
	for _, r := range value {
		if unicode.IsPrint(r) || (multiline && (r == '\n' || r == '\t')) {
			b.WriteRune(r)
			continue
		}
		quoted := strconv.QuoteRune(r)
		b.WriteString(quoted[1 : len(quoted)-1])
	}
	return b.String()
}
