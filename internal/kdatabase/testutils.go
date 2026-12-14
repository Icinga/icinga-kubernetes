package kdatabase

import (
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/creasty/defaults"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"
)

// NewTestDB returns a MySQL DB backed by sqlmock for tests. As the cascades
// execute their statements concurrently, sqlmock expects them in any order.
// The test fails if not all expected statements were executed by its end.
func NewTestDB(t testing.TB) (*DB, sqlmock.Sqlmock) {
	t.Helper()

	conn, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}

	return newTestDBWithConn(t, conn, mock), mock
}

// newTestDBWithConn returns a MySQL DB that uses conn, the connection of mock.
func newTestDBWithConn(t testing.TB, conn *sql.DB, mock sqlmock.Sqlmock) *DB {
	t.Helper()

	cfg := &database.Config{}

	err := defaults.Set(cfg)
	if err != nil {
		t.Fatal(err)
	}

	db, err := NewFromConfig(cfg, logging.NewLogger(zap.NewNop().Sugar(), time.Second))
	if err != nil {
		t.Fatal(err)
	}

	mock.MatchExpectationsInOrder(false)

	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}

		_ = conn.Close()
	})

	// NewFromConfig does not connect yet, so its connection pool can simply be
	// replaced. The mapper of icinga-go-library is kept, as it maps field names
	// to the same columns as the statements built from them.
	mocked := sqlx.NewDb(conn, database.MySQL)
	mocked.Mapper = db.Mapper
	_ = db.Close()
	db.DB.DB = mocked

	return db
}
