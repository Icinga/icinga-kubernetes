package kdatabase

import (
	"context"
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
	db, mock := newTestDB(t)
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
