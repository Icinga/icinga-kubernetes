package kdatabase

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/icinga/icinga-go-library/backoff"
	"github.com/icinga/icinga-go-library/com"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/retry"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/multiplex"
	"github.com/jmoiron/sqlx"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"
)

// maxIdsPerReplaceDelete is the maximum number of ids in one DELETE of
// ReplaceRows. With thousands of ids, MySQL and MariaDB scan the whole table
// instead of using the index of the foreign key. That locks far more rows, so
// concurrent replacements wait on or deadlock each other.
const maxIdsPerReplaceDelete = 100

// DB is a wrapper around database.DB with additional relation handling.
type DB struct {
	*database.DB

	// replaceTxOptions are the options of the transactions of ReplaceRows, as
	// chosen by SetUpReplaceIsolation. nil uses the default isolation level.
	replaceTxOptions *sql.TxOptions
}

// SetUpReplaceIsolation chooses the isolation level of the transactions of
// ReplaceRows and returns it. It is READ COMMITTED, which takes no gap locks,
// so concurrent replacements deadlock far less than at REPEATABLE READ, the
// default of MySQL and MariaDB. Both reject writes to InnoDB at READ COMMITTED
// with statement-based binary logging though, so then it keeps the default.
// Call it once the database is reachable and before rows are replaced. On
// error, the default level stays.
func (db *DB) SetUpReplaceIsolation(ctx context.Context) (sql.IsolationLevel, error) {
	var logBin, binlogFormat string

	if db.DriverName() == database.MySQL {
		var vars []struct {
			Name  string `db:"Variable_name"`
			Value string `db:"Value"`
		}
		// SHOW returns no row instead of an error for an unknown variable.
		if err := db.SelectContext(
			ctx, &vars, `SHOW SESSION VARIABLES WHERE Variable_name IN ('log_bin', 'binlog_format')`,
		); err != nil {
			return sql.LevelDefault, errors.Wrap(err, "cannot query binary logging variables")
		}

		for _, v := range vars {
			switch v.Name {
			case "log_bin":
				logBin = v.Value
			case "binlog_format":
				binlogFormat = v.Value
			}
		}
	}

	level := replaceIsolation(db.DriverName(), logBin, binlogFormat)
	db.replaceTxOptions = &sql.TxOptions{Isolation: level}

	return level, nil
}

// replaceIsolation returns the isolation level for ReplaceRows, given the
// values of log_bin and binlog_format for MySQL. See SetUpReplaceIsolation.
func replaceIsolation(driverName, logBin, binlogFormat string) sql.IsolationLevel {
	if driverName == database.MySQL && strings.EqualFold(logBin, "ON") && strings.EqualFold(binlogFormat, "STATEMENT") {
		return sql.LevelDefault
	}

	return sql.LevelReadCommitted
}

// NewFromConfig returns a new DB for the database configured in cfg. It uses
// NewDbFromConfig of icinga-go-library, which also sets the ANSI_QUOTES SQL
// mode for MySQL that the built statements rely on. No connection is opened
// yet, so use Ping to check that the database is reachable. All database
// logs go to log.
func NewFromConfig(cfg *database.Config, log *logging.Logger) (*DB, error) {
	db, err := database.NewDbFromConfig(cfg, log, database.RetryConnectorCallbacks{})
	if err != nil {
		return nil, err
	}

	return &DB{DB: db}, nil
}

// BuildSoftDeleteStmt returns an UPDATE statement that marks rows as deleted
// at the current time of the database clock.
func (db *DB) BuildSoftDeleteStmt(from any) string {
	return fmt.Sprintf(
		`UPDATE %q SET "deleted" = %s WHERE "uuid" IN (?) AND "deleted" IS NULL`,
		database.TableName(from),
		unixMilliNow(db.DriverName()),
	)
}

