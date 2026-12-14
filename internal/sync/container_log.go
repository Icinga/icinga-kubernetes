package sync

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/icinga/icinga-go-library/backoff"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/retry"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/cluster"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	kcorev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var (
	// containerLogSyncs holds the log sync of each container by its UUID until
	// the sync has exited.
	containerLogSyncs   = make(map[types.UUID]*containerLogSync)
	containerLogSyncsMu sync.Mutex

	// forbiddenLogNamespaces holds the namespaces whose container logs were
	// denied, to warn about each only once.
	forbiddenLogNamespaces sync.Map
)

const (
	// ContainerLogRetention is how long log chunks are kept after their last log line.
	ContainerLogRetention = time.Hour

	// Interval to write streamed logs and to retry failed log streams
	logWriteInterval = 10 * time.Second
	// Upper bound for the exponentially growing delay between failed retries
	maxRetryInterval = 2 * time.Minute
	// Maximum timespan a chunk can cover
	maxChunkDuration = 1 * time.Minute
	// Half of mediumblob, leaving room for COMPRESS() overhead
	maxChunkSize = 1<<23 - 1
)

type ContainerLogsConfig struct {
	Enable bool `yaml:"enable" env:"ENABLE" default:"true"`
}

func (c *ContainerLogsConfig) Validate() error {
	return nil
}

// containerLogSync syncs the logs of a single container to the database.
type containerLogSync struct {
	// podUuid is the UUID of the container's pod. Unlike chunk, which the sync
	// modifies, it never changes, so it can be read under containerLogSyncsMu.
	podUuid   types.UUID
	chunk     *schema.ContainerLog
	clientset *kubernetes.Clientset
	db        *kdatabase.DB
	log       *logging.Logger

	cancel context.CancelFunc
	// Closed once the sync has exited.
	done chan struct{}

	// stopped is set once the sync has been stopped. Guarded by containerLogSyncsMu.
	stopped bool
	// finished is set if the sync has exited after its container terminated,
	// rather than having been stopped. Guarded by containerLogSyncsMu.
	finished bool

	// final is set once the container has terminated, so that the sync exits
	// after it has synced the remaining logs instead of reconnecting.
	final atomic.Bool
}

