package sync

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-co-op/gocron"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"
	kcorev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var (
	// scheduler runs the log sync of each container, tagged with its UUID.
	scheduler = gocron.NewScheduler(time.UTC)

	// forbiddenLogNamespaces holds the namespaces whose container logs were
	// denied, to warn about each only once.
	forbiddenLogNamespaces sync.Map
)

const (
	MaxConcurrentJobs int = 60
	ScheduleInterval      = 10 * time.Second
	maxChunkDuration      = 1 * time.Minute
	maxChunkSize          = 1<<23 - 1 // Half of mediumblob, leaving room for COMPRESS() overhead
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

	// resumed is set once the sync has continued after the logs that are
	// already in the database.
	resumed bool
}

// run syncs the logs of the container that were logged since the last run. It
// is called every ScheduleInterval.
func (cls *containerLogSync) run(ctx context.Context) error {
	if !cls.resumed {
		if err := cls.resumeSync(ctx); err != nil {
			return err
		}

		cls.resumed = true
	}

	return cls.syncContainerLogs(ctx, false)
}

// syncContainerLogs fetches the logs from the Kubernetes API for the given
// container and syncs them to the database. If previous is set, the logs of the
// last terminated instance of the container are synced instead.
func (cls *containerLogSync) syncContainerLogs(ctx context.Context, previous bool) error {
	b := &logBuffer{cls: cls, before: *cls.chunk}

	logOptions := &kcorev1.PodLogOptions{
		Container:  cls.chunk.ContainerName,
		Timestamps: true,
		Previous:   previous,
	}
	if !cls.chunk.LastUpdate.Time().IsZero() {
		logOptions.SinceTime = new(kmetav1.NewTime(cls.chunk.LastUpdate.Time()))
	}

	body, err := cls.clientset.CoreV1().Pods(cls.chunk.Namespace).GetLogs(cls.chunk.PodName, logOptions).Stream(ctx)
	if err != nil {
		if previous && kerrors.IsBadRequest(err) {
			// The container has not restarted, or the logs of its terminated
			// instance are no longer available.
			return nil
		}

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
			*cls.chunk = b.before

			return err
		}
	}

	return b.write(ctx)
}

// resume seals the open log chunks of the container in the database and
// continues in a new chunk right after the last one, as warmupContainerLogs
// does for all containers on startup.
func (cls *containerLogSync) resume(ctx context.Context) error {
	seal := cls.db.Rebind(sealStmt + ` AND "container_uuid" = ?`)
	if _, err := cls.db.ExecContext(ctx, seal, cls.chunk.ContainerUuid); err != nil {
		return database.CantPerformQuery(err, seal)
	}

	var last schema.ContainerLog
	query := cls.db.Rebind(`SELECT "chunk_start", "last_update" FROM "container_log" WHERE "container_uuid" = ? ORDER BY "chunk_start" DESC LIMIT 1`)
	if err := cls.db.GetContext(ctx, &last, query, cls.chunk.ContainerUuid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}

		return database.CantPerformQuery(err, query)
	}

	cls.chunk.ChunkStart = types.UnixMilli(last.ChunkStart.Time().Add(time.Millisecond))
	cls.chunk.Size = 0
	cls.chunk.Sealed = types.MakeBool(false)
	cls.chunk.LastUpdate = last.LastUpdate

	return nil
}

// seal compresses the given chunks of the container in the database.
func (cls *containerLogSync) seal(ctx context.Context, chunks []types.UnixMilli) error {
	if len(chunks) == 0 {
		return nil
	}

	query, args, err := sqlx.In(sealStmt+` AND "container_uuid" = ? AND "chunk_start" IN (?)`, cls.chunk.ContainerUuid, chunks)
	if err != nil {
		return err
	}

	query = cls.db.Rebind(query)
	if _, err := cls.db.ExecContext(ctx, query, args...); err != nil {
		return database.CantPerformQuery(err, query)
	}

	return nil
}

// resumeSync continues after the logs that are already in the database,
// starting with those the terminated instance of the container, if any, logged
// after the last sync.
func (cls *containerLogSync) resumeSync(ctx context.Context) error {
	if err := cls.resume(ctx); err != nil {
		return err
	}

	return cls.syncContainerLogs(ctx, true)
}

// appendLogsStmt inserts a log chunk or appends to it if it already exists.
// Sealed chunks are compressed and therefore never appended to.
const appendLogsStmt = `INSERT INTO "container_log"
	("container_uuid", "chunk_start", "pod_uuid", "logs", "size", "sealed", "last_update")
	VALUES (:container_uuid, :chunk_start, :pod_uuid, :logs, :size, :sealed, :last_update)
	ON DUPLICATE KEY UPDATE
	"logs" = IF("sealed" = 'n', CONCAT("logs", VALUES("logs")), "logs"),
	"size" = IF("sealed" = 'n', "size" + VALUES("size"), "size"),
	"last_update" = IF("sealed" = 'n', VALUES("last_update"), "last_update")`

// sealStmt compresses all open chunks.
const sealStmt = `UPDATE "container_log" SET "logs" = COMPRESS("logs"), "sealed" = 'y' WHERE "sealed" = 'n'`

// appendLogs appends the given chunks in a single transaction, so that either
// all or none of them are written.
func appendLogs(ctx context.Context, db *kdatabase.DB, chunks []schema.ContainerLog) error {
	if len(chunks) == 0 {
		return nil
	}

	return db.ExecTx(ctx, nil, func(ctx context.Context, tx *sqlx.Tx) error {
		for _, c := range chunks {
			if _, err := tx.NamedExecContext(ctx, appendLogsStmt, c); err != nil {
				return database.CantPerformQuery(err, appendLogsStmt)
			}
		}

		return nil
	})
}

