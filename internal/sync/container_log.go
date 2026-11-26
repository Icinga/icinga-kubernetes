package sync

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-co-op/gocron"
	"github.com/icinga/icinga-go-library/com"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/cluster"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"golang.org/x/sync/errgroup"
	kcorev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
)

var (
	scheduler = gocron.NewScheduler(time.UTC)

	containerLogs   = make(map[string]schema.ContainerLog)
	containerLogsMu sync.Mutex
)

const (
	MaxConcurrentJobs int = 60
	ScheduleInterval      = 5 * time.Minute
	MaxLogLength          = 1<<16 - 1
)

type ContainerLogsConfig struct {
	Enable bool `yaml:"enable" env:"ENABLE" default:"true"`
}

func (c *ContainerLogsConfig) Validate() error {
	return nil
}

// syncContainerLogs fetches the logs from the kubernetes API for the given
// container and syncs to the database.
func syncContainerLogs(ctx context.Context, cl *schema.ContainerLog, clientset *kubernetes.Clientset, db *kdatabase.DB) error {
	logOptions := &kcorev1.PodLogOptions{Container: cl.ContainerName}
	if !cl.LastUpdate.Time().IsZero() {
		sinceSeconds := int64(time.Since(cl.LastUpdate.Time()).Seconds())
		logOptions.SinceSeconds = &sinceSeconds
	}

	req := clientset.CoreV1().Pods(cl.Namespace).GetLogs(cl.PodName, logOptions)
	body, err := req.Stream(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()

	logs, err := io.ReadAll(body)
	if err != nil || len(logs) == 0 {
		return err
	}

	cl.LastUpdate = types.UnixMilli(time.Now())
	cl.Logs = truncate(cl.Logs+string(logs), MaxLogLength)
	entities := make(chan database.Entity, 1)
	entities <- cl
	close(entities)

	return db.UpsertStreamed(ctx, entities)
}

// warmupContainerLogs fetches the container logs of the current cluster's pods from the
// database and caches them in the containerLogs variable.
func warmupContainerLogs(ctx context.Context, db *kdatabase.DB) error {
	g, ctx := errgroup.WithContext(ctx)

	meta := struct{ ClusterUuid types.UUID }{ClusterUuid: cluster.ClusterUuidFromContext(ctx)}
	query := db.BuildSelectStmt(schema.ContainerLog{}, schema.ContainerLog{}) +
		` WHERE "pod_uuid" IN (SELECT "uuid" FROM "pod" WHERE "cluster_uuid" = :cluster_uuid AND "deleted" IS NULL)`

	entities, errs := db.YieldAll(ctx, func() database.Entity { return &schema.ContainerLog{} }, query, meta)
	com.ErrgroupReceive(g, errs)

	g.Go(func() error {
		containerLogsMu.Lock()
		defer containerLogsMu.Unlock()

		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case e, ok := <-entities:
				if !ok {
					return nil
				}

				containerLog := e.(*schema.ContainerLog)
				containerLogs[containerLog.ContainerUuid.String()] = *containerLog
			}
		}
	})

	return g.Wait()
}

// truncate truncates a UTF-8 string from the front to ensure it does not
// exceed the given byte length. It also removes content before the first
// newline character if one is found in the truncated string.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	i := len(s) - n

	// Avoid splitting a UTF-8 character.
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}

	truncated := s[i:]
	if newline := strings.IndexByte(truncated, '\n'); newline != -1 {
		// Remove content before the newline and the newline character itself.
		truncated = truncated[newline+1:]
	}

	return truncated
}
