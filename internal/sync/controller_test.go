package sync

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/cluster"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"go.uber.org/zap"
	kcorev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kschema "k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

// keyEntity is the schema.Resource the test factory creates for an upserted
// object, identified by its key.
type keyEntity struct {
	kmetav1.ObjectMeta
	kdatabase.EntityStub
	key string
}

func (e *keyEntity) ID() database.ID { return e }

func (e *keyEntity) String() string { return e.key }

func (e *keyEntity) Obtain(k8s kmetav1.Object, _ types.UUID) {
	e.key = fmt.Sprintf("%s/%s", k8s.GetNamespace(), k8s.GetName())
}

// TestControllerWorkerForbidden checks that a namespace whose pods may not be
// listed does not hold up streaming the pods of the others. It takes the steps
// Run() takes up to the worker, as Run() needs a database.
func TestControllerWorkerForbidden(t *testing.T) {
	client := fake.NewClientset(
		&kcorev1.Pod{Namespace: "a", Name: "pod"},
		&kcorev1.Pod{Namespace: "b", Name: "pod"},
	)

	deny := kerrors.NewForbidden(kschema.GroupResource{Resource: "pods"}, "", errors.New("denied"))
	client.PrependReactor("list", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
		return a.GetNamespace() == "b", nil, deny
	})
	client.PrependWatchReactor("pods", func(a ktesting.Action) (bool, watch.Interface, error) {
		return a.GetNamespace() == "b", nil, deny
	})

	var i Informers
	for _, ns := range []string{"a", "b"} {
		factory := informers.NewSharedInformerFactoryWithOptions(client, 0, informers.WithNamespace(ns))
		i = append(i, factory.Core().V1().Pods().Informer())
	}

	c := NewController(nil, i, logging.NewLogger(zap.NewNop().Sugar(), time.Second), func() schema.Resource {
		return &keyEntity{}
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ctx = cluster.NewClusterUuidContext(ctx, types.UUID{})

	queue := workqueue.NewTypedRateLimitingQueue[KChange](workqueue.DefaultTypedControllerRateLimiter[KChange]())

	if err := c.informers.SkipForbidden(c.log); err != nil {
		t.Fatal(err)
	}

	if err := c.informers.AddEventHandler(c.eventHandler(queue)); err != nil {
		t.Fatal(err)
	}

	go c.informers.Run(ctx.Done())

	syncCtx, syncCancel := context.WithTimeout(ctx, 30*time.Second)
	defer syncCancel()

	if !cache.WaitForCacheSync(syncCtx.Done(), c.informers.HasSynced) {
		t.Fatal("timed out waiting for caches to sync")
	}

	// The caches have synced although b was denied, so its informer is known
	// as denied by now.
	if _, denied := forbiddenInformers.Load(i[1].GetIndexer()); !denied {
		t.Fatal("informer of b was not denied")
	}

	// Like Run(), shut the queue down to stop the worker.
	go func() {
		<-ctx.Done()
		queue.ShutDown()
	}()

	errs := make(chan error, 1)
	go func() { errs <- c.runWorker(ctx, queue) }()

	select {
	case key := <-c.upserts:
		if got := key.(*keyEntity).key; got != "a/pod" {
			t.Fatalf("got %q, want a/pod", got)
		}
	case err := <-errs:
		t.Fatalf("runWorker() returned early: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for a/pod")
	}

	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("runWorker() = %v, want context.Canceled", err)
	}
}

// TestControllerDeleteVanished covers the cleanup that used to run on the
// informer's store, where it made listers panic on the entities warmup() had
// announced, see https://github.com/Icinga/icinga-kubernetes/issues/208.
func TestControllerDeleteVanished(t *testing.T) {
	existing := &kcorev1.Pod{
		Namespace: "default",
		Name:      "existing",
		UID:       "9f1c6a4e-0e0a-4e2b-9a5f-000000000001",
	}

	informer := informers.NewSharedInformerFactory(fake.NewClientset(existing), 0).Core().V1().Pods().Informer()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	go informer.Run(ctx.Done())

	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		t.Fatal("timed out waiting for cache sync")
	}

	c := &Controller{informers: Informers{informer}}

	t.Run("NothingSynced", func(t *testing.T) {
		vanished := make(chan any)
		if err := c.deleteVanished(ctx, vanished, nil); err != nil {
			t.Fatal(err)
		}

		if _, more := <-vanished; more {
			t.Fatal("expected vanished to be closed")
		}
	})

	t.Run("DeletesOnlyTheVanished", func(t *testing.T) {
		vanished := schema.EnsureUUID("9f1c6a4e-0e0a-4e2b-9a5f-000000000002")
		synced := map[string]types.UUID{
			"default/existing": schema.EnsureUUID(existing.UID),
			"default/vanished": vanished,
		}

		ids := make(chan any)

		errs := make(chan error, 1)
		go func() { errs <- c.deleteVanished(ctx, ids, synced) }()

		var deleted []any
		for id := range ids {
			deleted = append(deleted, id)
		}

		if err := <-errs; err != nil {
			t.Fatal(err)
		}

		if len(deleted) != 1 || deleted[0].(types.UUID) != vanished {
			t.Fatalf("expected %v to be deleted, got %v", vanished, deleted)
		}
	})
}

