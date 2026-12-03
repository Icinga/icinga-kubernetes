package kdatabase

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/utils"
)

const testTimeout = time.Second * 10

func TestUpsertStreamedCascadingWithoutRelations(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)
	upserted := &collector[database.Entity]{}

	l1, l2 := uuid.New(), uuid.New()
	labels := []database.Entity{&testLabel{Uuid: l1}, &testLabel{Uuid: l2}}

	mock.ExpectExec(upsert("test_label", 2)).WithArgs(l1, l2).WillReturnResult(sqlmock.NewResult(0, 2))

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice(labels), upserted.onSuccess); err != nil {
		t.Fatal(err)
	}

	want := entityIds(labels...)
	got := entityIds(upserted.all()...)
	if !slices.Equal(got, want) {
		t.Errorf("callback: got %v, want %v", got, want)
	}
}

func TestUpsertStreamedCascadingWithRelations(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)
	upserted := &collector[database.Entity]{}

	p1, p2 := uuid.New(), uuid.New()
	l1, l2, l3, l4 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	c1, t1, n1 := uuid.New(), uuid.New(), uuid.New()

	first := &testParent{
		Uuid:         p1,
		Labels:       []testLabel{{Uuid: l1}, {Uuid: l2}},
		PrimaryLabel: &testLabel{Uuid: l3},
		Children:     []*testChild{{Uuid: c1, Toys: []testToy{{Uuid: t1}}}},
		Notes:        []testNote{{Uuid: n1}},
	}
	second := &testParent{
		Uuid:   p2,
		Labels: []testLabel{{Uuid: l4}},
	}

	mock.ExpectExec(upsert("test_parent", 2)).WithArgs(p1, p2).WillReturnResult(sqlmock.NewResult(0, 2))
	// Labels and PrimaryLabel share the stream of their table, so they are
	// upserted together, but in no particular order, as each relation is
	// streamed concurrently. The nil PrimaryLabel of the second parent is
	// skipped.
	labels := oneOf{l1, l2, l3, l4}
	mock.ExpectExec(upsert("test_label", 4)).WithArgs(labels, labels, labels, labels).WillReturnResult(sqlmock.NewResult(0, 4))
	mock.ExpectExec(upsert("test_child", 1)).WithArgs(c1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(upsert("test_toy", 1)).WithArgs(t1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(upsert("test_note", 1)).WithArgs(n1).WillReturnResult(sqlmock.NewResult(0, 1))

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice([]database.Entity{first, second}), upserted.onSuccess); err != nil {
		t.Fatal(err)
	}

	want := entityIds(first, second)
	got := entityIds(upserted.all()...)
	if !slices.Equal(got, want) {
		t.Errorf("callback: got %v, want %v", got, want)
	}
}

