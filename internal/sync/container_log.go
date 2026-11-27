package sync

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-co-op/gocron"
	"github.com/icinga/icinga-go-library/com"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/cluster"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	kcorev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var (
	// scheduler runs the log sync of each container, tagged with its UUID.
	scheduler = gocron.NewScheduler(time.UTC)

	// containerLogs caches the latest log chunk of each container, by its UUID.
	containerLogs   = make(map[types.UUID]schema.ContainerLog)
	containerLogsMu sync.Mutex

	// forbiddenLogNamespaces holds the namespaces whose container logs were
	// denied, to warn about each only once.
	forbiddenLogNamespaces sync.Map
)

const (
	MaxConcurrentJobs int = 60
	ScheduleInterval      = 1 * time.Minute
	maxChunkDuration      = 15 * time.Minute
	MaxLogLength          = 1<<24 - 1 // mediumtext
)

type ContainerLogsConfig struct {
	Enable bool `yaml:"enable" env:"ENABLE" default:"true"`
}

func (c *ContainerLogsConfig) Validate() error {
	return nil
}

// containerLogSync syncs the logs of a single container to the database.
type containerLogSync struct {
	chunk     *schema.ContainerLog
	clientset *kubernetes.Clientset
	db        *kdatabase.DB
	log       *logging.Logger
}

// run syncs the logs of the container that were logged since the last run. It
// is called every ScheduleInterval.
func (cls *containerLogSync) run(ctx context.Context) error {
	return cls.syncContainerLogs(ctx)
}

// syncContainerLogs fetches the logs from the Kubernetes API for the given
// container and syncs them to the database.
func (cls *containerLogSync) syncContainerLogs(ctx context.Context) error {
	b := &logBuffer{cls: cls}

	logOptions := &kcorev1.PodLogOptions{
		Container:  cls.chunk.ContainerName,
		Timestamps: true,
	}
	if !cls.chunk.LastUpdate.Time().IsZero() {
		logOptions.SinceTime = new(kmetav1.NewTime(cls.chunk.LastUpdate.Time()))
	}

	body, err := cls.clientset.CoreV1().Pods(cls.chunk.Namespace).GetLogs(cls.chunk.PodName, logOptions).Stream(ctx)
	if err != nil {
		if kerrors.IsForbidden(err) {
			if _, warned := forbiddenLogNamespaces.LoadOrStore(cls.chunk.Namespace, struct{}{}); !warned {
				cls.log.Warnw(
					"Cannot get container logs. Skipping until permitted",
					zap.String("namespace", cls.chunk.Namespace),
					logging.Error(err),
				)
			}
		}

		// The scheduler running the log sync discards its errors.
		cls.log.Debugw(
			"Cannot get container logs",
			zap.String("namespace", cls.chunk.Namespace),
			zap.String("pod", cls.chunk.PodName),
			zap.String("container", cls.chunk.ContainerName),
			logging.Error(err),
		)

		return err
	}
	defer func() { _ = body.Close() }()

	r := bufio.NewReader(body)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			b.add(line)
		}

		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}

	return b.write(ctx)
}

// logBuffer holds the read but not yet written logs of a single syncContainerLogs run.
type logBuffer struct {
	cls *containerLogSync

	// Chunks that are modified but not yet upserted to the database.
	dirty []database.Entity
	// modified is set once the current chunk has been modified since it was
	// last queued.
	modified bool
	// caughtUp is set once a line newer than the already written ones is read.
	caughtUp bool
}

// flush queues the current chunk to be upserted if it has been modified.
func (b *logBuffer) flush() {
	if b.modified {
		chunk := *b.cls.chunk
		b.dirty = append(b.dirty, &chunk)
		b.modified = false
	}
}

// write upserts the modified chunks.
func (b *logBuffer) write(ctx context.Context) error {
	b.flush()

	if len(b.dirty) == 0 {
		return nil
	}

	entities := make(chan database.Entity, len(b.dirty))
	for _, e := range b.dirty {
		entities <- e
	}

	close(entities)
	b.dirty = nil

	return b.cls.db.UpsertStreamed(ctx, entities)
}