func TestControllerVanished(t *testing.T) {
	existing := &kcorev1.Pod{
		Namespace: "default",
		Name:      "existing",
		UID:       "9f1c6a4e-0e0a-4e2b-9a5f-000000000001",
	}

	informer := informers.NewSharedInformerFactory(fake.NewClientset(existing), 0).Core().V1().Pods().Informer()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	go informer.Run(ctx.Done())

	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		t.Fatal("timed out waiting for cache sync")
	}

	c := &Controller{informers: Informers{informer}}

	vanished := &kcorev1.Pod{
		Namespace: "default",
		Name:      "vanished",
		UID:       "9f1c6a4e-0e0a-4e2b-9a5f-000000000002",
	}
	replaced := &kcorev1.Pod{
		Namespace: "default",
		Name:      "existing",
		UID:       "9f1c6a4e-0e0a-4e2b-9a5f-000000000003",
	}

	ids, err := c.vanished([]kmetav1.Object{existing, vanished, replaced})
	if err != nil {
		t.Fatal(err)
	}

	expected := []types.UUID{schema.EnsureUUID(vanished.UID), schema.EnsureUUID(replaced.UID)}
	if len(ids) != len(expected) || ids[0].(types.UUID) != expected[0] || ids[1].(types.UUID) != expected[1] {
		t.Fatalf("expected %v to have vanished, got %v", expected, ids)
	}
}

// TestControllerEnqueueUnreadable checks that enqueue reports an object that
// is not a kmetav1.Object as an error and queues nothing, rather than
// panicking. The objects are cache.ExplicitKeys, which the key function
// accepts, so that only the object type can fail.
func TestControllerEnqueueUnreadable(t *testing.T) {
	tests := []struct {
		name string
		obj  any
	}{
		{"UnknownType", cache.ExplicitKey("default/pod")},
		{"TombstoneOfUnknownType", cache.DeletedFinalStateUnknown{
			Key: "default/pod",
			Obj: cache.ExplicitKey("default/pod"),
		}},
	}

	c := NewController(nil, nil, logging.NewLogger(zap.NewNop().Sugar(), time.Second), nil)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			queue := workqueue.NewTypedRateLimitingQueue[KChange](workqueue.DefaultTypedControllerRateLimiter[KChange]())
			defer queue.ShutDown()

			if err := c.enqueue(queue, KChangeDelete, tt.obj, cache.DeletionHandlingMetaNamespaceKeyFunc); err == nil {
				t.Fatal("enqueue() = nil, want an error")
			}

			if n := queue.Len(); n != 0 {
				t.Fatalf("queue holds %d changes, want none", n)
			}
		})
	}
}

// TestControllerDeleteReplaced checks that an explicit delete sends the queued
// UID to deletes, although the store already holds a replacement with the
// same name, and does not upsert the replacement.
func TestControllerDeleteReplaced(t *testing.T) {
	replacement := &kcorev1.Pod{
		Namespace: "default",
		Name:      "pod",
		UID:       "9f1c6a4e-0e0a-4e2b-9a5f-000000000002",
	}

	informer := informers.NewSharedInformerFactory(fake.NewClientset(replacement), 0).Core().V1().Pods().Informer()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Without a cluster, a wrong upsert would panic instead of failing below.
	ctx = cluster.NewClusterUuidContext(ctx, types.UUID{})

	go informer.Run(ctx.Done())

	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		t.Fatal("timed out waiting for cache sync")
	}

	c := NewController(nil, Informers{informer}, logging.NewLogger(zap.NewNop().Sugar(), time.Second), func() schema.Resource {
		return &keyEntity{}
	})

	queue := workqueue.NewTypedRateLimitingQueue[KChange](workqueue.DefaultTypedControllerRateLimiter[KChange]())
	defer queue.ShutDown()

	deleted := schema.EnsureUUID("9f1c6a4e-0e0a-4e2b-9a5f-000000000001")
	queue.Add(NewKChange(KChangeDelete, deleted, "default/pod"))

	errs := make(chan error, 1)
	go func() { errs <- c.processNextChange(ctx, queue) }()

	select {
	case id := <-c.deletes:
		if id.(types.UUID) != deleted {
			t.Fatalf("deleted %v, want %v", id, deleted)
		}
	case e := <-c.upserts:
		t.Fatalf("upserted %v, want %v deleted", e, deleted)
	case err := <-errs:
		t.Fatalf("processNextChange() returned early: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for the delete")
	}

	if err := <-errs; err != nil {
		t.Fatal(err)
	}
}

// runEntity is the schema.Resource of the tests of Run(). Unlike keyEntity,
// its only column is uuid, so that its upsert statement is short and its
// arguments are values that sqlmock accepts.
type runEntity struct {
	kmetav1.ObjectMeta `db:"-"`
	kdatabase.EntityStub
	Uuid types.UUID
}

