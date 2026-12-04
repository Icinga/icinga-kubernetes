package daemon

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icinga/icinga-go-library/config"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"go.uber.org/zap"
)

func TestApplySchemaIntegration(t *testing.T) {
	if os.Getenv("KDATABASE_TEST_TYPE") == "" {
		t.Skip("set KDATABASE_TEST_TYPE and the KDATABASE_TEST_* connection settings for an empty disposable database")
	}

	// Restore the password for repeated runs because FromEnv unsets it.
	t.Setenv("KDATABASE_TEST_PASSWORD", os.Getenv("KDATABASE_TEST_PASSWORD"))
	var cfg database.Config
	if err := config.FromEnv(&cfg, config.EnvOptions{Prefix: "KDATABASE_TEST_"}); err != nil {
		t.Fatal(err)
	}

	log := logging.NewLogger(zap.NewNop().Sugar(), time.Second)
	connect := func() *database.DB {
		t.Helper()

		db, err := database.NewDbFromConfig(&cfg, log, database.RetryConnectorCallbacks{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })

		return db
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	db := connect()
	hasSchema, err := db.HasTable(ctx, "kubernetes_schema")
	if err != nil {
		t.Fatal(err)
	}
	if hasSchema {
		t.Fatal("schema integration test requires an empty disposable database")
	}
	if err := ApplySchema(ctx, db, log); err != nil {
		t.Fatalf("initial schema import failed: %v", err)
	}

	clusterID := types.MakeUUID(uuid.New())
	const clusterName = "schema integration"
	if _, err := db.ExecContext(ctx, db.Rebind(`INSERT INTO "cluster" ("uuid", "name") VALUES (?, ?)`),
		clusterID, clusterName); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := connect()
	if err := ApplySchema(ctx, restarted, log); err != nil {
		t.Fatalf("schema check on restart failed: %v", err)
	}

	var versions []string
	if err := restarted.SelectContext(ctx, &versions, `SELECT "version" FROM "kubernetes_schema"`); err != nil {
		t.Fatal(err)
	}
	if len(versions) != 1 || versions[0] != "v0.5.0" {
		t.Errorf("schema versions after restart = %v, want [v0.5.0]", versions)
	}

	var storedName string
	if err := restarted.GetContext(ctx, &storedName, restarted.Rebind(`SELECT "name" FROM "cluster" WHERE "uuid" = ?`),
		clusterID); err != nil {
		t.Fatal(err)
	}
	if storedName != clusterName {
		t.Errorf("stored cluster name after restart = %q, want %q", storedName, clusterName)
	}
}