func TestUpsertStreamedCascadingReplacingRelations(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)

	p1, p2 := uuid.New(), uuid.New()
	l1, l2, l3, l4, n1 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()

	parents := []database.Entity{
		&testReplacingParent{Uuid: p1, Labels: []testLabel{{Uuid: l1}, {Uuid: l2}}},
		&testReplacingParent{Uuid: p2, Notes: []testNote{{Uuid: n1}}},
		&testReplacingParent{
			Uuid:         p1,
			Labels:       []testLabel{{Uuid: l3}},
			PrimaryLabel: &testLabel{testRow{Uuid: l4}},
		},
	}

	// The upsert splits on the second version of p1.
	mock.ExpectExec(upsert("test_replacing_parent", 2)).WithArgs(p1, p2).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(upsert("test_replacing_parent", 1)).WithArgs(p1).WillReturnResult(sqlmock.NewResult(0, 1))
	// Labels and PrimaryLabel share the table and are replaced together. Only
	// the last version of p1 counts, and p2 has no labels left at all.
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "test_label" WHERE "parent_uuid" IN (?, ?)`).WithArgs(p1, p2).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(upsert("test_label", 2)).WithArgs(l3, l4).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()
	// Notes are upserted as usual.
	mock.ExpectExec(upsert("test_note", 1)).WithArgs(n1).WillReturnResult(sqlmock.NewResult(0, 1))

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice(parents)); err != nil {
		t.Fatal(err)
	}
}

func TestUpsertStreamedCascadingReplacingInBatches(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)
	db.Options.MaxRowsPerTransaction = 2

	p1, p2, p3 := uuid.New(), uuid.New(), uuid.New()
	l1, l2, l3, l4, n1 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()

	parents := []database.Entity{
		&testReplacingParent{Uuid: p1, Labels: []testLabel{{Uuid: l1}}, Notes: []testNote{{Uuid: n1}}},
		&testReplacingParent{Uuid: p2, Labels: []testLabel{{Uuid: l2}, {Uuid: l3}, {Uuid: l4}}},
		&testReplacingParent{Uuid: p3},
	}

	mock.ExpectExec(upsert("test_replacing_parent", 3)).WithArgs(p1, p2, p3).WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectExec(upsert("test_note", 1)).WithArgs(n1).WillReturnResult(sqlmock.NewResult(0, 1))
	// p2 is over the limit alone, so it gets its own batch. p3 has no labels,
	// so it joins that batch just for its delete.
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "test_label" WHERE "parent_uuid" IN (?)`).WithArgs(p1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(upsert("test_label", 1)).WithArgs(l1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "test_label" WHERE "parent_uuid" IN (?, ?)`).WithArgs(p2, p3).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(upsert("test_label", 3)).WithArgs(l2, l3, l4).WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectCommit()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice(parents)); err != nil {
		t.Fatal(err)
	}
}

func TestUpsertStreamedCascadingReplacingDropsDuplicateRows(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)

	p1 := uuid.New()
	l1, l2, n1 := uuid.New(), uuid.New(), uuid.New()

	// The same label twice would make PostgreSQL fail the whole INSERT.
	parents := []database.Entity{
		&testReplacingParent{
			Uuid:   p1,
			Labels: []testLabel{{Uuid: l1}, {Uuid: l2}, {Uuid: l1}},
			Notes:  []testNote{{Uuid: n1}},
		},
	}

	mock.ExpectExec(upsert("test_replacing_parent", 1)).WithArgs(p1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(upsert("test_note", 1)).WithArgs(n1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "test_label" WHERE "parent_uuid" IN (?)`).WithArgs(p1).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(upsert("test_label", 2)).WithArgs(l1, l2).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice(parents)); err != nil {
		t.Fatal(err)
	}
}

func TestLastRows(t *testing.T) {
	t.Parallel()

	a, b := uuid.New(), uuid.New()
	first, second, other, third := &testLabel{Uuid: a}, &testLabel{Uuid: a}, &testLabel{Uuid: b}, &testLabel{Uuid: a}

	got := lastRows([]database.Entity{first, other, second, third})
	want := []database.Entity{third, other}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	if got := lastRows(nil); len(got) != 0 {
		t.Errorf("got %v for no rows, want none", got)
	}
}

