package kdatabase

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

// timeBetween matches an int64 argument within [min, max].
type timeBetween struct{ min, max int64 }

func (b timeBetween) Match(v driver.Value) bool {
	n, ok := v.(int64)

	return ok && n >= b.min && n <= b.max
}

// TestDefaultCleanerUnit checks that the retention boundary is passed in the
// unit of the time column, and in milliseconds if no unit is set.
func TestDefaultCleanerUnit(t *testing.T) {
	const retention = time.Hour

	tests := []struct {
		name string
		unit time.Duration
		want time.Duration
	}{
		{"default", 0, time.Millisecond},
		{"milliseconds", time.Millisecond, time.Millisecond},
		{"nanoseconds", time.Nanosecond, time.Nanosecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock := newTestDB(t)
			c := &DefaultCleaner{Table: "test", PK: []string{"id"}, Column: "last_update", Unit: tt.unit}

			before := time.Now().Add(-retention).UnixNano() / int64(tt.want)
			after := time.Now().Add(time.Minute-retention).UnixNano() / int64(tt.want)
			mock.ExpectExec(strings.ReplaceAll(c.buildStmt(db.DriverName(), batchSize), ":time", "?")).
				WithArgs(timeBetween{before, after}).
				WillReturnResult(sqlmock.NewResult(0, 0))

			ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
			defer cancel()

			if err := c.cleanup(ctx, db, retention); err != nil {
				t.Error(err)
			}
		})
	}
}
