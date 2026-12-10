package schema

import (
	"database/sql/driver"
	"strings"
)

// Text is free-form text from the Kubernetes API, such as a condition message.
//
// Its database value has all NUL bytes removed, because PostgreSQL does not
// allow them in text columns. [github.com/icinga/icinga-go-library/types.String]
// removes them the same way.
type Text string

// Value implements the driver.Valuer interface.
func (t Text) Value() (driver.Value, error) {
	return strings.ReplaceAll(string(t), "\x00", ""), nil
}

// Assert interface compliance.
var _ driver.Valuer = Text("")