func TestBatchReplacements(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		rows    []int // rows of each entity
		maxRows int
		want    [][]int // indexes of the entities in each batch
	}{
		{"none", nil, 4, nil},
		{"exactly at the limit", []int{2, 2}, 4, [][]int{{0, 1}}},
		{"over the limit", []int{2, 3}, 4, [][]int{{0}, {1}}},
		{"entity over the limit alone", []int{1, 5, 1}, 4, [][]int{{0}, {1}, {2}}},
		{"entity without rows joins a full batch", []int{5, 0}, 4, [][]int{{0, 1}}},
		{"entity without rows does not end up alone", []int{0, 5}, 4, [][]int{{0, 1}}},
		{"entities without rows share a batch", []int{0, 0, 0}, 4, [][]int{{0, 1, 2}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var replacements []replacement
			index := make(map[string]int)
			for i, n := range tt.rows {
				r := replacement{id: uuid.New()}
				for range n {
					r.rows = append(r.rows, &testLabel{testRow{Uuid: uuid.New()}})
				}
				replacements = append(replacements, r)
				index[r.id.String()] = i
			}

			var got [][]int
			for _, batch := range batchReplacements(replacements, tt.maxRows) {
				var indexes []int
				for _, r := range batch {
					indexes = append(indexes, index[r.id.String()])
				}
				got = append(got, indexes)
			}

			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("got batches %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReplaceRowsSplitsDelete(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)
	mock.MatchExpectationsInOrder(true)
	db.replaceTxOptions = &sql.TxOptions{Isolation: sql.LevelReadCommitted}

	ids := make([]any, maxIdsPerReplaceDelete+1)
	args := make([]driver.Value, len(ids))
	for i := range ids {
		id := uuid.New()
		ids[i], args[i] = id, id
	}
	label := &testLabel{testRow{Uuid: uuid.New()}}
	deleteStmt := func(n int) string {
		return fmt.Sprintf(
			`DELETE FROM "test_label" WHERE "parent_uuid" IN (%s)`,
			strings.TrimSuffix(strings.Repeat("?, ", n), ", "),
		)
	}

	// All deletes come first and share the transaction with the upsert.
	mock.ExpectBegin()
	mock.ExpectExec(deleteStmt(maxIdsPerReplaceDelete)).
		WithArgs(args[:maxIdsPerReplaceDelete]...).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(deleteStmt(1)).WithArgs(args[maxIdsPerReplaceDelete:]...).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(upsert("test_label", 1)).WithArgs(label.Uuid).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	rel := HasMany([]testLabel{}, WithForeignKey("parent_uuid"))
	stmt, placeholders := db.BuildUpsertStmt(label)
	if err := db.ReplaceRows(ctx, rel, ids, []database.Entity{label}, stmt, placeholders); err != nil {
		t.Fatal(err)
	}
}

// TestReplaceRowsInOneTransaction checks that the deletes and the upsert run
// in one transaction, which is committed, or rolled back if the upsert fails.
// The pool has one connection, so a statement outside the transaction would
// wait for it until the deadline.
func TestReplaceRowsInOneTransaction(t *testing.T) {
	t.Parallel()

	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%v", fail), func(t *testing.T) {
			t.Parallel()

			db, mock := NewTestDB(t)
			mock.MatchExpectationsInOrder(true)
			db.SetMaxOpenConns(1)

			p, l := uuid.New(), uuid.New()
			label := &testLabel{testRow{Uuid: l}}

			mock.ExpectBegin()
			mock.ExpectExec(`DELETE FROM "test_label" WHERE "parent_uuid" IN (?)`).
				WithArgs(p).
				WillReturnResult(sqlmock.NewResult(0, 1))
			ins := mock.ExpectExec(upsert("test_label", 1)).WithArgs(l)
			if fail {
				ins.WillReturnError(errors.New("insert failed")) // Not retryable.
				mock.ExpectRollback()
			} else {
				ins.WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			}

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			rel := HasMany([]testLabel{}, WithForeignKey("parent_uuid"))
			stmt, placeholders := db.BuildUpsertStmt(label)
			err := db.ReplaceRows(ctx, rel, []any{p}, []database.Entity{label}, stmt, placeholders)
			if (err != nil) != fail {
				t.Fatalf("got error %v, want failure %v", err, fail)
			}
		})
	}
}

// TestReplaceRowsIsolation checks that ReplaceRows begins its transaction with
// the options chosen by SetUpReplaceIsolation.
func TestReplaceRowsIsolation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		options *sql.TxOptions
		want    driver.IsolationLevel
	}{
		{"not set up", nil, driver.IsolationLevel(sql.LevelDefault)},
		{"read committed", &sql.TxOptions{Isolation: sql.LevelReadCommitted}, driver.IsolationLevel(sql.LevelReadCommitted)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			db, mock, txOptions := newTestDBWithTxOptions(t)
			db.replaceTxOptions = tt.options

			id := uuid.New()
			label := &testLabel{testRow{Uuid: uuid.New()}}

			mock.ExpectBegin()
			mock.ExpectExec(`DELETE FROM "test_label" WHERE "parent_uuid" IN (?)`).
				WithArgs(id).
				WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec(upsert("test_label", 1)).WithArgs(label.Uuid).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()

			ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
			t.Cleanup(cancel)

			rel := HasMany([]testLabel{}, WithForeignKey("parent_uuid"))
			stmt, placeholders := db.BuildUpsertStmt(label)
			if err := db.ReplaceRows(ctx, rel, []any{id}, []database.Entity{label}, stmt, placeholders); err != nil {
				t.Fatal(err)
			}

			want := []driver.TxOptions{{Isolation: tt.want}}
			if got := txOptions(); !slices.Equal(got, want) {
				t.Errorf("got transaction options %v, want %v", got, want)
			}
		})
	}
}

