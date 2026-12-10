package kdatabase

import (
	"context"
	"fmt"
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

// DB is a wrapper around database.DB with additional relation handling.
type DB struct {
	*database.DB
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

// UpsertStreamedCascading upserts entities and, recursively, the entities of
// their relations. All tables are upserted concurrently and in no particular
// order, each with a statement built from its first entity, so a stream must
// carry a single type. Empty streams are skipped.
//
// onSuccess receives only the entities from entities.
func (db *DB) UpsertStreamedCascading(
	ctx context.Context, entities <-chan database.Entity, onSuccess ...database.OnSuccess[database.Entity],
) error {
	var first database.Entity
	select {
	case <-ctx.Done():
		return ctx.Err()
	case entity, ok := <-entities:
		if !ok {
			return ctx.Err()
		}
		first = entity
	}

	g, ctx := errgroup.WithContext(ctx)
	forward := make(chan database.Entity, 1)
	forward <- first
	g.Go(func() error {
		defer close(forward)

		for {
			select {
			case entity, ok := <-entities:
				if !ok {
					return nil
				}
				select {
				case forward <- entity:
				case <-ctx.Done():
					return ctx.Err()
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})

	forwardOnSuccess := withoutNil(onSuccess)

	relations, ok := first.(HasRelations)
	if !ok {
		g.Go(func() error {
			return db.UpsertStreamed(ctx, forward, forwardOnSuccess...)
		})

		return g.Wait()
	}

	streams := make(map[string]chan database.Entity, len(relations.Relations()))
	for _, rel := range relations.Relations() {
		// Relations to the same table share its stream,
		// as the entities are looked up by table name.
		if _, exists := streams[database.TableName(rel)]; exists {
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

	g.Go(func() error {
		return mux.Run(ctx)
	})

	return g.Wait()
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
