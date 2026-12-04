package sync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/cluster"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"golang.org/x/sync/errgroup"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// TestSyncContainersIgnoresLateUpsertOfDeletedPod checks that an upsert of a
// pod that arrives after its delete doesn't start a log sync, as the sync would
// write logs of the already deleted containers again.
func TestSyncContainersIgnoresLateUpsertOfDeletedPod(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectExec(`UPDATE "container_log" SET`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "container"`).WillReturnRows(sqlmock.NewRows([]string{"uuid", "pod_uuid"}))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("Unexpected request %s for the logs of a deleted pod", r.URL.Path)
	}))
	defer srv.Close()
	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(cluster.NewClusterUuidContext(context.Background(), types.UUID{UUID: [16]byte{1}}))
	g := &errgroup.Group{}
	defer func() {
		cancel()
		_ = g.Wait()
	}()

	upserts := make(chan database.Entity)
	deletes := make(chan any)
	SyncContainers(ctx, db, g, clientset, nopLogger, ContainerLogsConfig{Enable: true}, upserts, deletes)

	pod := &schema.Pod{}
	pod.Uuid = types.UUID{UUID: [16]byte{2}}
	pod.Namespace = "default"
	pod.Name = "deleted"
	container := &schema.Container{}
	container.Uuid = schema.NewUUID(pod.Uuid, "app")
	container.PodUuid = pod.Uuid
	container.Name = "app"
	container.State = types.MakeString("Running")
	pod.Containers = []*schema.Container{container}

	t.Cleanup(func() {
		containerLogSyncsMu.Lock()
		delete(containerLogSyncs, container.Uuid)
		containerLogSyncsMu.Unlock()
		delete(deletedPodIds, pod.Uuid.String())
	})

	deletes <- pod.Uuid
	upserts <- pod
	// The pods are handled one after the other, so the late upsert has been
	// handled once the next pod is received.
	upserts <- &schema.Pod{}

	containerLogSyncsMu.Lock()
	_, ok := containerLogSyncs[container.Uuid]
	containerLogSyncsMu.Unlock()
	if ok {
		t.Error("Late upsert of a deleted pod started a log sync")
	}
}

// TestSyncContainersDisabledSkipsDeletes checks that a pod delete doesn't query
// the containers of the pod if container logs are disabled, as there are no
// log syncs to stop.
func TestSyncContainersDisabledSkipsDeletes(t *testing.T) {
	// No query is expected, so any query fails and its error ends the group.
	db, _ := newMockDB(t)

	ctx, cancel := context.WithCancel(cluster.NewClusterUuidContext(context.Background(), types.UUID{UUID: [16]byte{1}}))
	defer cancel()
	g := &errgroup.Group{}

	upserts := make(chan database.Entity)
	deletes := make(chan any)
	SyncContainers(ctx, db, g, nil, nopLogger, ContainerLogsConfig{Enable: false}, upserts, deletes)

	deletes <- types.UUID{UUID: [16]byte{2}}
	// The pods are handled one after the other, so the delete has been handled
	// once the next pod is received.
	upserts <- &schema.Pod{}
	// Give a query started for the delete time to fail before the cancel.
	time.Sleep(100 * time.Millisecond)
	cancel()

	if err := g.Wait(); !errors.Is(err, context.Canceled) {
		t.Errorf("SyncContainers() = %v, want %v", err, context.Canceled)
	}
}