// logBuffer holds the read but not yet written logs of a single syncContainerLogs run.
type logBuffer struct {
	cls *containerLogSync

	// State of the last write, restored if the logs can't be read or written,
	// so that the next sync reads them again.
	before schema.ContainerLog

	// Parts of chunks that are read but not yet appended to the database.
	dirty []schema.ContainerLog
	// Start of each chunk that is complete but not yet sealed.
	completed []types.UnixMilli
	// The not yet written logs of the current chunk.
	logs strings.Builder
	// caughtUp is set once a line newer than the already written ones is read.
	caughtUp bool
}

// flush queues the not yet written logs of the current chunk to be appended.
func (b *logBuffer) flush() {
	if b.logs.Len() > 0 {
		chunk := *b.cls.chunk
		chunk.Logs = schema.Text(b.logs.String())
		chunk.Size = b.logs.Len()
		b.dirty = append(b.dirty, chunk)
		b.logs.Reset()
	}
}

// rotate flushes and completes the current chunk before a new one is started.
func (b *logBuffer) rotate() {
	b.flush()

	if !b.cls.chunk.ChunkStart.Time().IsZero() && !b.cls.chunk.Sealed.Bool {
		b.completed = append(b.completed, b.cls.chunk.ChunkStart)
	}
}

// write appends the read logs and seals the completed chunks.
func (b *logBuffer) write(ctx context.Context) error {
	b.flush()

	if err := appendLogs(ctx, b.cls.db, b.dirty); err != nil {
		*b.cls.chunk = b.before

		return err
	}
	b.dirty = nil
	b.before = *b.cls.chunk

	// The current chunk is complete as well once its time slot is over.
	current := !b.cls.chunk.ChunkStart.Time().IsZero() && !b.cls.chunk.Sealed.Bool &&
		!time.Now().Before(b.cls.chunk.ChunkStart.Time().Truncate(maxChunkDuration).Add(maxChunkDuration))
	if current {
		b.completed = append(b.completed, b.cls.chunk.ChunkStart)
	}

	if err := b.cls.seal(ctx, b.completed); err != nil {
		return err
	}
	b.completed = nil

	if current {
		b.cls.chunk.Sealed = types.MakeBool(true)
	}

	b.before = *b.cls.chunk

	return nil
}

// add adds a timestamped log line to the current chunk, starting a new one if necessary.
func (b *logBuffer) add(line string) {
	rawTs, msg, _ := strings.Cut(line, " ")
	// The last line of a stream may lack its newline, and would then merge with
	// the next line added to the chunk.
	if !strings.HasSuffix(msg, "\n") {
		msg += "\n"
	}
	ts, err := time.Parse(time.RFC3339Nano, rawTs)
	if err != nil {
		return
	}

	// Containers can write any bytes, but the databases accept only valid UTF-8.
	msg = strings.ToValidUTF8(msg, "\uFFFD")

	// A resumed stream starts with the lines up to LastUpdate that are already
	// written. Once a newer line has been read, a line with the same timestamp
	// as the line before it is new as well.
	if !b.caughtUp {
		if !ts.After(b.cls.chunk.LastUpdate.Time()) {
			return
		}
		b.caughtUp = true
	}

	if slot := ts.Truncate(maxChunkDuration); !slot.Equal(b.cls.chunk.ChunkStart.Time().Truncate(maxChunkDuration)) {
		b.rotate()
		b.cls.chunk.ChunkStart = types.UnixMilli(slot)
		b.cls.chunk.Size = 0
		b.cls.chunk.Sealed = types.MakeBool(false)
	} else if b.cls.chunk.Sealed.Bool || (b.cls.chunk.Size > 0 && b.cls.chunk.Size+len(msg) > maxChunkSize) {
		// The chunk is full or already sealed, so continue in a new chunk within
		// the same time slot that starts at the timestamp of the current line.
		b.rotate()
		start := ts.Truncate(time.Millisecond)
		if !start.After(b.cls.chunk.ChunkStart.Time()) {
			start = b.cls.chunk.ChunkStart.Time().Add(time.Millisecond)
		}
		b.cls.chunk.ChunkStart = types.UnixMilli(start)
		b.cls.chunk.Size = 0
		b.cls.chunk.Sealed = types.MakeBool(false)
	}

	// Only a single line exceeding maxChunkSize is truncated.
	msg = truncate(msg, maxChunkSize)
	b.logs.WriteString(msg)
	b.cls.chunk.Size += len(msg)
	b.cls.chunk.LastUpdate = types.UnixMilli(ts)
}

// stopContainerLogSync removes the log sync of the given container, if any.
func stopContainerLogSync(containerUuid types.UUID) error {
	if err := scheduler.RemoveByTag(containerUuid.String()); err != nil && !errors.Is(err, gocron.ErrJobNotFoundWithTag) {
		return err
	}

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
		Sealed:        types.MakeBool(false),
	}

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

// warmupContainerLogs seals all open log chunks in the database, so that they
// are never appended to again. Each sync continues after them on its own, see
// resume.
func warmupContainerLogs(ctx context.Context, db *kdatabase.DB) error {
	if _, err := db.ExecContext(ctx, sealStmt); err != nil {
		return database.CantPerformQuery(err, sealStmt)
	}

	return nil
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
