package kdatabase

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icinga/icinga-go-library/config"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-go-library/utils"
	"go.uber.org/zap"
)

func TestCascadeCleanupIntegration(t *testing.T) {
	if os.Getenv("KDATABASE_TEST_TYPE") == "" {
		t.Skip("set KDATABASE_TEST_TYPE and the KDATABASE_TEST_* connection settings for a disposable database")
	}

	// Restore the password for repeated runs because FromEnv unsets it.
	t.Setenv("KDATABASE_TEST_PASSWORD", os.Getenv("KDATABASE_TEST_PASSWORD"))
	var cfg database.Config
	if err := config.FromEnv(&cfg, config.EnvOptions{Prefix: "KDATABASE_TEST_"}); err != nil {
		t.Fatal(err)
	}

	db, err := NewFromConfig(&cfg, logging.NewLogger(zap.NewNop().Sugar(), time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	uuidType := "BINARY(16)"
	if db.DriverName() == database.PostgreSQL {
		uuidType = "cleanup_uuid"
		if _, err := db.ExecContext(ctx, `CREATE DOMAIN cleanup_uuid AS bytea CHECK (octet_length(VALUE) = 16)`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), testTimeout)
			defer cancel()
			if _, err := db.ExecContext(ctx, `DROP DOMAIN cleanup_uuid`); err != nil {
				t.Error(err)
			}
		})
	}
	tables := []struct {
		name    string
		columns string
	}{
		{"cleanup_resource", fmt.Sprintf("cluster_uuid %s NOT NULL, name VARCHAR(32) NOT NULL, deleted BIGINT", uuidType)},
		{"cleanup_child", fmt.Sprintf("resource_uuid %s NOT NULL", uuidType)},
		{"cleanup_grandchild", fmt.Sprintf("child_uuid %s NOT NULL", uuidType)},
	}
	for _, table := range tables {
		query := fmt.Sprintf("CREATE TABLE %s (uuid %s NOT NULL, %s, CONSTRAINT pk_%s PRIMARY KEY (uuid))",
			table.name, uuidType, table.columns, table.name)
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), testTimeout)
			defer cancel()
			if _, err := db.ExecContext(ctx, "DROP TABLE "+table.name); err != nil {
				t.Error(err)
			}
		})
	}

	cluster := types.MakeUUID(uuid.New())
	stale := newCleanupResource(cluster, "stale")
	recent := newCleanupResource(cluster, "recent")
	active := newCleanupResource(cluster, "active")
	other := newCleanupResource(types.MakeUUID(uuid.New()), "other cluster")
	resources := []database.Entity{stale, recent, active, other}
	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice(resources)); err != nil {
		t.Fatal(err)
	}

	deleted := []any{stale.UUID, recent.UUID, other.UUID}
	if err := db.SoftDeleteStreamed(ctx, stale, utils.ChanFromSlice(deleted)); err != nil {
		t.Fatal(err)
	}
	deletedQuery := db.Rebind(`SELECT "deleted" FROM "cleanup_resource" WHERE "uuid" = ?`)
	var recentDeleted int64
	if err := db.GetContext(ctx, &recentDeleted, deletedQuery, recent.UUID); err != nil {
		t.Fatalf("read recent resource's deletion timestamp: %v", err)
	}
	var activeDeleted sql.NullInt64
	if err := db.GetContext(ctx, &activeDeleted, deletedQuery, active.UUID); err != nil {
		t.Fatalf("read active resource's deletion timestamp: %v", err)
	}
	if activeDeleted.Valid {
		t.Fatalf("active resource was marked deleted at %d", activeDeleted.Int64)
	}

	const retention = time.Hour
	oldTimestamp := recentDeleted - 2*retention.Milliseconds()
	if _, err := db.ExecContext(ctx, db.Rebind(`UPDATE "cleanup_resource" SET "deleted" = ? WHERE "uuid" IN (?, ?)`),
		oldTimestamp, stale.UUID, other.UUID); err != nil {
		t.Fatal(err)
	}

	stale.Name = "updated"
	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice([]database.Entity{stale})); err != nil {
		t.Fatal(err)
	}
	if err := db.SoftDeleteStreamed(ctx, stale, utils.ChanFromSlice([]any{stale.UUID})); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Name    string
		Deleted sql.NullInt64
	}
	if err := db.GetContext(ctx, &stored, db.Rebind(`SELECT "name", "deleted" FROM "cleanup_resource" WHERE "uuid" = ?`),
		stale.UUID); err != nil {
		t.Fatal(err)
	}
	if stored.Name != "updated" || !stored.Deleted.Valid || stored.Deleted.Int64 != oldTimestamp {
		t.Fatalf("updated resource has name %q and deletion timestamp %v, want %q and %d",
			stored.Name, stored.Deleted, "updated", oldTimestamp)
	}

	cleaner := &CascadeCleaner{Entity: &cleanupResource{}, Column: "deleted", ClusterUuid: cluster}
	if err := cleaner.cleanup(ctx, db, retention); err != nil {
		t.Fatal(err)
	}

	want := [][]types.UUID{
		{recent.UUID, active.UUID, other.UUID},
		{recent.Child.UUID, active.Child.UUID, other.Child.UUID},
		{recent.Child.Grandchild.UUID, active.Child.Grandchild.UUID, other.Child.Grandchild.UUID},
	}
	for i, table := range tables {
		var ids []types.UUID
		if err := db.SelectContext(ctx, &ids, `SELECT "uuid" FROM `+table.name); err != nil {
			t.Fatal(err)
		}
		if len(ids) != len(want[i]) {
			t.Errorf("%s has rows %v, want %v", table.name, ids, want[i])
			continue
		}
		for _, id := range want[i] {
			if !slices.Contains(ids, id) {
				t.Errorf("%s is missing %s", table.name, id)
			}
		}
	}
}

type cleanupRow struct {
	EntityStub

	UUID types.UUID `db:"uuid"`
}

func (r cleanupRow) ID() database.ID { return r.UUID }

type cleanupResource struct {
	cleanupRow

	ClusterUUID types.UUID `db:"cluster_uuid"`
	Name        string
	Child       *cleanupChild `db:"-"`
}

func (r *cleanupResource) Relations() []Relation {
	return []Relation{HasOne(r.Child, WithForeignKey("resource_uuid"))}
}

type cleanupChild struct {
	cleanupRow

	ResourceUUID types.UUID         `db:"resource_uuid"`
	Grandchild   *cleanupGrandchild `db:"-"`
}

func (r *cleanupChild) Relations() []Relation {
	return []Relation{HasOne(r.Grandchild, WithForeignKey("child_uuid"))}
}

type cleanupGrandchild struct {
	cleanupRow

	ChildUUID types.UUID `db:"child_uuid"`
}

func newCleanupResource(cluster types.UUID, name string) *cleanupResource {
	resource := types.MakeUUID(uuid.New())
	child := types.MakeUUID(uuid.New())

	return &cleanupResource{
		UUID:        resource,
		ClusterUUID: cluster,
		Name:        name,
		Child: &cleanupChild{
			UUID:         child,
			ResourceUUID: resource,
			Grandchild: &cleanupGrandchild{
				UUID:      types.MakeUUID(uuid.New()),
				ChildUUID: child,
			},
		},
	}
}