// unixMilliNow returns an SQL expression for the current time of the database
// clock in Unix milliseconds for the specified database driver.
func unixMilliNow(driverName string) string {
	switch driverName {
	case database.MySQL:
		return `UNIX_TIMESTAMP() * 1000`
	case database.PostgreSQL:
		// EXTRACT returns a numeric. Comparing the bigint "deleted" column with
		// a numeric converts the column, which rules out its index.
		return `(EXTRACT(EPOCH FROM NOW()) * 1000)::bigint`
	default:
		panic(fmt.Sprintf("invalid database driver %s", driverName))
	}
}

// BuildDeleteStmt returns a DELETE statement for the given struct.
func (db *DB) BuildDeleteStmt(from any) string {
	var column string
	if relation, ok := from.(Relation); ok {
		column = relation.ForeignKey()
	} else {
		column = "uuid"
	}

	return fmt.Sprintf(
		`DELETE FROM %q WHERE %q IN (?)`,
		database.TableName(from),
		column,
	)
}

// SoftDeleteStreamed marks the specified ids as deleted via BulkExec.
// The deleted timestamp is intentionally not part of the entity structs,
// so later upserts cannot clear a previously recorded logical deletion.
func (db *DB) SoftDeleteStreamed(ctx context.Context, from any, ids <-chan any, onSuccess ...database.OnSuccess[any]) error {
	return db.BulkExec(
		ctx,
		db.BuildSoftDeleteStmt(from),
		db.Options.MaxPlaceholdersPerStatement,
		db.GetSemaphoreForTable(database.TableName(from)),
		ids,
		withoutNil(onSuccess)...,
	)
}