// run syncs the logs of the container until the sync is stopped or, if final is
// set, the container's logs are synced. prev is the sync of the previous
// container instance, if any.
func (cls *containerLogSync) run(ctx context.Context, prev *containerLogSync) error {
	defer func() {
		containerLogSyncsMu.Lock()
		defer containerLogSyncsMu.Unlock()

		// A finished sync is kept, so that its terminated container isn't
		// synced again.
		if !cls.finished && containerLogSyncs[cls.chunk.ContainerUuid] == cls {
			delete(containerLogSyncs, cls.chunk.ContainerUuid)
		}

		close(cls.done)
	}()

	// Wait for the stopped sync of the previous container instance, so that it
	// doesn't write to the chunks this sync resumes.
	if prev != nil {
		// prev is stopped or finished and exits soon. It is waited for even if
		// this sync is stopped, as a later sync only waits for this one.
		<-prev.done
		if ctx.Err() != nil {
			return nil
		}
	}

	retryBackoff := backoff.NewExponentialWithJitter(logWriteInterval, maxRetryInterval)

	for {
		var final bool
		// Failed attempts since logs were last written or a stream was last
		// open for longer than maxRetryInterval. Counted here instead of using
		// the attempt of WithBackoff, so that a stream which worked before it
		// broke resets the backoff. Otherwise, separate stream
		// drops over the life of a long-running container would add up until
		// every reconnect waits maxRetryInterval.
		var failures uint64
		// When the current retries began, reset along with failures for the
		// same reason, instead of using the elapsed time of WithBackoff.
		retryStart := time.Now()

		// Consecutive errors double the delay up to maxRetryInterval, with jitter
		// so that the syncs of all containers don't retry in lockstep after an
		// outage of the API server or database. Each successful sync ends the
		// call, which resets the backoff. Every error but a missing pod or
		// container is retried until the sync is stopped.
		err := retry.WithBackoff(
			ctx,
			func(ctx context.Context) error {
				// The sync is resumed each time a stream is (re)opened, so that
				// the chunks completed before it are sealed and the sync
				// continues after the logs that are actually in the database.
				if err := cls.resume(ctx); err != nil {
					return err
				}

				// A failed write restores the chunk to the last successful
				// one, so LastUpdate has only advanced if logs were written.
				lastUpdate := cls.chunk.LastUpdate
				// A stream that was open for longer than the longest backoff
				// worked as well, even if its container logged nothing.
				var followStart time.Time
				defer func() {
					if cls.chunk.LastUpdate > lastUpdate ||
						(!followStart.IsZero() && time.Since(followStart) > maxRetryInterval) {
						failures = 0
						retryStart = time.Now()
					}
				}()

				// A sync that started after the container terminated has read
				// all of its logs. The flag is read before the stream is opened,
				// as it may be set while the stream is open: if the stream
				// dropped before the container terminated, the logs in between
				// have not been read yet.
				final = cls.final.Load()

				// The container may have restarted while no stream was open,
				// e.g. while waiting for a retry, so the logs its previous
				// instance wrote after the last read line are read first.
				if err := cls.syncPreviousContainerLogs(ctx); err != nil {
					return err
				}

				// The stream ends when the container terminates or the
				// connection drops, and is then reopened after the last read
				// log line.
				followStart = time.Now()

				return cls.followContainerLogs(ctx)
			},
			func(err error) bool {
				// A missing pod or container never comes back, and its sync is
				// stopped anyway.
				return !kerrors.IsNotFound(err)
			},
			func(uint64) time.Duration {
				return retryBackoff(failures)
			},
			retry.Settings{
				// Called right before the backoff, so the failure is counted
				// here, and the log shows the attempt the backoff follows.
				OnRetryableError: func(_ time.Duration, _ uint64, err, _ error) {
					failures++

					logw := cls.log.Errorw
					if kerrors.IsForbidden(err) {
						// streamContainerLogs warns about each namespace only once.
						logw = cls.log.Debugw
					}

					logw(
						"Cannot sync container logs. Retrying",
						zap.Duration("after", time.Since(retryStart)),
						zap.Uint64("attempt", failures),
						logging.Error(err),
					)
				},
			},
		)
		if err != nil {
			if ctx.Err() == nil {
				cls.log.Errorw("Cannot sync container logs. Stopped retrying", logging.Error(err))
			}

			return nil
		}

		if final {
			// The container may have run again since final was read, in which
			// case the stream may have followed its new instance and the sync
			// continues. Decided under the lock, so that
			// scheduleContainerLogSync either clears final in time or sees the
			// sync finished and starts a new one.
			containerLogSyncsMu.Lock()
			cls.finished = !cls.stopped && cls.final.Load()
			containerLogSyncsMu.Unlock()

			if cls.finished {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(logWriteInterval):
		}
	}
}

// syncPreviousContainerLogs syncs the logs of the last terminated instance of the container.
func (cls *containerLogSync) syncPreviousContainerLogs(ctx context.Context) error {
	body, err := cls.streamContainerLogs(ctx, kcorev1.PodLogOptions{Previous: true})
	if err != nil {
		if kerrors.IsBadRequest(err) {
			// The container has not restarted, or the logs of its terminated
			// instance are no longer available.
			return nil
		}

		return err
	}

	return cls.syncContainerLogs(ctx, body)
}

// followContainerLogs syncs the logs of the running instance of the container
// until it terminates or the connection drops.
func (cls *containerLogSync) followContainerLogs(ctx context.Context) error {
	body, err := cls.streamContainerLogs(ctx, kcorev1.PodLogOptions{Follow: true})
	if err != nil {
		return err
	}

	return cls.syncContainerLogs(ctx, body)
}

// streamContainerLogs opens a stream of the container's logs from the
// Kubernetes API with the given options, starting after the last synced log
// line.
func (cls *containerLogSync) streamContainerLogs(
	ctx context.Context, opts kcorev1.PodLogOptions,
) (io.ReadCloser, error) {
	// Lines older than the retention would be deleted by the next cleanup right
	// after they are written, so they are not requested at all. Without this, a
	// container whose chunks the cleanup already deleted would get its whole
	// log re-read on each resume.
	since := time.Now().Add(-ContainerLogRetention)
	if lastUpdate := time.Unix(0, cls.chunk.LastUpdate); lastUpdate.After(since) {
		since = lastUpdate
	}
	opts.Container = cls.chunk.ContainerName
	opts.Timestamps = true
	opts.SinceTime = new(kmetav1.NewTime(since))

	body, err := cls.clientset.CoreV1().Pods(cls.chunk.Namespace).GetLogs(cls.chunk.PodName, &opts).Stream(ctx)
	if kerrors.IsForbidden(err) {
		if _, warned := forbiddenLogNamespaces.LoadOrStore(cls.chunk.Namespace, struct{}{}); !warned {
			cls.log.Warnw("Cannot get container logs. Skipping until permitted", logging.Error(err))
		}
	}

	return body, err
}

// syncContainerLogs reads the logs from body and syncs them to the database
// every logWriteInterval until the stream ends. It closes body.
func (cls *containerLogSync) syncContainerLogs(ctx context.Context, body io.ReadCloser) error {
	defer func() { _ = body.Close() }()

	b := &logBuffer{cls: cls, before: *cls.chunk}

	// Cancels readLines once the sync returns, so that it doesn't block on
	// handing over a line that is no longer received.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	lines, readErr := readLines(ctx, body)

	ticker := time.NewTicker(logWriteInterval)
	defer ticker.Stop()

	// stop writes the logs read so far once the sync is stopped, as they can't
	// be read again once the pod is deleted.
	stop := func() error {
		writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), logWriteInterval)
		defer cancelWrite()
		if err := b.write(writeCtx); err != nil {
			cls.log.Errorw("Cannot write logs of stopped container", logging.Error(err))
		}

		return ctx.Err()
	}

	for {
		select {
		case <-ctx.Done():
			return stop()
		case <-ticker.C:
			if err := b.write(ctx); err != nil {
				return err
			}
		case line, ok := <-lines:
			if !ok {
				// Stopping the sync aborts the stream as well, so the end of
				// the stream may be received before ctx.Done().
				if ctx.Err() != nil {
					return stop()
				}

				select {
				case err := <-readErr:
					*cls.chunk = b.before

					return err
				default:
					return b.write(ctx)
				}
			}

			b.add(line)
		}
	}
}