// add adds a timestamped log line to the current chunk, starting a new one if necessary.
func (b *logBuffer) add(line string) {
	rawTs, msg, _ := strings.Cut(line, " ")
	ts, err := time.Parse(time.RFC3339Nano, rawTs)
	if err != nil {
		return
	}

	// Containers can write any bytes, but the databases accept only valid UTF-8.
	msg = strings.ToValidUTF8(msg, "\uFFFD")

	// The stream starts with the lines up to LastUpdate that are already
	// written. Once a newer line has been read, a line with the same timestamp
	// as the line before it is new as well.
	if !b.caughtUp {
		if !ts.After(b.cls.chunk.LastUpdate.Time()) {
			return
		}
		b.caughtUp = true
	}

	if slot := ts.Truncate(maxChunkDuration); !slot.Equal(b.cls.chunk.ChunkStart.Time().Truncate(maxChunkDuration)) {
		b.flush()
		b.cls.chunk.ChunkStart = types.UnixMilli(slot)
		b.cls.chunk.Logs = ""
	} else if b.cls.chunk.Logs != "" && len(b.cls.chunk.Logs)+len(msg) > MaxLogLength {
		// The chunk is full, so continue in a new chunk within the same time
		// slot that starts at the timestamp of the current line.
		b.flush()
		start := ts.Truncate(time.Millisecond)
		if !start.After(b.cls.chunk.ChunkStart.Time()) {
			start = b.cls.chunk.ChunkStart.Time().Add(time.Millisecond)
		}
		b.cls.chunk.ChunkStart = types.UnixMilli(start)
		b.cls.chunk.Logs = ""
	}

	// Only a single line exceeding MaxLogLength is truncated.
	b.cls.chunk.Logs = schema.Text(truncate(string(b.cls.chunk.Logs)+msg, MaxLogLength))
	b.cls.chunk.LastUpdate = types.UnixMilli(ts)
	b.modified = true
}

// stopContainerLogSync removes the log sync of the given container, if any, and
// evicts the container from containerLogs.
func stopContainerLogSync(containerUuid types.UUID) error {
	if err := scheduler.RemoveByTag(containerUuid.String()); err != nil && !errors.Is(err, gocron.ErrJobNotFoundWithTag) {
		return err
	}

	containerLogsMu.Lock()
	delete(containerLogs, containerUuid)
	containerLogsMu.Unlock()

	return nil
}

// scheduleContainerLogSync starts a log sync for the given container if it has
// started and has none yet, and stops its sync otherwise.
func scheduleContainerLogSync(
	ctx context.Context, db *kdatabase.DB, clientset *kubernetes.Clientset, log *logging.Logger,
	pod *schema.Pod, container schema.ContainerCommon, started bool,
) error {
	if !started {
		return stopContainerLogSync(container.Uuid)
	}

	_, err := scheduler.FindJobsByTag(container.Uuid.String())
	if err == nil {
		return stopContainerLogSync(container.Uuid)
	}
	if !errors.Is(err, gocron.ErrJobNotFoundWithTag) {
		return err
	}

	containerLog := &schema.ContainerLog{
		ContainerUuid: container.Uuid,
		PodUuid:       container.PodUuid,
		ContainerName: container.Name,
		Namespace:     pod.Namespace,
		PodName:       pod.Name,
	}

	containerLogsMu.Lock()
	if cl, ok := containerLogs[container.Uuid]; ok {
		containerLog.ChunkStart = cl.ChunkStart
		containerLog.LastUpdate = cl.LastUpdate
		containerLog.Logs = schema.Text(truncate(string(cl.Logs), MaxLogLength))
	}
	containerLogsMu.Unlock()

	cls := &containerLogSync{
		chunk:     containerLog,
		clientset: clientset,
		db:        db,
		log:       log,
	}

	_, err = scheduler.Every(ScheduleInterval.String()).Tag(container.Uuid.String()).Do(func() error {
		return cls.run(ctx)
	})

	return err
}

// warmupContainerLogs fetches the latest log chunk of each container from the
// database and caches it in containerLogs.
func warmupContainerLogs(ctx context.Context, db *kdatabase.DB) error {
	g, ctx := errgroup.WithContext(ctx)

	meta := struct{ ClusterUuid types.UUID }{ClusterUuid: cluster.ClusterUuidFromContext(ctx)}

	query := db.BuildSelectStmt(schema.ContainerLog{}, schema.ContainerLog{}) +
		` WHERE "pod_uuid" IN (SELECT "uuid" FROM "pod" WHERE "cluster_uuid" = :cluster_uuid AND "deleted" IS NULL)` +
		` AND ("container_uuid", "chunk_start") IN (SELECT "container_uuid", MAX("chunk_start") FROM "container_log" GROUP BY "container_uuid")`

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
				containerLogs[containerLog.ContainerUuid] = *containerLog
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
