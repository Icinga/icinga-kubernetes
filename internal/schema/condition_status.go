package schema

import (
	"database/sql/driver"
	"strings"
)

// ConditionStatus is the status of a Kubernetes resource condition: True, False, or Unknown.
//
// Its database value is lowercase, which matches the labels of the status enum column.
type ConditionStatus string

// Value implements the driver.Valuer interface.
func (s ConditionStatus) Value() (driver.Value, error) {
	return strings.ToLower(string(s)), nil
}

// Assert interface compliance.
var _ driver.Valuer = ConditionStatus("")
