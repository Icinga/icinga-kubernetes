package sync

import (
	"context"
	"errors"
	"time"

	"github.com/go-co-op/gocron"
	"github.com/icinga/icinga-go-library/com"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"golang.org/x/sync/errgroup"
	"k8s.io/client-go/kubernetes"
)

// deletedPodIds maps the IDs of deleted pods to when SyncContainers
// processed their deletion. Only the SyncContainers loop accesses it.
var deletedPodIds = make(map[string]time.Time)

// DeletedPodIdsTTL is how long SyncContainers remembers a deleted pod. Late
// upserts trail the deletion by the time a pending upsert batch takes to
// reach the database, so this leaves a wide margin while keeping the memory
// bounded by the pods deleted within that time.
const DeletedPodIdsTTL = 10 * time.Minute

// SyncContainers consumes from the `upsertPods` and `deletePods` chans
// concurrently and schedules a job for each of the containers (drawn from
// `upsertPods`) that periodically syncs the container logs with the database.
// When pods are deleted, matching log jobs are stopped and cached logs are
// evicted. Their container rows stay until the soft-deleted pod is purged.
func SyncContainers(
	ctx context.Context, db *kdatabase.DB, g *errgroup.Group, clientset *kubernetes.Clientset, log *logging.Logger,
	cfg ContainerLogsConfig, upsertPods <-chan database.Entity, deletePods <-chan any,
) {
	type containerFingerprint struct {
		Uuid    types.UUID
		PodUuid types.UUID
	}

	if cfg.Enable {
		// Fetch all container logs from the database
		err := make(chan error, 1)
		err <- warmupContainerLogs(ctx, db)
		close(err)
		com.ErrgroupReceive(g, err)
	}

	g.Go(func() error {
		scheduler.SetMaxConcurrentJobs(MaxConcurrentJobs, gocron.WaitMode)
		scheduler.TagsUnique()

		scheduler.StartAsync()
		defer scheduler.Stop()

		query := db.BuildSelectStmt(&schema.Container{}, containerFingerprint{}) + ` WHERE "pod_uuid"=:pod_uuid`

		// Sweep every minute. This way a pod lasts at most a minute longer than DeletedPodIdsTTL.
		sweep := time.NewTicker(time.Minute)
		defer sweep.Stop()

		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case now := <-sweep.C:
				for id, deleted := range deletedPodIds {
					if now.Sub(deleted) > DeletedPodIdsTTL {
						delete(deletedPodIds, id)
					}
				}
			case podUuid, ok := <-deletePods:
				if !ok {
					return nil
				}

				if !cfg.Enable {
					// No log jobs to stop, so only drain the channel
					break
				}

				meta := &containerFingerprint{PodUuid: podUuid.(types.UUID)}
				if _, ok := deletedPodIds[meta.PodUuid.String()]; ok {
					// The controller deletes a pod once for each of its events
					// still queued after the pod is gone, so the same pod ID may
					// arrive here more than once.
					break
				}
				deletedPodIds[meta.PodUuid.String()] = time.Now()

				entities, errs := db.YieldAll(ctx, func() database.Entity { return &schema.Container{} }, query, meta)
				com.ErrgroupReceive(g, errs)

				g.Go(func() error {
					for {
						select {
						case <-ctx.Done():
							return ctx.Err()
						case e, ok := <-entities:
							if !ok {
								return nil
							}

							container := e.(*schema.Container)

							if err := scheduler.RemoveByTag(container.Uuid.String()); err != nil && !errors.Is(err, gocron.ErrJobNotFoundWithTag) {
								return err
							}

							containerLogsMu.Lock()
							delete(containerLogs, container.Uuid.String())
							containerLogsMu.Unlock()
						}
					}
				})
			case e, ok := <-upsertPods:
				if !ok {
					return nil
				}

				pod := e.(*schema.Pod)

				// A late upsert may finish after logical deletion. Ignore it so
				// that log collection does not restart for the deleted pod.
				if _, ok := deletedPodIds[pod.Uuid.String()]; ok {
					continue
				}

				if !cfg.Enable {
					// Only drain the channel
					break
				}

				for _, container := range pod.Containers {
					_, err := scheduler.FindJobsByTag(container.Uuid.String())
					if err != nil && !errors.Is(err, gocron.ErrJobNotFoundWithTag) {
						return err
					}

					if container.Started.Bool && err != nil {
						containerLog := &schema.ContainerLog{
							ContainerUuid: container.Uuid,
							PodUuid:       container.PodUuid,
							ContainerName: container.Name,
							Namespace:     pod.Namespace,
							PodName:       pod.Name,
						}

						containerLogsMu.Lock()
						if cl, ok := containerLogs[container.Uuid.String()]; ok {
							containerLog.Logs = schema.Text(truncate(string(cl.Logs), MaxLogLength))
						}
						containerLogsMu.Unlock()

						scheduler.Every(ScheduleInterval.String()).Tag(container.Uuid.String())
						if _, err := scheduler.Do(syncContainerLogs, ctx, containerLog, clientset, db, log); err != nil {
							return err
						}
					} else if err == nil {
						if err := scheduler.RemoveByTag(container.Uuid.String()); err != nil {
							return err
						}

						containerLogsMu.Lock()
						delete(containerLogs, container.Uuid.String())
						containerLogsMu.Unlock()
					}
				}
			}
		}
	})
}