func TestSetUpReplaceIsolation(t *testing.T) {
	t.Parallel()

	const query = `SHOW SESSION VARIABLES WHERE Variable_name IN ('log_bin', 'binlog_format')`

	tests := []struct {
		name         string
		binlogFormat string
		err          error
		want         sql.IsolationLevel
	}{
		{"statement binlog", "STATEMENT", nil, sql.LevelDefault},
		{"row binlog", "ROW", nil, sql.LevelReadCommitted},
		{"query fails", "", errors.New("access denied"), sql.LevelDefault},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			db, mock := NewTestDB(t)
			if tt.err != nil {
				mock.ExpectQuery(query).WillReturnError(tt.err)
			} else {
				mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
					AddRow("binlog_format", tt.binlogFormat).
					AddRow("log_bin", "ON"))
			}

			got, err := db.SetUpReplaceIsolation(t.Context())
			if (err != nil) != (tt.err != nil) {
				t.Fatalf("got error %v, want %v", err, tt.err)
			}
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
			if (db.replaceTxOptions == nil) != (tt.err != nil) {
				t.Errorf("got options %v, want them set only on success", db.replaceTxOptions)
			}
		})
	}
}

func TestReplaceIsolation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		driverName   string
		logBin       string
		binlogFormat string
		want         sql.IsolationLevel
	}{
		{"statement binlog", database.MySQL, "ON", "STATEMENT", sql.LevelDefault},
		{"row binlog", database.MySQL, "ON", "ROW", sql.LevelReadCommitted},
		{"mixed binlog", database.MySQL, "ON", "MIXED", sql.LevelReadCommitted},
		{"statement without binlog", database.MySQL, "OFF", "STATEMENT", sql.LevelReadCommitted},
		{"no binlog_format variable", database.MySQL, "ON", "", sql.LevelReadCommitted},
		{"postgresql", database.PostgreSQL, "", "", sql.LevelReadCommitted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := replaceIsolation(tt.driverName, tt.logBin, tt.binlogFormat); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUpsertStreamedCascadingRejectsReplacing(t *testing.T) {
	t.Parallel()

	// Each case checks the reason, as an invalid relation that slips through
	// also fails, but only later on an unexpected statement.
	tests := []struct {
		name   string
		entity database.Entity
		want   string
	}{
		{"rows with relations", &testInvalidParent{relations: []Relation{
			HasMany([]*testChild(nil), WithForeignKey("parent_uuid"), WithReplaceOnUpsert()),
		}}, "relations of their own"},
		{"no foreign key", &testInvalidParent{relations: []Relation{
			HasMany([]testLabel(nil), WithReplaceOnUpsert()),
		}}, `relation of "test_invalid_parent" to "test_label" has no foreign key`},
		{"no foreign key besides one", &testInvalidParent{relations: []Relation{
			HasMany([]testLabel(nil), WithForeignKey("parent_uuid"), WithReplaceOnUpsert()),
			HasMany([]testLabel(nil), WithReplaceOnUpsert()),
		}}, "no foreign key"},
		{"different foreign keys", &testInvalidParent{relations: []Relation{
			HasMany([]testLabel(nil), WithForeignKey("parent_uuid"), WithReplaceOnUpsert()),
			HasMany([]testLabel(nil), WithForeignKey("other_uuid"), WithReplaceOnUpsert()),
		}}, "different foreign keys"},
		{"replaced and upserted", &testInvalidParent{relations: []Relation{
			HasMany([]testLabel(nil), WithForeignKey("parent_uuid"), WithReplaceOnUpsert()),
			HasMany([]testLabel(nil), WithForeignKey("parent_uuid")),
		}}, "both replace and upsert"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			db, _ := NewTestDB(t)

			ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
			t.Cleanup(cancel)

			err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice([]database.Entity{tt.entity}))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got error %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestUpsertStreamedCascadingWithNilCallback(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)

	l1 := uuid.New()

	mock.ExpectExec(upsert("test_label", 1)).WithArgs(l1).WillReturnResult(sqlmock.NewResult(0, 1))

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	// Syncs without a callback pass nil, which icinga-go-library would call.
	if err := db.UpsertStreamedCascading(ctx, utils.ChanFromSlice([]database.Entity{&testLabel{Uuid: l1}}), nil); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteStreamedCascadingWithoutRelations(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)
	deleted := &collector[any]{}

	n1, n2 := uuid.New(), uuid.New()

	mock.ExpectExec(`DELETE FROM "test_note" WHERE "uuid" IN (?, ?)`).WithArgs(n1, n2).WillReturnResult(sqlmock.NewResult(0, 2))

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	if err := db.DeleteStreamedCascading(ctx, &testNote{}, utils.ChanFromSlice([]any{n1, n2}), deleted.onSuccess); err != nil {
		t.Fatal(err)
	}

	want := strs(n1, n2)
	got := strs(deleted.all()...)
	if !slices.Equal(got, want) {
		t.Errorf("callback: got %v, want %v", got, want)
	}
}

func TestDeleteStreamedCascadingWithRelations(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)
	deleted := &collector[any]{}

	p1, p2 := uuid.New(), uuid.New()
	c1, c2, c3 := uuid.New(), uuid.New(), uuid.New()

	mock.ExpectExec(`DELETE FROM "test_parent" WHERE "uuid" IN (?, ?)`).WithArgs(p1, p2).WillReturnResult(sqlmock.NewResult(0, 2))
	// Labels and PrimaryLabel are both deleted by their foreign key.
	for range 2 {
		mock.ExpectExec(`DELETE FROM "test_label" WHERE "parent_uuid" IN (?, ?)`).WithArgs(p1, p2).WillReturnResult(sqlmock.NewResult(0, 2))
	}
	// Children have relations of their own, so their ids are looked up to
	// delete them and their toys by these ids. The ids are binary, as they are
	// scanned into types.UUID.
	mock.ExpectQuery(`SELECT "uuid" FROM "test_child" WHERE "parent_uuid" IN (?, ?)`).
		WithArgs(p1, p2).
		WillReturnRows(sqlmock.NewRows([]string{"uuid"}).AddRow(c1[:]).AddRow(c2[:]).AddRow(c3[:]))
	mock.ExpectExec(`DELETE FROM "test_child" WHERE "uuid" IN (?, ?, ?)`).WithArgs(c1[:], c2[:], c3[:]).WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectExec(`DELETE FROM "test_toy" WHERE "child_uuid" IN (?, ?, ?)`).WithArgs(c1[:], c2[:], c3[:]).WillReturnResult(sqlmock.NewResult(0, 3))
	// Notes are not deleted, as their relation is WithoutCascadeDelete.

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	if err := db.DeleteStreamedCascading(ctx, &testParent{}, utils.ChanFromSlice([]any{p1, p2}), deleted.onSuccess); err != nil {
		t.Fatal(err)
	}

	want := strs(p1, p2)
	got := strs(deleted.all()...)
	if !slices.Equal(got, want) {
		t.Errorf("callback: got %v, want %v", got, want)
	}
}

func TestDeleteStreamedCascadingWithNilCallback(t *testing.T) {
	t.Parallel()

	db, mock := NewTestDB(t)

	n1 := uuid.New()

	mock.ExpectExec(`DELETE FROM "test_note" WHERE "uuid" IN (?)`).WithArgs(n1).WillReturnResult(sqlmock.NewResult(0, 1))

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	t.Cleanup(cancel)

	// Syncs without a callback pass nil, which icinga-go-library would call.
	if err := db.DeleteStreamedCascading(ctx, &testNote{}, utils.ChanFromSlice([]any{n1}), nil); err != nil {
		t.Fatal(err)
	}
}

func TestBuildDeleteStmt(t *testing.T) {
	t.Parallel()

	db := &DB{}

	if got, want := db.BuildDeleteStmt(&testNote{}), `DELETE FROM "test_note" WHERE "uuid" IN (?)`; got != want {
		t.Errorf("entity: got %q, want %q", got, want)
	}

	rel := HasMany([]testLabel(nil), WithForeignKey("parent_uuid"))
	if got, want := db.BuildDeleteStmt(rel), `DELETE FROM "test_label" WHERE "parent_uuid" IN (?)`; got != want {
		t.Errorf("relation: got %q, want %q", got, want)
	}
}

// testRow provides the uuid column and the database.Entity methods of the test entities.
type testRow struct {
	EntityStub
	Uuid uuid.UUID
}

func (r testRow) ID() database.ID { return r.Uuid }

// testParent has every kind of relation the cascades handle: plain ones, one
// to the same table, one to entities with relations of their own, and one
// without cascading deletes.
type testParent struct {
	testRow
	Labels       []testLabel  `db:"-"`
	PrimaryLabel *testLabel   `db:"-"`
	Children     []*testChild `db:"-"`
	Notes        []testNote   `db:"-"`
}

func (p *testParent) Relations() []Relation {
	fk := WithForeignKey("parent_uuid")

	return []Relation{
		HasMany(p.Labels, fk),
		HasOne(p.PrimaryLabel, fk),
		HasMany(p.Children, fk),
		HasMany(p.Notes, fk, WithoutCascadeDelete()),
	}
}

// testReplacingParent replaces its labels on upsert, two relations of which
// share the table, and upserts its notes.
type testReplacingParent struct {
	testRow
	Labels       []testLabel `db:"-"`
	PrimaryLabel *testLabel  `db:"-"`
	Notes        []testNote  `db:"-"`
}

func (p *testReplacingParent) Relations() []Relation {
	fk := WithForeignKey("parent_uuid")

	return []Relation{
		HasMany(p.Labels, fk, WithReplaceOnUpsert()),
		HasOne(p.PrimaryLabel, fk, WithReplaceOnUpsert()),
		HasMany(p.Notes, fk),
	}
}

// testInvalidParent has the given relations, which UpsertStreamedCascading rejects.
type testInvalidParent struct {
	testRow
	relations []Relation
}

func (p *testInvalidParent) Relations() []Relation {
	return p.relations
}

type testChild struct {
	testRow
	Toys []testToy `db:"-"`
}

func (c *testChild) Relations() []Relation {
	return []Relation{HasMany(c.Toys, WithForeignKey("child_uuid"))}
}

type testLabel struct {
	testRow
}

type testNote struct {
	testRow
}

type testToy struct {
	testRow
}

// newTestDBWithTxOptions is NewTestDB, but also returns a function that
// reports the options of the transactions begun so far, which sqlmock ignores.
func newTestDBWithTxOptions(t *testing.T) (*DB, sqlmock.Sqlmock, func() []driver.TxOptions) {
	t.Helper()

	dsn := "tx_options_" + uuid.NewString()
	mockConn, mock, err := sqlmock.NewWithDSN(dsn, sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mockConn.Close() })

	c := &txOptionsConnector{dsn: dsn, drv: mockConn.Driver()}

	return newTestDBWithConn(t, sql.OpenDB(c), mock), mock, c.recorded
}

// mockConn is what database/sql uses of a sqlmock connection.
type mockConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.NamedValueChecker
	driver.Pinger
}