// streamChildIds streams the ids of the related rows that reference one of the
// parent ids through the foreign key of relation into childIds.
func (db *DB) streamChildIds(ctx context.Context, relation Relation, parentIds <-chan any, childIds chan<- any) error {
	query := fmt.Sprintf(
		`SELECT "uuid" FROM %q WHERE %q IN (?)`,
		database.TableName(relation),
		relation.ForeignKey(),
	)

	for batch := range com.Bulk(ctx, parentIds, db.Options.MaxPlaceholdersPerStatement, com.NeverSplit[any]) {
		var ids []types.UUID

		stmt, args, err := sqlx.In(query, batch)
		if err != nil {
			return errors.Wrapf(err, "cannot build placeholders for %q", query)
		}

		if err := retry.WithBackoff(
			ctx,
			func(ctx context.Context) error {
				ids = nil

				return db.SelectContext(ctx, &ids, db.Rebind(stmt), args...)
			},
			retry.Retryable,
			backoff.DefaultBackoff,
			db.GetDefaultRetrySettings(),
		); err != nil {
			return database.CantPerformQuery(err, query)
		}

		for _, id := range ids {
			select {
			case childIds <- id:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}

	return ctx.Err()
}

// deleteStreamed deletes the rows of from, an entity or a relation, whose uuid
// or, for a relation, whose foreign key is one of ids.
//
// It replaces DeleteStreamed of icinga-go-library, which always deletes by an
// id column and only takes entities. Defining BuildDeleteStmt locally does not
// change that, as the library's DeleteStreamed always calls its own.
func (db *DB) deleteStreamed(ctx context.Context, from any, ids <-chan any, onSuccess ...database.OnSuccess[any]) error {
	return db.BulkExec(
		ctx,
		db.BuildDeleteStmt(from),
		db.Options.MaxPlaceholdersPerStatement,
		db.GetSemaphoreForTable(database.TableName(from)),
		ids,
		onSuccess...,
	)
}

// DeleteStreamedCascading deletes the rows of from whose uuid is one of ids
// and, recursively, the related rows of each relation that cascades on delete.
// All tables are deleted concurrently and in no particular order.
//
// onSuccess receives the ids once the rows of from are deleted.
func (db *DB) DeleteStreamedCascading(
	ctx context.Context, from database.Entity, ids <-chan any, onSuccess ...database.OnSuccess[any],
) error {
	forwardOnSuccess := withoutNil(onSuccess)

	relations, ok := from.(HasRelations)
	if !ok {
		return db.deleteStreamed(ctx, from, ids, forwardOnSuccess...)
	}

	g, ctx := errgroup.WithContext(ctx)
	streams := make([]chan any, 0, len(relations.Relations()))
	for _, rel := range relations.Relations() {
		if !rel.CascadeDelete() {
			continue
		}

		ch := make(chan any)
		child := rel.NewEntity()
		if _, ok := child.(HasRelations); ok {
			childIds := make(chan any)
			g.Go(func() error {
				defer close(childIds)

				return db.streamChildIds(ctx, rel, ch, childIds)
			})
			g.Go(func() error {
				return db.DeleteStreamedCascading(ctx, child, childIds)
			})
		} else {
			g.Go(func() error {
				return db.deleteStreamed(ctx, rel, ch)
			})
		}
		streams = append(streams, ch)
	}

	mux := multiplex.NewChannelMux(ids)
	parents := mux.Out()
	dup := mux.Out()

	g.Go(func() error {
		defer func() {
			for _, ch := range streams {
				close(ch)
			}
		}()

		for {
			select {
			case entity, more := <-dup:
				if !more {
					return nil
				}

				for _, ch := range streams {
					select {
					case ch <- entity:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})

	g.Go(func() error {
		return db.deleteStreamed(ctx, from, parents, forwardOnSuccess...)
	})

	g.Go(func() error {
		return mux.Run(ctx)
	})

	return g.Wait()
}

// UpsertStreamedCascading upserts a stream of entities of one type and
// recursively upserts their related entities. Ordinary upsert streams run
// concurrently. For relations marked WithReplaceOnUpsert, it processes one
// parent batch at a time and replaces its rows in one transaction per table.
// Empty streams are skipped.
//
// onSuccess receives only the entities from entities.
func (db *DB) UpsertStreamedCascading(
	ctx context.Context, entities <-chan database.Entity, onSuccess ...database.OnSuccess[database.Entity],
) error {
	first, forward, err := com.CopyFirst(ctx, entities)
	if errors.Is(err, com.ErrEmptyStream) {
		return nil
	}
	if err != nil {
		return errors.Wrap(err, "cannot copy first entity")
	}

	forwardOnSuccess := withoutNil(onSuccess)

	relations, ok := first.(HasRelations)
	if !ok {
		return db.UpsertStreamed(ctx, forward, forwardOnSuccess...)
	}

	// Relations that replace their rows, keyed by table. Their rows are deleted
	// by foreign key, so no other relation may write to the same table that way.
	replaced := make(map[string]Relation)
	for _, rel := range relations.Relations() {
		if !rel.ReplaceOnUpsert() {
			continue
		}

		table := database.TableName(rel)
		if rel.ForeignKey() == "" {
			return errors.Errorf("relation of %q to %q has no foreign key", database.TableName(first), table)
		}
		if _, ok := rel.NewEntity().(HasRelations); ok {
			return errors.Errorf("cannot replace rows of %q, as they have relations of their own", table)
		}
		if other, exists := replaced[table]; exists && other.ForeignKey() != rel.ForeignKey() {
			return errors.Errorf("cannot replace rows of %q by different foreign keys", table)
		}

		replaced[table] = rel
	}
	// A relation that upserts into a replaced table may be listed before the one
	// that replaces it, so look for those once all replaced tables are known.
	for _, rel := range relations.Relations() {
		if _, exists := replaced[database.TableName(rel)]; exists && !rel.ReplaceOnUpsert() {
			return errors.Errorf("cannot both replace and upsert rows of %q", database.TableName(rel))
		}
	}

	g, ctx := errgroup.WithContext(ctx)
	streams := make(map[string]chan database.Entity, len(relations.Relations()))
	for _, rel := range relations.Relations() {
		// Relations to the same table share its stream,
		// as the entities are looked up by table name.
		if _, exists := streams[database.TableName(rel)]; exists || rel.ReplaceOnUpsert() {
			continue
		}

		ch := make(chan database.Entity)
		g.Go(func() error {
			return db.UpsertStreamedCascading(ctx, ch)
		})
		streams[database.TableName(rel)] = ch
	}

	mux := multiplex.NewChannelMux(forward)
	parents := mux.Out()
	dup := mux.Out()

	g.Go(func() error {
		var senders sync.WaitGroup

		defer func() {
			senders.Wait()
			for _, ch := range streams {
				close(ch)
			}
		}()

		for {
			select {
			case entity, more := <-dup:
				if !more {
					return nil
				}

				for _, rel := range entity.(HasRelations).Relations() {
					if rel.ReplaceOnUpsert() {
						continue
					}

					senders.Add(1)
					g.Go(func() error {
						defer senders.Done()

						return rel.StreamInto(ctx, streams[database.TableName(rel)])
					})
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})

	g.Go(func() error {
		return db.UpsertStreamed(ctx, parents, forwardOnSuccess...)
	})

	if len(replaced) > 0 {
		replacing := mux.Out()
		g.Go(func() error {
			return db.replaceRelationsStreamed(ctx, replaced, replacing)
		})
	}

	g.Go(func() error {
		return mux.Run(ctx)
	})

	return g.Wait()
}

// replacement holds an entity's ID and its new rows in one table.
type replacement struct {
	id   database.ID
	rows []database.Entity
}

// lastRows returns rows with a single row per ID. A row keeps the position of
// the first row with its ID, but is the last one, as if they were upserted
// one by one.
func lastRows(rows []database.Entity) []database.Entity {
	at := make(map[string]int, len(rows))
	kept := make([]database.Entity, 0, len(rows))
	for _, row := range rows {
		id := row.ID().String()
		if i, dup := at[id]; dup {
			kept[i] = row
			continue
		}

		at[id] = len(kept)
		kept = append(kept, row)
	}

	return kept
}

// batchReplacements splits replacements into batches of at most maxRows rows.
// An entity is never split, so a larger one fills a batch on its own. Entities
// without rows add nothing to a batch, so they always join the open one.
func batchReplacements(replacements []replacement, maxRows int) [][]replacement {
	var batches [][]replacement
	var batch []replacement
	rows := 0
	for _, r := range replacements {
		n := len(r.rows)
		if rows > 0 && n > 0 && rows+n > maxRows {
			batches = append(batches, batch)
			batch, rows = nil, 0
		}

		batch = append(batch, r)
		rows += n
	}

	if len(batch) > 0 {
		batches = append(batches, batch)
	}

	return batches
}

// replaceRelationsStreamed replaces the rows of each relation in relations,
// keyed by table, that reference one of entities with the related entities of
// these. Each batch of entities is replaced in one transaction per table, so
// readers never see an entity's rows missing. Batches run in order, so a later
// version of an entity always wins. Like UpsertStreamed, it logs the rows
// upserted into each table until the stream ends.
func (db *DB) replaceRelationsStreamed(
	ctx context.Context, relations map[string]Relation, entities <-chan database.Entity,
) error {
	// The upsert statement of each table is built once and also labels the log
	// of the rows it upserts, which runs until the stream ends.
	type upsert struct {
		stmt         string
		placeholders int
		rows         com.Counter
	}
	upserts := make(map[string]*upsert, len(relations))
	for table, rel := range relations {
		u := &upsert{}
		u.stmt, u.placeholders = db.BuildUpsertStmt(rel.NewEntity())
		//goland:noinspection GoDeferInLoop
		defer db.Log(ctx, u.stmt, &u.rows).Stop()
		upserts[table] = u
	}

	for bulk := range com.Bulk(ctx, entities, db.Options.MaxPlaceholdersPerStatement, com.NeverSplit[database.Entity]) {
		// A bulk can hold several versions of an entity. Only the last one
		// counts, as the rows only earlier versions have would be kept otherwise.
		latest := make(map[string]database.Entity, len(bulk))
		var keys []string
		for _, entity := range bulk {
			key := entity.ID().String()
			if _, exists := latest[key]; !exists {
				keys = append(keys, key)
			}
			latest[key] = entity
		}

		// Collect each entity's rows once, grouped by table. Every entity gets
		// an entry per table, so its old rows go even if it has none left.
		replacements := make(map[string][]replacement, len(relations))
		for _, key := range keys {
			entity := latest[key]
			for table := range relations {
				replacements[table] = append(replacements[table], replacement{id: entity.ID()})
			}

			for _, r := range entity.(HasRelations).Relations() {
				if !r.ReplaceOnUpsert() {
					continue
				}

				// Relations sharing a table fill the same entry.
				rs := replacements[database.TableName(r)]
				rs[len(rs)-1].rows = append(rs[len(rs)-1].rows, r.Entities()...)
			}

			// One INSERT must not hold the same row twice, as PostgreSQL rejects
			// that for ON CONFLICT DO UPDATE. MySQL lets the last one win.
			for _, rs := range replacements {
				rs[len(rs)-1].rows = lastRows(rs[len(rs)-1].rows)
			}
		}

		for table, rel := range relations {
			u := upserts[table]
			// A bulk holds at most MaxPlaceholdersPerStatement entities, which
			// also limits the ids of a batch, so only the rows are limited here.
			for _, batch := range batchReplacements(replacements[table], db.Options.MaxRowsPerTransaction) {
				ids := make([]any, 0, len(batch))
				var rows []database.Entity
				for _, r := range batch {
					ids = append(ids, r.id)
					rows = append(rows, r.rows...)
				}

				if err := db.ReplaceRows(ctx, rel, ids, rows, u.stmt, u.placeholders); err != nil {
					return err
				}

				u.rows.Add(uint64(len(rows)))
			}
		}
	}

	return ctx.Err()
}

// ReplaceRows deletes the rows of rel whose foreign key is one of ids and
// writes rows in their place with stmt, in one transaction. stmt is an insert
// or upsert statement for the entity of rel, as built by BuildInsertStmt or
// BuildUpsertStmt, and placeholders is its number of placeholders. It does so
// under the semaphore of the table of rel, like the bulk writes to that table.
// It does not write the relations of rows.
//
// The delete is split into statements of at most maxIdsPerReplaceDelete ids,
// and the transaction uses the isolation level of SetUpReplaceIsolation.
func (db *DB) ReplaceRows(
	ctx context.Context, rel Relation, ids []any, rows []database.Entity, stmt string, placeholders int,
) error {
	type deleteStmt struct {
		stmt string
		args []any
	}

	query := db.BuildDeleteStmt(rel)
	deletes := make([]deleteStmt, 0, (len(ids)+maxIdsPerReplaceDelete-1)/maxIdsPerReplaceDelete)
	for chunk := range slices.Chunk(ids, maxIdsPerReplaceDelete) {
		s, args, err := sqlx.In(query, chunk)
		if err != nil {
			return errors.Wrapf(err, "cannot build placeholders for %q", query)
		}

		deletes = append(deletes, deleteStmt{db.Rebind(s), args})
	}

	sem := db.GetSemaphoreForTable(database.TableName(rel))
	if err := sem.Acquire(ctx, 1); err != nil {
		return errors.Wrap(err, "cannot acquire semaphore")
	}
	defer sem.Release(1)

	return retry.WithBackoff(
		ctx,
		func(ctx context.Context) error {
			return db.ExecTx(ctx, db.replaceTxOptions, func(ctx context.Context, tx *sqlx.Tx) error {
				for _, d := range deletes {
					if _, err := tx.ExecContext(ctx, d.stmt, d.args...); err != nil {
						return database.CantPerformQuery(err, query)
					}
				}

				for chunk := range slices.Chunk(rows, db.BatchSizeByPlaceholders(placeholders)) {
					if _, err := tx.NamedExecContext(ctx, stmt, chunk); err != nil {
						return database.CantPerformQuery(err, stmt)
					}
				}

				return nil
			})
		},
		retry.Retryable,
		backoff.DefaultBackoff,
		db.GetDefaultRetrySettings(),
	)
}

// withoutNil returns fns without nil callbacks, which the library would call nevertheless.
func withoutNil[T any](fns []database.OnSuccess[T]) []database.OnSuccess[T] {
	var output []database.OnSuccess[T]
	for _, fn := range fns {
		if fn != nil {
			output = append(output, fn)
		}
	}

	return output
}
