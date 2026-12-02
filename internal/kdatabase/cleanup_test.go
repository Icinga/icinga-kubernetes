package kdatabase

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
)

func TestDefaultCleanerBuildStmt(t *testing.T) {
	tests := []struct {
		name        string
		driverName  string
		clusterUuid types.UUID
		want        string
	}{
		{
			name:       "MySQL",
			driverName: database.MySQL,
			want:       `DELETE FROM "event" WHERE "created" < :time LIMIT 5000`,
		},
		{
			name:        "MySQL with cluster",
			driverName:  database.MySQL,
			clusterUuid: types.MakeUUID(uuid.New()),
			want:        `DELETE FROM "event" WHERE "created" < :time AND "cluster_uuid" = :cluster_uuid LIMIT 5000`,
		},
		{
			name:       "PostgreSQL",
			driverName: database.PostgreSQL,
			want:       `DELETE FROM "event" WHERE ("uuid") IN (SELECT "uuid" FROM "event" WHERE "created" < :time LIMIT 5000)`,
		},
		{
			name:        "PostgreSQL with cluster",
			driverName:  database.PostgreSQL,
			clusterUuid: types.MakeUUID(uuid.New()),
			want: `DELETE FROM "event" WHERE ("uuid") IN ` +
				`(SELECT "uuid" FROM "event" WHERE "created" < :time AND "cluster_uuid" = :cluster_uuid LIMIT 5000)`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &DefaultCleaner{
				Table:       "event",
				PK:          []string{"uuid"},
				Column:      "created",
				ClusterUuid: tt.clusterUuid,
			}

			if got := c.buildStmt(tt.driverName, batchSize); got != tt.want {
				t.Fatalf("unexpected cleanup statement: got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDefaultCleanerCleanupWithCluster(t *testing.T) {
	db, mock := NewTestDB(t)
	clusterUuid := types.MakeUUID(uuid.New())

	mock.ExpectExec(`DELETE FROM "event" WHERE "created" < ? AND "cluster_uuid" = ? LIMIT 5000`).
		WithArgs(sqlmock.AnyArg(), clusterUuid).
		WillReturnResult(sqlmock.NewResult(0, 1))

	c := &DefaultCleaner{
		Table:       "event",
		PK:          []string{"uuid"},
		Column:      "created",
		ClusterUuid: clusterUuid,
	}

	if err := c.cleanup(context.Background(), db, time.Hour); err != nil {
		t.Fatal(err)
	}
}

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
			db, mock := NewTestDB(t)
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