// txOptionsConnector connects to the sqlmock connection of dsn and records
// the options of every transaction begun on it.
type txOptionsConnector struct {
	dsn string
	drv driver.Driver

	mu   sync.Mutex
	opts []driver.TxOptions
}

func (c *txOptionsConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}

	mc, ok := conn.(mockConn)
	if !ok {
		return nil, fmt.Errorf("connection %T lacks methods of sqlmock", conn)
	}

	return txOptionsConn{mc, c}, nil
}

func (c *txOptionsConnector) Driver() driver.Driver {
	return c.drv
}

// recorded returns the options of the transactions begun so far.
func (c *txOptionsConnector) recorded() []driver.TxOptions {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.opts)
}

// txOptionsConn records the options of BeginTx with its connector.
type txOptionsConn struct {
	mockConn
	connector *txOptionsConnector
}

func (c txOptionsConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.connector.mu.Lock()
	c.connector.opts = append(c.connector.opts, opts)
	c.connector.mu.Unlock()

	return c.mockConn.BeginTx(ctx, opts)
}

// upsert returns the statement that UpsertStreamed of icinga-go-library
// executes on MySQL to upsert rows of the test entities into table.
func upsert(table string, rows int) string {
	values := strings.TrimSuffix(strings.Repeat("(?),", rows), ",")

	return fmt.Sprintf(`INSERT INTO %q ("uuid") VALUES %s ON DUPLICATE KEY UPDATE "uuid" = VALUES("uuid")`, table, values)
}

// oneOf matches an argument that is one of the ids, for rows whose arguments
// are bound in no particular order.
type oneOf []uuid.UUID

func (ids oneOf) Match(v driver.Value) bool {
	return slices.ContainsFunc(ids, func(id uuid.UUID) bool {
		return v == id.String()
	})
}

// collector collects the rows passed to its onSuccess callback.
type collector[T any] struct {
	mu   sync.Mutex
	rows []T
}

func (c *collector[T]) onSuccess(_ context.Context, rows []T) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.rows = append(c.rows, rows...)

	return nil
}

func (c *collector[T]) all() []T {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.rows)
}

// strs returns the sorted string forms of values.
func strs(values ...any) []string {
	s := make([]string, 0, len(values))
	for _, value := range values {
		s = append(s, fmt.Sprint(value))
	}
	slices.Sort(s)

	return s
}

// entityIds returns the sorted string forms of the ids of entities.
func entityIds(entities ...database.Entity) []string {
	ids := make([]any, 0, len(entities))
	for _, entity := range entities {
		ids = append(ids, entity.ID())
	}

	return strs(ids...)
}
