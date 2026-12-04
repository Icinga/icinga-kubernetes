package schema

import (
	"strings"

	"github.com/icinga/icinga-go-library/database"
)

// DisplayTextFormatter returns a function that prepares display text for the database.
func DisplayTextFormatter(driverName string) func(string) string {
	if driverName == database.PostgreSQL {
		return normalizePostgresText
	}

	return func(text string) string { return text }
}

// normalizePostgresText replaces invalid UTF-8 sequences and NUL bytes in display text.
// PostgreSQL text columns reject both.
func normalizePostgresText(text string) string {
	const replacement = "\uFFFD"
	return strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", replacement), replacement)
}