// resume seals the open log chunks of the container in the database and
// continues in a new chunk right after the last one, as warmupContainerLogs
// does for all containers on startup.
func (cls *containerLogSync) resume(ctx context.Context) error {
	seal := cls.db.Rebind(sealStmt(cls.db.DriverName()) + ` AND "container_uuid" = ?`)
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

	query, args, err := sqlx.In(sealStmt(cls.db.DriverName())+` AND "container_uuid" = ? AND "chunk_start" IN (?)`, cls.chunk.ContainerUuid, chunks)
	if err != nil {
		return err
	}

	query = cls.db.Rebind(query)
	if _, err := cls.db.ExecContext(ctx, query, args...); err != nil {
		return database.CantPerformQuery(err, query)
	}

	return nil
}

// appendLogsStmt returns the statement that inserts a log chunk or appends to
// it if it already exists. Sealed chunks are never appended to, as they are
// compressed on MySQL.
func appendLogsStmt(driverName string) string {
	const insert = `INSERT INTO "container_log"
	("container_uuid", "chunk_start", "pod_uuid", "logs", "size", "sealed", "last_update")
	VALUES (:container_uuid, :chunk_start, :pod_uuid, :logs, :size, :sealed, :last_update)`

	if driverName == database.PostgreSQL {
		return insert + `
	ON CONFLICT ("container_uuid", "chunk_start") DO UPDATE SET
	"logs" = "container_log"."logs" || EXCLUDED."logs",
	"size" = "container_log"."size" + EXCLUDED."size",
	"last_update" = EXCLUDED."last_update"
	WHERE "container_log"."sealed" = 'n'`
	}

	return insert + `
	ON DUPLICATE KEY UPDATE
	"logs" = IF("sealed" = 'n', CONCAT("logs", VALUES("logs")), "logs"),
	"size" = IF("sealed" = 'n', "size" + VALUES("size"), "size"),
	"last_update" = IF("sealed" = 'n', VALUES("last_update"), "last_update")`
}

// sealStmt returns the statement that seals all open chunks. On MySQL, it
// compresses them. PostgreSQL compresses the logs column itself with lz4.
func sealStmt(driverName string) string {
	if driverName == database.PostgreSQL {
		return `UPDATE "container_log" SET "sealed" = 'y' WHERE "sealed" = 'n'`
	}

	return `UPDATE "container_log" SET "logs" = COMPRESS("logs"), "sealed" = 'y' WHERE "sealed" = 'n'`
}

// errChunkSealed is returned if logs could not be appended to a sealed chunk.
var errChunkSealed = errors.New("cannot append logs to a sealed chunk")