func (e *runEntity) ID() database.ID { return e.Uuid }

func (e *runEntity) Obtain(k8s kmetav1.Object, _ types.UUID) {
	e.Uuid = schema.EnsureUUID(k8s.GetUID())
}

// TestControllerRunCanceled checks that Run() returns context.Canceled once
// its context is canceled, whatever its group members are doing by then.
func TestControllerRunCanceled(t *testing.T) {
	run := func(t *testing.T, ctx context.Context, c *Controller, features ...Feature) <-chan error {
		t.Helper()

		errs := make(chan error, 1)
		go func() { errs <- c.Run(ctx, features...) }()

		return errs
	}

	wait := func(t *testing.T, errs <-chan error) {
		t.Helper()

		select {
		case err := <-errs:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run() = %v, want context.Canceled", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("timed out waiting for Run() to return")
		}
	}

	newController := func(t *testing.T, objects ...runtime.Object) (*Controller, sqlmock.Sqlmock) {
		t.Helper()

		db, mock := kdatabase.NewTestDB(t)
		informer := informers.NewSharedInformerFactory(fake.NewClientset(objects...), 0).Core().V1().Pods().Informer()

		return NewController(db, Informers{informer}, logging.NewLogger(zap.NewNop().Sugar(), time.Second), func() schema.Resource {
			return &runEntity{}
		}), mock
	}

	t.Run("Idle", func(t *testing.T) {
		c, _ := newController(t)

		ctx, cancel := context.WithCancel(cluster.NewClusterUuidContext(t.Context(), types.UUID{}))
		defer cancel()

		errs := run(t, ctx, c, WithNoWarmup(), WithNoDelete())

		// With WithNoDelete(), Run() drains deletes in the group member it
		// starts last, after the caches have synced. Once a send succeeds,
		// every group member is running and waits for work.
		select {
		case c.deletes <- types.UUID{}:
		case err := <-errs:
			t.Fatalf("Run() returned early: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("timed out waiting for Run() to start its group members")
		}

		cancel()
		wait(t, errs)
	})

	t.Run("UpsertInFlight", func(t *testing.T) {
		pod := &kcorev1.Pod{
			Namespace: "default",
			Name:      "pod",
			UID:       "9f1c6a4e-0e0a-4e2b-9a5f-000000000001",
		}

		c, mock := newController(t, pod)

		mock.ExpectExec(`INSERT INTO "run_entity" ("uuid") VALUES (?) ON DUPLICATE KEY UPDATE "uuid" = VALUES("uuid")`).
			WithArgs(schema.EnsureUUID(pod.UID)).
			WillReturnResult(sqlmock.NewResult(0, 1))

		ctx, cancel := context.WithCancel(cluster.NewClusterUuidContext(t.Context(), types.UUID{}))
		defer cancel()

		// The upsert stays in flight until ctx is done: sqlmock would report
		// the cancellation of a delayed statement with an error of its own
		// rather than ctx.Err(), so it is the callback that blocks instead.
		upserting := make(chan struct{})
		onUpsert := func(ctx context.Context, _ []database.Entity) error {
			close(upserting)
			<-ctx.Done()

			return ctx.Err()
		}

		errs := run(t, ctx, c, WithNoWarmup(), WithNoDelete(), WithOnUpsert(onUpsert))

		select {
		case <-upserting:
		case err := <-errs:
			t.Fatalf("Run() returned early: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("timed out waiting for the upsert")
		}

		cancel()
		wait(t, errs)
	})
}

// TestControllerUpsertGone checks that an upsert whose object the store no
// longer has is dropped, as the explicit delete that follows it deletes the
// object.
func TestControllerUpsertGone(t *testing.T) {
	informer := informers.NewSharedInformerFactory(fake.NewClientset(), 0).Core().V1().Pods().Informer()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	go informer.Run(ctx.Done())

	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		t.Fatal("timed out waiting for cache sync")
	}

	c := NewController(nil, Informers{informer}, logging.NewLogger(zap.NewNop().Sugar(), time.Second), func() schema.Resource {
		return &keyEntity{}
	})

	queue := workqueue.NewTypedRateLimitingQueue[KChange](workqueue.DefaultTypedControllerRateLimiter[KChange]())
	defer queue.ShutDown()

	gone := schema.EnsureUUID("9f1c6a4e-0e0a-4e2b-9a5f-000000000001")
	queue.Add(NewKChange(KChangeUpsert, gone, "default/pod"))

	errs := make(chan error, 1)
	go func() { errs <- c.processNextChange(ctx, queue) }()

	select {
	case err := <-errs:
		if err != nil {
			t.Fatal(err)
		}
	case id := <-c.deletes:
		t.Fatalf("deleted %v, want the upsert dropped", id)
	case e := <-c.upserts:
		t.Fatalf("upserted %v, want the upsert dropped", e)
	case <-ctx.Done():
		t.Fatal("timed out waiting for processNextChange()")
	}
}
