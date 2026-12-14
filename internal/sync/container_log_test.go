package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/creasty/defaults"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/sync/errgroup"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// nopLogger discards everything that is logged to it.
var nopLogger = logging.NewLogger(zap.NewNop().Sugar(), time.Second)

// newMockDB returns a database whose queries are checked by the returned mock.
func newMockDB(t *testing.T) (*kdatabase.DB, sqlmock.Sqlmock) {
	t.Helper()

	return newMockDBWithDriver(t, database.MySQL)
}

// newMockDBWithDriver is like newMockDB, but for the given database driver.
func newMockDBWithDriver(t *testing.T, driverName string) (*kdatabase.DB, sqlmock.Sqlmock) {
	t.Helper()

	cfg := &database.Config{}
	if err := defaults.Set(cfg); err != nil {
		t.Fatal(err)
	}
	db, err := kdatabase.NewFromConfig(cfg, logging.NewLogger(zap.NewNop().Sugar(), time.Second))
	if err != nil {
		t.Fatal(err)
	}
	conn, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	mocked := sqlx.NewDb(conn, driverName)
	mocked.Mapper = db.Mapper
	_ = db.Close()
	db.DB.DB = mocked

	return db, mock
}

// TestAppendLogsToSealedChunk checks that appending to a sealed chunk, which
// leaves the row unchanged, is reported instead of silently dropping the logs.
func TestAppendLogsToSealedChunk(t *testing.T) {
	tests := []struct {
		driverName string
		upsert     string
	}{
		{database.MySQL, `ON DUPLICATE KEY UPDATE`},
		{database.PostgreSQL, `ON CONFLICT .* WHERE "container_log"."sealed" = 'n'`},
	}

	for _, tt := range tests {
		t.Run(tt.driverName, func(t *testing.T) {
			db, mock := newMockDBWithDriver(t, tt.driverName)

			mock.ExpectBegin()
			mock.ExpectExec(`INSERT INTO "container_log" .* ` + tt.upsert).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectRollback()

			err := appendLogs(context.Background(), db, []schema.ContainerLog{{Logs: "lost\n", Size: 5}})
			if !errors.Is(err, errChunkSealed) {
				t.Errorf("appendLogs() = %v, want %v", err, errChunkSealed)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestAppendLogsToOpenChunk checks that inserting a new chunk and appending to
// an existing open chunk, which MySQL reports as one and two affected rows,
// are committed.
func TestAppendLogsToOpenChunk(t *testing.T) {
	tests := []struct {
		name     string
		affected int64
	}{
		{"insert new chunk", 1},
		{"append to open chunk", 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock := newMockDB(t)

			mock.ExpectBegin()
			mock.ExpectExec(`INSERT INTO "container_log"`).WillReturnResult(sqlmock.NewResult(0, tt.affected))
			mock.ExpectCommit()

			err := appendLogs(context.Background(), db, []schema.ContainerLog{{Logs: "line\n", Size: 5}})
			if err != nil {
				t.Errorf("appendLogs() = %v, want nil", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestAddRotatesAtTimeSlot checks that a line from the next time slot starts a
// new chunk at the start of that slot and completes the previous chunk.
func TestAddRotatesAtTimeSlot(t *testing.T) {
	slot := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	next := slot.Add(maxChunkDuration)

	b := &logBuffer{cls: &containerLogSync{chunk: &schema.ContainerLog{}}}
	b.add(slot.Add(maxChunkDuration-time.Millisecond).Format(time.RFC3339Nano) + " old\n")
	b.add(next.Add(time.Millisecond).Format(time.RFC3339Nano) + " new\n")

	if len(b.dirty) != 1 || !b.dirty[0].ChunkStart.Time().Equal(slot) || b.dirty[0].Logs != "old\n" {
		t.Errorf("dirty chunks = %+v, want one chunk at %v with %q", b.dirty, slot, "old\n")
	}
	if len(b.completed) != 1 || !b.completed[0].Time().Equal(slot) {
		t.Errorf("completed chunks = %v, want [%v]", b.completed, slot)
	}
	if got := b.cls.chunk.ChunkStart.Time(); !got.Equal(next) {
		t.Errorf("current chunk starts at %v, want %v", got, next)
	}
	if got := b.logs.String(); got != "new\n" {
		t.Errorf("current chunk logs = %q, want %q", got, "new\n")
	}
}

// TestAddStartsNewChunkWhenFull checks that a line which doesn't fit into the
// current chunk, or a chunk that is already sealed, starts a new chunk in the
// same time slot at the line's timestamp, but at least one millisecond after
// the current chunk, so that the primary key stays unique.
func TestAddStartsNewChunkWhenFull(t *testing.T) {
	start := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	const msg = "does not fit\n"

	tests := []struct {
		name      string
		size      int
		sealed    bool
		ts        time.Time
		wantStart time.Time
	}{
		{"full, later line", maxChunkSize - 1, false, start.Add(30500 * time.Microsecond), start.Add(30 * time.Millisecond)},
		{"full, same millisecond", maxChunkSize - 1, false, start.Add(500 * time.Microsecond), start.Add(time.Millisecond)},
		{"sealed", 5, true, start.Add(30 * time.Millisecond), start.Add(30 * time.Millisecond)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chunk := &schema.ContainerLog{ChunkStart: types.UnixMilli(start), Size: tt.size, Sealed: types.MakeBool(tt.sealed)}
			b := &logBuffer{cls: &containerLogSync{chunk: chunk}}
			b.add(tt.ts.Format(time.RFC3339Nano) + " " + msg)

			if got := chunk.ChunkStart.Time(); !got.Equal(tt.wantStart) {
				t.Errorf("new chunk starts at %v, want %v", got, tt.wantStart)
			}
			if chunk.Size != len(msg) || chunk.Sealed.Bool {
				t.Errorf("new chunk size = %d, sealed = %v, want %d, false", chunk.Size, chunk.Sealed.Bool, len(msg))
			}

			// Only an open chunk still has to be sealed.
			wantCompleted := 1
			if tt.sealed {
				wantCompleted = 0
			}
			if len(b.completed) != wantCompleted {
				t.Errorf("completed chunks = %v, want %d", b.completed, wantCompleted)
			}
		})
	}
}

// TestAddSkipsWrittenLinesAfterResume checks that a line whose timestamp was
// stored as LastUpdate is not added again after a resume, while a line just one
// nanosecond later still is.
func TestAddSkipsWrittenLinesAfterResume(t *testing.T) {
	const written = "2026-11-11T10:00:00.123456789Z"
	ts, err := time.Parse(time.RFC3339Nano, written)
	if err != nil {
		t.Fatal(err)
	}

	b := &logBuffer{cls: &containerLogSync{chunk: &schema.ContainerLog{LastUpdate: ts.UnixNano()}}}
	b.add(written + " written\n")
	b.add("2026-11-11T10:00:00.12345679Z new\n")

	if got := b.logs.String(); strings.Contains(got, "written") || !strings.Contains(got, "new") {
		t.Errorf("buffered logs = %q, want only the new line", got)
	}
}

// TestAddKeepsLinesWithSameTimestamp checks that a line with the same timestamp
// as the line before it is kept once the written lines have been skipped.
func TestAddKeepsLinesWithSameTimestamp(t *testing.T) {
	const written = "2026-11-11T10:00:00.123456789Z"
	ts, err := time.Parse(time.RFC3339Nano, written)
	if err != nil {
		t.Fatal(err)
	}

	b := &logBuffer{cls: &containerLogSync{chunk: &schema.ContainerLog{LastUpdate: ts.UnixNano()}}}
	b.add(written + " written\n")
	b.add("2026-11-11T10:00:00.2Z a\n")
	b.add("2026-11-11T10:00:00.2Z b\n")

	if got, want := b.logs.String(), "a\nb\n"; got != want {
		t.Errorf("buffered logs = %q, want %q", got, want)
	}
}

// TestAddTerminatesLastLine checks that a line without a trailing newline, such
// as the last line of a stream, gets one, so that it doesn't merge with the next
// line, and that the newline still fits into the chunk.
func TestAddTerminatesLastLine(t *testing.T) {
	long := strings.Repeat("x", maxChunkSize)

	tests := []struct {
		name string
		msg  string
		want string
	}{
		{"short", "last", "last\n"},
		{"oversized", long, long[:maxChunkSize-1] + "\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &logBuffer{cls: &containerLogSync{chunk: &schema.ContainerLog{}}}
			b.add("2026-11-11T10:00:00.1Z " + tt.msg)

			if got := b.logs.String(); got != tt.want {
				t.Errorf("buffered logs = %.20q... (%d bytes), want %.20q... (%d bytes)", got, len(got), tt.want, len(tt.want))
			}
		})
	}
}

// TestAddCountsAddedNewline checks that the newline added to a line without one
// counts towards the chunk size, so that the line starts a new chunk if it
// would only fit without it.
func TestAddCountsAddedNewline(t *testing.T) {
	const msg = "last"
	start := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	chunk := &schema.ContainerLog{ChunkStart: types.UnixMilli(start), Size: maxChunkSize - len(msg)}
	b := &logBuffer{cls: &containerLogSync{chunk: chunk}}
	b.add(start.Add(time.Second).Format(time.RFC3339Nano) + " " + msg)

	if len(b.completed) != 1 || chunk.Size != len(msg)+1 {
		t.Errorf("completed chunks = %v, size = %d, want 1 chunk, %d", b.completed, chunk.Size, len(msg)+1)
	}
}

// TestAddKeepsLastUpdateAtNewestLine checks that a line older than the one
// before it is kept, but doesn't move LastUpdate back, as a resume would then
// add the newer lines again.
func TestAddKeepsLastUpdateAtNewestLine(t *testing.T) {
	newest, err := time.Parse(time.RFC3339Nano, "2026-11-11T10:00:06Z")
	if err != nil {
		t.Fatal(err)
	}

	b := &logBuffer{cls: &containerLogSync{chunk: &schema.ContainerLog{}}}
	b.add("2026-11-11T10:00:05Z a\n")
	b.add("2026-11-11T10:00:06Z b\n")
	b.add("2026-11-11T10:00:03Z c\n")

	if got, want := b.logs.String(), "a\nb\nc\n"; got != want {
		t.Errorf("buffered logs = %q, want %q", got, want)
	}
	if got, want := b.cls.chunk.LastUpdate, newest.UnixNano(); got != want {
		t.Errorf("LastUpdate = %d, want %d", got, want)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// readNotifier closes reached once it is read beyond the first after bytes.
type readNotifier struct {
	io.ReadCloser
	after   int
	read    int
	reached chan struct{}
}

func (r *readNotifier) Read(p []byte) (int, error) {
	if r.read >= r.after && r.reached != nil {
		close(r.reached)
		r.reached = nil
	}

	n, err := r.ReadCloser.Read(p)
	r.read += n

	return n, err
}

// TestSyncContainerLogsWritesOnStop checks that the lines read since the last
// write are written once the sync is stopped, as they can't be read again once
// the pod is deleted.
func TestSyncContainerLogsWritesOnStop(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "container_log"`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "last words\n", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	line := time.Now().Format(time.RFC3339Nano) + " last words\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, line)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	// The lines are read one after the other and handed over to the sync
	// unbuffered. So once the stream is read beyond the line, the sync has
	// received it.
	received := make(chan struct{})
	clientset, err := kubernetes.NewForConfig(&rest.Config{
		Host: srv.URL,
		WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
			return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				resp, err := rt.RoundTrip(req)
				if err == nil {
					resp.Body = &readNotifier{ReadCloser: resp.Body, after: len(line), reached: received}
				}

				return resp, err
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	cls := &containerLogSync{
		chunk:     &schema.ContainerLog{Namespace: "default", PodName: "pod", ContainerName: "app"},
		clientset: clientset,
		db:        db,
		log:       nopLogger,
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-received
		cancel()
	}()

	if err := cls.followContainerLogs(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("followContainerLogs() = %v, want %v", err, context.Canceled)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestResumeStartsEmptyChunk checks that resume continues in an empty, open
// chunk right after the last one, so that the next line of the same time slot
// is added to it instead of starting yet another chunk.
func TestResumeStartsEmptyChunk(t *testing.T) {
	db, mock := newMockDB(t)
	slot := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	mock.ExpectExec(`UPDATE "container_log" SET`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT "chunk_start", "last_update"`).WillReturnRows(
		sqlmock.NewRows([]string{"chunk_start", "last_update"}).AddRow(slot.UnixMilli(), slot.Add(time.Second).UnixNano()))

	// State of a full chunk that was sealed by the last write.
	chunk := &schema.ContainerLog{ChunkStart: types.UnixMilli(slot), Size: maxChunkSize - 1, Sealed: types.MakeBool(true)}
	cls := &containerLogSync{chunk: chunk, db: db}
	if err := cls.resume(context.Background()); err != nil {
		t.Fatal(err)
	}

	b := &logBuffer{cls: cls}
	b.add(slot.Add(2*time.Second).Format(time.RFC3339Nano) + " next\n")

	if want := slot.Add(time.Millisecond); !chunk.ChunkStart.Time().Equal(want) {
		t.Errorf("chunk starts at %v, want %v", chunk.ChunkStart.Time(), want)
	}
	if len(b.completed) != 0 {
		t.Errorf("completed chunks = %v, want none", b.completed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestWriteRestoresChunkOnError checks that a failed write restores the chunk
// to the state of the last write, so that the next sync reads the lines again.
func TestWriteRestoresChunkOnError(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "container_log"`).WillReturnError(errors.New("connection lost"))
	mock.ExpectRollback()

	now := time.Now()
	before := schema.ContainerLog{ChunkStart: types.UnixMilli(now.Truncate(maxChunkDuration)), Size: 5, LastUpdate: now.Add(-time.Second).UnixNano()}
	chunk := before
	b := &logBuffer{cls: &containerLogSync{chunk: &chunk, db: db}, before: before}
	b.add(now.Format(time.RFC3339Nano) + " lost\n")

	if err := b.write(context.Background()); err == nil {
		t.Fatal("write() = nil, want error")
	}
	if chunk != before {
		t.Errorf("chunk = %+v, want %+v", chunk, before)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestWriteSealsChunkAfterSlot checks that a write seals the current chunk once
// its time slot is over and marks it as sealed, so that the next line starts a
// new chunk.
func TestWriteSealsChunkAfterSlot(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "container_log"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectExec(`UPDATE "container_log" SET .* "chunk_start" IN \(\?\)`).WillReturnResult(sqlmock.NewResult(0, 1))

	ts := time.Now().Add(-maxChunkDuration)
	chunk := &schema.ContainerLog{}
	b := &logBuffer{cls: &containerLogSync{chunk: chunk, db: db}}
	b.add(ts.Format(time.RFC3339Nano) + " line\n")

	if err := b.write(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !chunk.IsSealed() {
		t.Error("chunk is not marked as sealed")
	}
	if b.before != *chunk {
		t.Errorf("before = %+v, want %+v", b.before, *chunk)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// newTestLogSync registers a log sync for the given container, which is
// removed once the test is done.
func newTestLogSync(t *testing.T, containerUuid types.UUID, finished bool) (*containerLogSync, context.Context) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	cls := &containerLogSync{
		chunk:    &schema.ContainerLog{ContainerUuid: containerUuid},
		cancel:   cancel,
		done:     make(chan struct{}),
		finished: finished,
	}
	if finished {
		close(cls.done)
	}

	containerLogSyncsMu.Lock()
	containerLogSyncs[containerUuid] = cls
	containerLogSyncsMu.Unlock()

	t.Cleanup(func() {
		containerLogSyncsMu.Lock()
		delete(containerLogSyncs, containerUuid)
		containerLogSyncsMu.Unlock()
	})

	return cls, ctx
}

// TestStopContainerLogSync checks that a stopped sync is canceled, and that a
// running sync stays registered until it has exited, while a finished sync is
// removed right away.
func TestStopContainerLogSync(t *testing.T) {
	for _, finished := range []bool{false, true} {
		t.Run(fmt.Sprintf("finished=%v", finished), func(t *testing.T) {
			containerUuid := types.UUID{UUID: [16]byte{1}}
			cls, ctx := newTestLogSync(t, containerUuid, finished)

			stopContainerLogSync(containerUuid)

			if ctx.Err() == nil {
				t.Error("sync is not canceled")
			}
			containerLogSyncsMu.Lock()
			_, registered := containerLogSyncs[containerUuid]
			stopped := cls.stopped
			containerLogSyncsMu.Unlock()
			if !stopped {
				t.Error("sync is not marked as stopped")
			}
			if registered == finished {
				t.Errorf("sync registered = %v, want %v", registered, !finished)
			}
		})
	}
}

// TestStopPodContainerLogSyncs checks that deleting a pod stops the running and
// finished syncs of its containers, but not those of other pods.
func TestStopPodContainerLogSyncs(t *testing.T) {
	pod := types.UUID{UUID: [16]byte{1}}
	running, runningCtx := newTestLogSync(t, types.UUID{UUID: [16]byte{2}}, false)
	running.podUuid = pod
	finished, _ := newTestLogSync(t, types.UUID{UUID: [16]byte{3}}, true)
	finished.podUuid = pod
	other, otherCtx := newTestLogSync(t, types.UUID{UUID: [16]byte{4}}, false)
	other.podUuid = types.UUID{UUID: [16]byte{5}}

	stopPodContainerLogSyncs(pod)

	containerLogSyncsMu.Lock()
	defer containerLogSyncsMu.Unlock()
	if !running.stopped || runningCtx.Err() == nil {
		t.Error("running sync of the pod is not stopped")
	}
	if _, ok := containerLogSyncs[finished.chunk.ContainerUuid]; !finished.stopped || ok {
		t.Error("finished sync of the pod is not stopped and removed")
	}
	if other.stopped || otherCtx.Err() != nil {
		t.Error("sync of another pod is stopped")
	}
}

// TestScheduleContainerLogSync checks how a pod upsert changes the running or
// finished sync of a container, without starting a new one.
func TestScheduleContainerLogSync(t *testing.T) {
	tests := []struct {
		name        string
		finished    bool
		state       string
		wantFinal   bool
		wantStopped bool
	}{
		{"running container keeps running sync", false, "Running", false, false},
		{"terminated container finalizes running sync", false, "Terminated", true, false},
		{"terminated container keeps finished sync", true, "Terminated", true, false},
		{"waiting container stops running sync", false, "Waiting", false, true},
		{"waiting container stops finished sync", true, "Waiting", false, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			container := schema.ContainerCommon{Uuid: types.UUID{UUID: [16]byte{1}}, Name: "app"}
			container.State = types.MakeString(tt.state)
			cls, ctx := newTestLogSync(t, container.Uuid, tt.finished)

			g := &errgroup.Group{}
			scheduleContainerLogSync(context.Background(), g, nil, nil, nopLogger, &schema.Pod{}, container)
			if err := g.Wait(); err != nil {
				t.Fatal(err)
			}

			containerLogSyncsMu.Lock()
			current := containerLogSyncs[container.Uuid]
			stopped := cls.stopped
			containerLogSyncsMu.Unlock()
			if current != nil && current != cls {
				t.Error("a new sync was started")
			}
			if got := cls.final.Load(); got != tt.wantFinal {
				t.Errorf("final = %v, want %v", got, tt.wantFinal)
			}
			if stopped != tt.wantStopped || (ctx.Err() != nil) != tt.wantStopped {
				t.Errorf("stopped = %v, canceled = %v, want %v", stopped, ctx.Err() != nil, tt.wantStopped)
			}
		})
	}
}

// TestScheduleContainerLogSyncRunsAgain checks that a container that runs again
// before its sync has exited after it terminated keeps the sync running.
func TestScheduleContainerLogSyncRunsAgain(t *testing.T) {
	container := schema.ContainerCommon{Uuid: types.UUID{UUID: [16]byte{1}}, Name: "app"}
	container.State = types.MakeString("Running")
	cls, _ := newTestLogSync(t, container.Uuid, false)
	cls.final.Store(true)

	scheduleContainerLogSync(context.Background(), &errgroup.Group{}, nil, nil, nopLogger, &schema.Pod{}, container)

	if cls.final.Load() {
		t.Error("final is still set")
	}
}

// TestScheduleContainerLogSyncRestart checks that a running container gets a
// new sync once its previous sync has finished, and that the new sync removes
// itself once it has exited without finishing.
func TestScheduleContainerLogSyncRestart(t *testing.T) {
	db, _ := newMockDB(t)
	container := schema.ContainerCommon{Uuid: types.UUID{UUID: [16]byte{1}}, Name: "app"}
	container.State = types.MakeString("Running")
	prev, _ := newTestLogSync(t, container.Uuid, true)

	// The new sync exits right away, as its context is canceled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g := &errgroup.Group{}
	scheduleContainerLogSync(ctx, g, db, nil, nopLogger, &schema.Pod{}, container)

	containerLogSyncsMu.Lock()
	current := containerLogSyncs[container.Uuid]
	containerLogSyncsMu.Unlock()
	if current == nil || current == prev {
		t.Fatal("no new sync was started")
	}

	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	<-current.done
	containerLogSyncsMu.Lock()
	_, registered := containerLogSyncs[container.Uuid]
	containerLogSyncsMu.Unlock()
	if registered {
		t.Error("sync is still registered after it has exited")
	}
}

// TestScheduleContainerLogSyncWaitsForEarlierSyncs checks that a sync which is
// stopped while it waits for its previous sync still waits for it, so that a
// later sync doesn't start before every earlier sync has exited.
func TestScheduleContainerLogSyncWaitsForEarlierSyncs(t *testing.T) {
	db, _ := newMockDB(t)
	container := schema.ContainerCommon{Uuid: types.UUID{UUID: [16]byte{1}}, Name: "app"}
	container.State = types.MakeString("Running")
	first, _ := newTestLogSync(t, container.Uuid, false)
	stopContainerLogSync(container.Uuid)

	// The second sync waits for the first one and is stopped meanwhile.
	g := &errgroup.Group{}
	scheduleContainerLogSync(context.Background(), g, db, nil, nopLogger, &schema.Pod{}, container)
	stopContainerLogSync(container.Uuid)

	// The third sync would exit right away, as its context is canceled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scheduleContainerLogSync(ctx, g, db, nil, nopLogger, &schema.Pod{}, container)

	containerLogSyncsMu.Lock()
	third := containerLogSyncs[container.Uuid]
	containerLogSyncsMu.Unlock()
	if third == nil {
		t.Fatal("third sync has exited before the first one")
	}

	select {
	case <-third.done:
		t.Fatal("third sync has exited before the first one")
	case <-time.After(100 * time.Millisecond):
	}

	close(first.done)
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	<-third.done
}

// errReader returns its data and then err instead of io.EOF.
type errReader struct {
	data string
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]

	return n, nil
}

// TestReadLines checks that readLines sends every line including an
// unterminated last one, and reports read errors other than io.EOF.
func TestReadLines(t *testing.T) {
	readErr := errors.New("connection reset")

	tests := []struct {
		name    string
		err     error
		wantErr error
	}{
		{"EOF", io.EOF, nil},
		{"read error", readErr, readErr},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, errs := readLines(context.Background(), &errReader{data: "a\nb\nc", err: tt.err})

			var got []string
			for line := range lines {
				got = append(got, line)
			}
			if want := []string{"a\n", "b\n", "c"}; !slices.Equal(got, want) {
				t.Errorf("lines = %q, want %q", got, want)
			}

			var err error
			select {
			case err = <-errs:
			default:
			}
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// TestReadLinesCutsLongLines checks that readLines keeps at most maxChunkSize
// bytes of a line, cut on a rune boundary, and continues with the next line.
func TestReadLinesCutsLongLines(t *testing.T) {
	// The € (3 bytes) starts 1 byte before the cut, so it must be dropped.
	long := strings.Repeat("a", maxChunkSize-1) + "€" + strings.Repeat("b", 3*maxChunkSize) + "\n"
	lines, _ := readLines(context.Background(), strings.NewReader(long+"next\n"))

	var got []string
	for line := range lines {
		got = append(got, line)
	}

	lens := func(s []string) []int {
		var n []int
		for _, v := range s {
			n = append(n, len(v))
		}

		return n
	}

	if want := []string{strings.Repeat("a", maxChunkSize-1), "next\n"}; !slices.Equal(got, want) {
		t.Errorf("got %d lines with lengths %d, want lengths %d", len(got), lens(got), lens(want))
	}
}

func TestTruncateLine(t *testing.T) {
	tests := []struct {
		name string
		line string
		n    int
		want string
	}{
		{"ascii", "abcdef", 3, "abc"},
		{"cut at rune start", "ab€cd", 2, "ab"},
		{"cut inside rune", "ab€cd", 3, "ab"},
		{"cut at rune end", "ab€cd", 5, "ab€"},
		{"keeps invalid bytes before cut", "a\xffb€c", 4, "a\xffb"},
		{"backs off at most UTFMax-1 bytes", "a\x80\x80\x80\x80\x80b", 5, "a\x80"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := truncateLine(tt.line, tt.n); got != tt.want {
				t.Errorf("truncateLine(%q, %d) = %q, want %q", tt.line, tt.n, got, tt.want)
			}
		})
	}
}

// TestSyncContainerLogsForbidden checks that a namespace is warned about only
// the first time its container logs are denied.
func TestSyncContainerLogsForbidden(t *testing.T) {
	// The status codes the server responds with per pod. It serves an empty log
	// for all others, which makes syncContainerLogs return before it writes to
	// the database, so that none is needed.
	status := map[string]int{"denied": http.StatusForbidden, "failed": http.StatusBadRequest}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The path ends in /pods/<name>/log.
		if code, ok := status[path.Base(path.Dir(r.URL.Path))]; ok {
			http.Error(w, http.StatusText(code), code)
		}
	}))
	defer server.Close()

	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}

	core, logs := observer.New(zap.DebugLevel)
	log := logging.NewLogger(zap.New(core).Sugar(), time.Second)

	const namespace = "forbidden-logs"

	// forbiddenLogNamespaces is shared, so forget what this test denied for
	// later runs.
	t.Cleanup(func() { forbiddenLogNamespaces.Delete(namespace) })

	// syncLogs syncs the logs of pod and checks how many warnings there are so
	// far.
	syncLogs := func(pod string, warned int) {
		t.Helper()

		cls := &containerLogSync{
			chunk:     &schema.ContainerLog{Namespace: namespace, PodName: pod},
			clientset: clientset,
			log:       log,
		}
		if err := cls.followContainerLogs(t.Context()); (err != nil) != (status[pod] != 0) {
			t.Fatalf("followContainerLogs(%s) = %v", pod, err)
		}

		if got := logs.FilterMessage("Cannot get container logs. Skipping until permitted").Len(); got != warned {
			t.Fatalf("warned %d times, want %d", got, warned)
		}
	}

	syncLogs("denied", 1)
	syncLogs("permitted", 1)
	syncLogs("denied", 1)

	// Other errors are not about permissions.
	syncLogs("failed", 1)
}
