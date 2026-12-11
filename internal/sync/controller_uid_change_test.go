package sync

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"go.uber.org/zap"
	appsv1 "k8s.io/api/apps/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	clientfeatures "k8s.io/client-go/features"
	clientfeaturestesting "k8s.io/client-go/features/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

const (
	oldUid = ktypes.UID("11111111-1111-1111-1111-111111111111")
	newUid = ktypes.UID("22222222-2222-2222-2222-222222222222")
)

func newDeployment(uid ktypes.UID) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: kmetav1.ObjectMeta{Namespace: "ns", Name: "name", UID: uid},
	}
}

func newTestController() *Controller {
	return NewController(nil, nil, logging.NewLogger(zap.NewNop().Sugar(), time.Second), func() schema.Resource {
		return &keyEntity{}
	})
}

func newTestQueue(t *testing.T) workqueue.TypedRateLimitingInterface[KChange] {
	t.Helper()

	queue := workqueue.NewTypedRateLimitingQueue[KChange](workqueue.DefaultTypedControllerRateLimiter[KChange]())
	t.Cleanup(queue.ShutDown)

	return queue
}

// drain empties the queue and returns the changes in the order they were added.
// It checks Len() first because Get() blocks forever on an empty queue.
func drain(queue workqueue.TypedRateLimitingInterface[KChange]) []KChange {
	var changes []KChange
	for queue.Len() > 0 {
		change, _ := queue.Get()
		queue.Done(change)
		changes = append(changes, change)
	}

	return changes
}

// sameChanges reports whether got and want hold the same changes, in any order.
func sameChanges(got, want []KChange) bool {
	if len(got) != len(want) {
		return false
	}

	counts := make(map[KChange]int, len(got))
	for _, change := range got {
		counts[change]++
	}

	for _, change := range want {
		if counts[change] == 0 {
			return false
		}

		counts[change]--
	}

	return true
}

func TestControllerEventHandlerUpdateSameUid(t *testing.T) {
	queue := newTestQueue(t)

	newTestController().eventHandler(queue).OnUpdate(newDeployment(oldUid), newDeployment(oldUid))

	want := []KChange{NewKChange(KChangeUpsert, schema.EnsureUUID(oldUid), "ns/name")}
	if got := drain(queue); !slices.Equal(got, want) {
		t.Fatalf("expected %+v, got %+v", want, got)
	}
}

func TestControllerEventHandlerUpdateChangedUid(t *testing.T) {
	queue := newTestQueue(t)

	newTestController().eventHandler(queue).OnUpdate(newDeployment(oldUid), newDeployment(newUid))

	want := []KChange{
		NewKChange(KChangeDelete, schema.EnsureUUID(oldUid), "ns/name"),
		NewKChange(KChangeUpsert, schema.EnsureUUID(newUid), "ns/name"),
	}
	if got := drain(queue); !sameChanges(got, want) {
		t.Fatalf("expected %+v, got %+v", want, got)
	}
}

func deploymentList(uid ktypes.UID, resourceVersion string) *appsv1.DeploymentList {
	return &appsv1.DeploymentList{
		ListMeta: kmetav1.ListMeta{ResourceVersion: resourceVersion},
		Items: []appsv1.Deployment{
			{ObjectMeta: kmetav1.ObjectMeta{Namespace: "ns", Name: "api", UID: uid}},
		},
	}
}

// expiredWatch returns a watch whose first event is "410 Gone: resource version
// too old", which makes the reflector drop the watch and list again.
func expiredWatch() watch.Interface {
	// Buffered, so Error() doesn't block until the reflector reads it.
	fake := watch.NewFakeWithOptions(watch.FakeOptions{ChannelSize: 1})
	fake.Error(&kmetav1.Status{
		Status: kmetav1.StatusFailure,
		Code:   http.StatusGone,
		Reason: kmetav1.StatusReasonExpired,
	})

	return fake
}

// waitForChanges polls the queue until it has collected n changes.
func waitForChanges(t *testing.T, queue workqueue.TypedRateLimitingInterface[KChange], n int) []KChange {
	t.Helper()

	var changes []KChange
	for deadline := time.Now().Add(15 * time.Second); len(changes) < n; {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d changes, got %d: %+v", n, len(changes), changes)
		}
		time.Sleep(50 * time.Millisecond)
		changes = append(changes, drain(queue)...)
	}

	return changes
}

// TestInformerRelistDeliversUidChangeAsUpdate checks the premise behind the
// UpdateFunc of Controller.eventHandler with a real informer: a Deployment
// deleted and recreated under the same name while the watch is broken shows up
// after the relist as ONE update whose old and new UIDs differ.
func TestInformerRelistDeliversUidChangeAsUpdate(t *testing.T) {
	// client-go lists via a streaming watch by default, which would bypass the
	// ListWithContextFunc below. A plain ListWatch can't opt out, so switch the
	// feature off for this test (restored automatically).
	clientfeaturestesting.SetFeatureDuringTest(t, clientfeatures.WatchListClient, false)

	var lists, watches atomic.Int32
	listWatch := &cache.ListWatch{
		ListWithContextFunc: func(context.Context, kmetav1.ListOptions) (runtime.Object, error) {
			if lists.Add(1) == 1 {
				return deploymentList(oldUid, "1"), nil
			}

			return deploymentList(newUid, "2"), nil // the relist
		},
		WatchFuncWithContext: func(context.Context, kmetav1.ListOptions) (watch.Interface, error) {
			if watches.Add(1) == 1 {
				return expiredWatch(), nil
			}

			return watch.NewFake(), nil // silent, so nothing else happens
		},
	}

	queue := newTestQueue(t)

	informer := cache.NewSharedIndexInformer(listWatch, &appsv1.Deployment{}, 0, cache.Indexers{})
	if _, err := informer.AddEventHandler(newTestController().eventHandler(queue)); err != nil {
		t.Fatal(err)
	}
	go informer.RunWithContext(t.Context())

	// The reflector backs off before relisting, so this takes about a second.
	got := waitForChanges(t, queue, 3)

	want := []KChange{
		NewKChange(KChangeUpsert, schema.EnsureUUID(oldUid), "ns/api"), // 1st list
		NewKChange(KChangeDelete, schema.EnsureUUID(oldUid), "ns/api"), // relist: old UID is gone
		NewKChange(KChangeUpsert, schema.EnsureUUID(newUid), "ns/api"), // relist: new UID
	}
	if !sameChanges(got, want) {
		t.Fatalf("expected %+v, got %+v", want, got)
	}
}
