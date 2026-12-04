package daemon

import (
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/icinga/icinga-go-library/database"
	"github.com/jmoiron/sqlx"
)

func TestCheckSchemaVersion(t *testing.T) {
	tests := []struct {
		name        string
		driver      string
		version     string
		wantVersion string
		wantError   string
	}{
		{"released MySQL", database.MySQL, "0.4.0", "v0.4.0", ""},
		{"current MySQL", database.MySQL, "v0.5.0", "", ""},
		{"older MySQL", database.MySQL, "0.3.0", "", "is not a valid semantic version"},
		{"current PostgreSQL", database.PostgreSQL, "v0.5.0", "", ""},
		{"unsupported PostgreSQL marker", database.PostgreSQL, "0.4.0", "", "is not a valid semantic version"},
		{"newer PostgreSQL", database.PostgreSQL, "v0.6.0", "", "cannot downgrade schema automatically"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()

			db := &database.DB{DB: sqlx.NewDb(conn, tt.driver)}
			mock.ExpectQuery(`SELECT "version" FROM kubernetes_schema ORDER BY "id" DESC LIMIT 1`).
				WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(tt.version))

			got, err := checkSchemaVersion(t.Context(), db, "v0.5.0")
			switch {
			case tt.wantError == "" && err != nil:
				t.Errorf("checkSchemaVersion returned %v", err)
			case tt.wantError != "" && (err == nil || !strings.Contains(err.Error(), tt.wantError)):
				t.Errorf("checkSchemaVersion returned %v, want an error containing %q", err, tt.wantError)
			}
			if got != tt.wantVersion {
				t.Errorf("checkSchemaVersion returned version %q, want %q", got, tt.wantVersion)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}
