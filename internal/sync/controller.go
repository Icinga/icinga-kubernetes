package sync

import (
	"context"

	"github.com/icinga/icinga-go-library/com"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/cluster"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/pkg/errors"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

// numRequeues is the number of requeues before an item is dropped from queue.
const numRequeues = 5

// errShutdown is returned by processNextChange once the queue is shut down.
var errShutdown = errors.New("worker was shut down")

// Controller syncs one Kubernetes resource into the database. It turns
// informer events into KChanges, resolves each against the informer store,
// and streams the results to the database as upserts and deletes.
type Controller struct {
	db        *kdatabase.DB
	informers Informers
	log       *logging.Logger
	factory   func() schema.Resource
	upserts   chan database.Entity
	deletes   chan any
}

// NewController returns a new Controller for the resource that
// factory creates.
func NewController(db *kdatabase.DB, informers Informers, log *logging.Logger, factory func() schema.Resource) *Controller {
	return &Controller{
		db:        db,
		informers: informers,
		log:       log,
		factory:   factory,
		upserts:   make(chan database.Entity),
		deletes:   make(chan any),
	}
}

// Run syncs the resource into the database until ctx is done or any of its
// goroutines fails. It first reads the entities already synced, unless
// WithNoWarmup() is given, then registers the event handlers, starts the
// informers and waits for their caches to sync. From there it streams
// changes from the queue into the database, and deletes the entities that
// vanished while the daemon was not running. It shuts the queue down on return.
func (c *Controller) Run(ctx context.Context, features ...Feature) error {
	with := NewFeatures(features...)

	var synced map[string]types.UUID
	if !with.NoWarmup() {
		var err error
		if synced, err = c.warmup(ctx); err != nil {
			return err
		}
	}

	// Creating the queue starts background goroutines that only ShutDown()
	// stops, so the queue is local to Run to bind its lifetime to Run.
	queue := workqueue.NewTypedRateLimitingQueue[KChange](workqueue.DefaultTypedControllerRateLimiter[KChange]())

	// Ensure the queue is shut down when Run exits.
	defer queue.ShutDown()

	// errgroup cancels its context on the first error from a group member or
	// once Wait() returns, but the early returns below never reach Wait(). The
	// group context is therefore derived from a cancelable one, so that the
	// deferred cancel() releases both and stops the informers and the shutdown
	// watcher on every return.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	g, ctx := errgroup.WithContext(ctx)

	// Unblock queue.Get() when any group member fails.
	g.Go(func() error {
		<-ctx.Done()
		queue.ShutDown()

		return nil
	})

	// Informers retry failed lists and watches forever, so a missing permission
	// would keep the sync waiting for its initial list. Sync what is permitted
	// instead.
	if err := c.informers.SkipForbidden(c.log); err != nil {
		return err
	}

	// Register informers event handlers before starting the informer to ensure
	// that we don't miss any changes that happen during the initial sync.
	if err := c.informers.AddEventHandler(c.eventHandler(queue)); err != nil {
		return err
	}

	c.log.Debug("Start syncing")

	// Start the informer to begin streaming changes.
	go c.informers.Run(ctx.Done())

	// The store lookups of the worker and deleteVanished() need a synced
	// store, so wait for the caches before starting them.
	// WaitForCacheSync() only gives up once ctx is done.
	if !cache.WaitForCacheSync(ctx.Done(), c.informers.HasSynced) {
		return ctx.Err()
	}

	g.Go(func() error {
		// Run the worker to process events from the queue.
		return c.runWorker(ctx, queue)
	})

	if !with.NoDelete() {
		vanished := make(chan any)
		g.Go(func() error {
			return c.deleteVanished(ctx, vanished, synced)
		})
		g.Go(func() error {
			return c.db.DeleteStreamedCascading(ctx, c.factory(), vanished, with.OnDelete())
		})
	}

	onUpsert := with.OnUpsert()
	if !with.NoDelete() {
		original := onUpsert

		// Upserts and deletes are batched and flushed independently, so the
		// delete of an entity can run before its first upsert, match no row
		// and leave the upserted row undeleted. The informer drops an entity
		// before it reports the deletion, so whatever it lacks once the upsert
		// has been written is deleted again. Deleting twice is harmless, as the
		// soft delete skips rows already marked as deleted, but WithOnDelete()
		// callbacks see such a deletion twice.
		onUpsert = func(bulkCtx context.Context, entities []database.Entity) error {
			if original != nil {
				if err := original(bulkCtx, entities); err != nil {
					return err
				}
			}

			objects := make([]kmetav1.Object, 0, len(entities))
			for _, e := range entities {
				objects = append(objects, e.(kmetav1.Object))
			}

			ids, err := c.vanished(objects)
			if err != nil {
				return err
			}

			if len(ids) > 0 {
				// Not sent from here, as this holds a slot of the table's
				// semaphore, which the delete needs as well.
				g.Go(func() error {
					for _, id := range ids {
						select {
						case c.deletes <- id:
						case <-ctx.Done():
							return ctx.Err()
						}
					}

					return nil
				})
			}

			return nil
		}
	}

	g.Go(func() error {
		return c.db.UpsertStreamedCascading(ctx, c.upserts, onUpsert)
	})

	g.Go(func() error {
		if with.NoDelete() {
			for {
				select {
				case _, more := <-c.deletes:
					if !more {
						return nil
					}
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		} else {
			return c.db.SoftDeleteStreamed(ctx, c.factory(), c.deletes, with.OnDelete())
		}
	})

	return g.Wait()
}

// warmup returns the UUIDs of the entities already synced to the database,
// keyed the way the informer keys its store, so that deleteVanished() can
// tell which of them are gone from the cluster.
func (c *Controller) warmup(ctx context.Context) (map[string]types.UUID, error) {
	g, ctx := errgroup.WithContext(ctx)

	meta := &schema.Meta{ClusterUuid: cluster.ClusterUuidFromContext(ctx)}
	query := c.db.BuildSelectStmt(c.factory(), meta) + ` WHERE "cluster_uuid"=:cluster_uuid AND "deleted" IS NULL`

	entities, errs := c.db.YieldAll(ctx, func() database.Entity { return c.factory() }, query, meta)

	// Let errors from YieldAll() cancel the group.
	com.ErrgroupReceive(g, errs)

	synced := make(map[string]types.UUID)

	g.Go(func() error {
		for {
			select {
			case e, more := <-entities:
				if !more {
					return nil
				}

				object := e.(kmetav1.Object)

				key, err := cache.MetaNamespaceKeyFunc(object)
				if err != nil {
					return err
				}

				synced[key] = schema.EnsureUUID(object.GetUID())
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	return synced, nil
}

// deleteVanished deletes the entities warmup() read from the database that the
// cluster no longer has. Call it only once the informer caches have synced:
// whatever the initial list did not deliver was deleted while this daemon was
// not running, and no event will ever report it. A key the list does deliver
// under a different UID counts as gone as well, its object having been
// replaced by another one of the same name.
//
// The entities are sent to vanished to be deleted right away rather than
// soft-deleted, as their deletion is only inferred: an object is also missing
// if its namespace is filtered out or it may not be listed. Once listed again,
// it would be upserted into its soft-deleted row, which an upsert cannot
// restore, and vanish with the purge of that row.
func (c *Controller) deleteVanished(ctx context.Context, vanished chan<- any, synced map[string]types.UUID) error {
	defer close(vanished)

	if len(synced) == 0 {
		return nil
	}

	for key, uuid := range synced {
		obj, exists, err := c.informers.GetByKey(key)
		if err != nil {
			return err
		}

		if exists && schema.EnsureUUID(obj.GetUID()) == uuid {
			continue
		}

		select {
		case vanished <- uuid:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return nil
}

// vanished returns the UUIDs of the given entities that the informers no
// longer have, or have under a different UID.
func (c *Controller) vanished(entities []kmetav1.Object) ([]any, error) {
	var ids []any

	for _, entity := range entities {
		key, err := cache.MetaNamespaceKeyFunc(entity)
		if err != nil {
			return nil, err
		}

		obj, exists, err := c.informers.GetByKey(key)
		if err != nil {
			return nil, err
		}

		if exists && obj.GetUID() == entity.GetUID() {
			continue
		}

		ids = append(ids, schema.EnsureUUID(entity.GetUID()))
	}

	return ids, nil
}

// enqueue takes an object and creates a KChange out of it which is then added
// to queue. It generates a key for the object with the given keyFunc.
func (c *Controller) enqueue(
	queue workqueue.TypedRateLimitingInterface[KChange], changeType KChangeType, obj any, keyFunc cache.KeyFunc,
) error {
	var kobj kmetav1.Object

	switch t := obj.(type) {
	case kmetav1.Object:
		kobj = t
	case cache.DeletedFinalStateUnknown:
		var ok bool
		kobj, ok = t.Obj.(kmetav1.Object)
		if !ok {
			return errors.Errorf("%T is not of type kmetav1.Object", t.Obj)
		}
	default:
		return errors.Errorf("unknown object type %T", obj)
	}

	kkey, err := keyFunc(obj)
	if err != nil {
		return errors.Wrapf(err, "cannot make key for object of type %T", obj)
	}

	change := NewKChange(changeType, schema.EnsureUUID(kobj.GetUID()), kkey)

	queue.Add(change)

	c.log.Debugw("Added change to queue", zap.Inline(change))

	return nil
}

// eventHandler returns a cache.ResourceEventHandler that will be called when
// objects are added, updated, or deleted from the informer's store. It adds
// the changes to queue.
func (c *Controller) eventHandler(queue workqueue.TypedRateLimitingInterface[KChange]) cache.ResourceEventHandler {
	return cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if err := c.enqueue(queue, KChangeUpsert, obj, cache.MetaNamespaceKeyFunc); err != nil {
				c.log.Errorw("Cannot enqueue change", zap.String("type", string(KChangeUpsert)), logging.Error(err))
			}
		},
		UpdateFunc: func(oldObj, obj any) {
			// A resource deleted and recreated under the same name may be reported as
			// an update, e.g. after a relist. Queue a delete for the old UID as
			// well, as no other event would delete the old resource. The two
			// changes have different UUIDs, so their order does not matter.
			if uidChanged(oldObj, obj) {
				if err := c.enqueue(queue, KChangeDelete, oldObj, cache.MetaNamespaceKeyFunc); err != nil {
					c.log.Errorw("Cannot enqueue change", zap.String("type", string(KChangeDelete)), logging.Error(err))
				}
			}

			if err := c.enqueue(queue, KChangeUpsert, obj, cache.MetaNamespaceKeyFunc); err != nil {
				c.log.Errorw("Cannot enqueue change", zap.String("type", string(KChangeUpsert)), logging.Error(err))
			}
		},
		DeleteFunc: func(obj any) {
			if err := c.enqueue(queue, KChangeDelete, obj, cache.DeletionHandlingMetaNamespaceKeyFunc); err != nil {
				c.log.Errorw("Cannot enqueue change", zap.String("type", string(KChangeDelete)), logging.Error(err))
			}
		},
	}
}

// uidChanged reports whether oldObj and newObj are objects with different UIDs.
func uidChanged(oldObj, newObj any) bool {
	o, ok := oldObj.(kmetav1.Object)
	if !ok {
		return false
	}

	n, ok := newObj.(kmetav1.Object)
	if !ok {
		return false
	}

	return o.GetUID() != n.GetUID()
}

// runWorker calls processNextChange to process the next change from queue.
func (c *Controller) runWorker(ctx context.Context, queue workqueue.TypedRateLimitingInterface[KChange]) error {
	for {
		if err := c.processNextChange(ctx, queue); err != nil {
			if errors.Is(err, errShutdown) {
				return ctx.Err()
			}

			return err
		}
	}
}

// processNextChange takes the next change from queue and hands it to
// processChange. It returns errShutdown once queue is shut down, and
// nil after processing a change, so that runWorker can call it in a loop.
//
// Note that queue.Get() does not observe ctx: cancellation only unblocks it
// through the error group in Run that shuts the queue down. ctx does abort
// a change waiting to be sent to an output channel, which returns ctx.Err().
func (c *Controller) processNextChange(ctx context.Context, queue workqueue.TypedRateLimitingInterface[KChange]) error {
	// Set item to processing state.
	change, shutdown := queue.Get()
	if shutdown {
		return errShutdown
	}

	// Must be called after queue.Get() to remove item from processing state.
	defer queue.Done(change)

	obj, exists, err := c.informers.GetByKey(change.KKey())
	if err != nil {
		if queue.NumRequeues(change) < numRequeues {
			// Requeue the change if an error occurred while fetching the
			// key from the store and the number of requeues did not
			// exceed the limit. Then process the next change.
			queue.AddRateLimited(change)
			c.log.Errorw("Cannot fetch key. Retrying", zap.String("key", change.KKey()), logging.Error(err))
		} else {
			// Stop retrying the change if an error occurred while fetching
			// the key from the store and the number of requeues did exceed
			// the limit. Then process the next change.
			queue.Forget(change)
			c.log.Errorw("Cannot fetch key. Stopped retrying", zap.String("key", change.KKey()), logging.Error(err))
		}

		return nil
	}

	// Stop retrying the change now that the store lookup succeeded.
	// Forget() only resets the rate limiter; the deferred Done() is what
	// ends the processing state.
	queue.Forget(change)

	return c.processChange(ctx, change, obj, exists)
}

// processChange processes a single change from the queue and sends the change
// to the appropriate channel.
func (c *Controller) processChange(ctx context.Context, change KChange, obj kmetav1.Object, exists bool) error {
	// The store has priority over the queue, so an object the store no longer
	// has is sent to the deletes channel. An explicit delete is sent there as
	// well, with the queued UID, even if the store already holds a replacement
	// with the same name. Checking the store alone would upsert the replacement
	// instead and leave the row of the deleted object behind. The replacement
	// is upserted by a change of its own. Every other change is an upsert and
	// goes to the upserts channel.
	if !exists || change.ChangeType() == KChangeDelete {
		select {
		case c.deletes <- change.Uuid():
		case <-ctx.Done():
			return ctx.Err()
		}
	} else {
		entity := c.factory()
		entity.Obtain(obj, cluster.ClusterUuidFromContext(ctx))

		select {
		case c.upserts <- entity:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	c.log.Debugw("Forwarded change from queue to channel", zap.Inline(change))

	return nil
}