// appendLogs appends the given chunks in a single transaction, so that either
// all or none of them are written.
func appendLogs(ctx context.Context, db *kdatabase.DB, chunks []schema.ContainerLog) error {
	if len(chunks) == 0 {
		return nil
	}

	stmt := appendLogsStmt(db.DriverName())

	return db.ExecTx(ctx, nil, func(ctx context.Context, tx *sqlx.Tx) error {
		for _, c := range chunks {
			rs, err := tx.NamedExecContext(ctx, stmt, c)
			if err != nil {
				return database.CantPerformQuery(err, stmt)
			}

			// No row is affected if the chunk is sealed, e.g. by the warmup of
			// another instance, as the statement then leaves it unchanged.
			if n, err := rs.RowsAffected(); err != nil {
				return database.CantPerformQuery(err, stmt)
			} else if n == 0 {
				return errChunkSealed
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

	if b.cls.chunk.ChunkStarted() && !b.cls.chunk.IsSealed() {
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
	current := b.cls.chunk.ChunkStarted() && !b.cls.chunk.IsSealed() &&
		!time.Now().Before(chunkSlotEnd(b.cls.chunk.ChunkStart))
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

	// SinceTime is sent with only second precision, so a resumed stream starts
	// with lines that are already written. Skip lines up to LastUpdate until the
	// first newer one. All lines after it are new, whatever their timestamp.
	// This also skips lines that weren't written yet but aren't newer than
	// LastUpdate, i.e. ones from the same nanosecond, or older ones after a
	// clock step, as they can't be told apart from written ones.
	if !b.caughtUp {
		if ts.UnixNano() <= b.cls.chunk.LastUpdate {
			return
		}
		b.caughtUp = true
	}

	if slot := chunkSlotStart(types.UnixMilli(ts)); slot.After(chunkSlotStart(b.cls.chunk.ChunkStart)) {
		b.rotate()
		b.cls.chunk.ChunkStart = types.UnixMilli(slot)
		b.cls.chunk.Size = 0
		b.cls.chunk.Sealed = types.MakeBool(false)
	} else if b.cls.chunk.IsSealed() || (b.cls.chunk.Size > 0 && b.cls.chunk.Size+len(msg) > maxChunkSize) {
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

	if len(msg) > maxChunkSize {
		msg = truncateLine(msg, maxChunkSize-1) + "\n"
	}
	b.logs.WriteString(msg)
	b.cls.chunk.Size += len(msg)
	// A line can be older than the one before it, e.g. after a clock step, but
	// LastUpdate must not go back, as a resume would then add lines again.
	b.cls.chunk.LastUpdate = max(b.cls.chunk.LastUpdate, ts.UnixNano())
}

// chunkSlotStart returns the start of the time slot of the chunk that starts at start.
func chunkSlotStart(start types.UnixMilli) time.Time {
	return start.Time().Truncate(maxChunkDuration)
}

// chunkSlotEnd returns the end of the time slot of the chunk that starts at start.
func chunkSlotEnd(start types.UnixMilli) time.Time {
	return chunkSlotStart(start).Add(maxChunkDuration)
}

// truncateLine cuts line to at most n bytes without splitting the rune at the
// cut. Invalid bytes elsewhere in the line are kept as they are.
func truncateLine(line string, n int) string {
	// Back off to the start of the rune at the cut, if it is a multibyte rune.
	for i := 0; i < utf8.UTFMax-1 && n > 0 && !utf8.RuneStart(line[n]); i++ {
		n--
	}

	return line[:n]
}

// readLines reads the lines of r in the background, as reading blocks until the
// container logs the next line. Lines longer than maxChunkSize are cut, see
// readLine. The returned lines chan is closed once r is exhausted, and a read
// error other than io.EOF is sent to the error chan.
func readLines(ctx context.Context, r io.Reader) (<-chan string, <-chan error) {
	lines := make(chan string)
	readErr := make(chan error, 1)

	go func() {
		defer close(lines)

		br := bufio.NewReader(r)
		for {
			line, err := readLine(br)
			if line != "" {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}

			if err != nil {
				if err != io.EOF {
					readErr <- err
				}

				return
			}
		}
	}()

	return lines, readErr
}

// readLine reads the next line of br like ReadString('\n'), but keeps at most
// maxChunkSize bytes of it, cut on a rune boundary. The rest of the line,
// including its newline, is discarded while reading, so that a container that
// writes a huge line doesn't make the daemon hold all of it in memory.
func readLine(br *bufio.Reader) (string, error) {
	var line []byte
	for {
		frag, err := br.ReadSlice('\n')
		// One byte more than kept, so that truncateLine can tell whether the
		// cut splits a rune.
		if room := maxChunkSize + 1 - len(line); room > 0 {
			line = append(line, frag[:min(len(frag), room)]...)
		}

		if err != bufio.ErrBufferFull {
			if len(line) > maxChunkSize {
				return truncateLine(string(line), maxChunkSize), err
			}

			return string(line), err
		}
	}
}

// stopContainerLogSync cancels the log sync of the given container, if any. A
// running sync removes itself from containerLogSyncs once it has exited.
func stopContainerLogSync(containerUuid types.UUID) {
	containerLogSyncsMu.Lock()
	defer containerLogSyncsMu.Unlock()

	if cls, ok := containerLogSyncs[containerUuid]; ok {
		cls.stop(containerUuid)
	}
}

// stopPodContainerLogSyncs cancels the log syncs of all containers of the given pod.
func stopPodContainerLogSyncs(podUuid types.UUID) {
	containerLogSyncsMu.Lock()
	defer containerLogSyncsMu.Unlock()

	for containerUuid, cls := range containerLogSyncs {
		if cls.podUuid == podUuid {
			cls.stop(containerUuid)
		}
	}
}

// stop cancels the sync of the given container. containerLogSyncsMu must be held.
func (cls *containerLogSync) stop(containerUuid types.UUID) {
	// A running sync stays in the map until run has exited and removed it,
	// so that a new sync of the container gets it as prev and waits for it
	// instead of writing to the same chunks concurrently. A finished sync
	// has already exited and kept itself in the map, so remove it here.
	if cls.finished {
		delete(containerLogSyncs, containerUuid)
	}

	cls.stopped = true
	cls.cancel()
}

// reuseContainerLogSync returns the container's current sync and whether it
// takes care of the container in its current state, in which case its final
// flag is updated under the lock, see run. A stopped sync may still be running
// until it has exited, and a finished sync is only kept until its container
// runs again. If it is not reused, the returned sync, if any, is to be passed
// to the new sync as prev.
func reuseContainerLogSync(containerUuid types.UUID, terminated bool) (*containerLogSync, bool) {
	containerLogSyncsMu.Lock()
	defer containerLogSyncsMu.Unlock()

	s, exists := containerLogSyncs[containerUuid]
	if exists && !s.stopped && (terminated || !s.finished) {
		// A container that runs again after it terminated has more logs to
		// sync. Set under the lock, so that run either sees the change before
		// it finishes or has already finished, see run.
		s.final.Store(terminated)

		return s, true
	}

	return s, false
}

// scheduleContainerLogSync starts a log sync for the given container if it has
// started and has none yet, and stops its sync if it hasn't started. Once the
// container has terminated, its sync reads the remaining logs and then exits.
func scheduleContainerLogSync(
	ctx context.Context, g *errgroup.Group, db *kdatabase.DB,
	clientset *kubernetes.Clientset, logger *logging.Logger,
	pod *schema.Pod, container schema.ContainerCommon,
) {
	terminated := container.State.String == "Terminated"
	// A terminated container still has logs to sync. The Started flag of the
	// container status is not used, as it turns false once the container
	// terminated, which would stop the sync before it has read the last lines.
	started := container.State.String == "Running" || terminated
	if !started {
		stopContainerLogSync(container.Uuid)

		return
	}

	s, syncRunning := reuseContainerLogSync(container.Uuid, terminated)
	if syncRunning {
		return
	}

	containerLog := &schema.ContainerLog{
		ContainerUuid: container.Uuid,
		PodUuid:       container.PodUuid,
		ContainerName: container.Name,
		Namespace:     pod.Namespace,
		PodName:       pod.Name,
		Sealed:        types.MakeBool(false),
	}

	syncCtx, cancel := context.WithCancel(ctx)
	cls := &containerLogSync{
		podUuid:   container.PodUuid,
		chunk:     containerLog,
		clientset: clientset,
		db:        db,
		log: logging.NewLogger(
			logger.With(
				zap.String("namespace", pod.Namespace),
				zap.String("pod", pod.Name),
				zap.String("container", container.Name),
			),
			logger.Interval(),
		),
		cancel: cancel,
		done:   make(chan struct{}),
	}
	cls.final.Store(terminated)

	containerLogSyncsMu.Lock()
	containerLogSyncs[container.Uuid] = cls
	containerLogSyncsMu.Unlock()

	g.Go(func() error {
		defer cancel()

		return cls.run(syncCtx, s)
	})
}

// warmupContainerLogs seals all open log chunks of the current cluster in the
// database, so that they are never appended to again. Each sync continues after
// them on its own, see resume.
func warmupContainerLogs(ctx context.Context, db *kdatabase.DB) error {
	stmt := db.Rebind(sealStmt(db.DriverName()) + fmt.Sprintf(
		` AND "pod_uuid" IN (SELECT "uuid" FROM %q WHERE "cluster_uuid" = ?)`,
		database.TableName(&schema.Pod{}),
	))
	if _, err := db.ExecContext(ctx, stmt, cluster.ClusterUuidFromContext(ctx)); err != nil {
		return database.CantPerformQuery(err, stmt)
	}

	return nil
}
