package sync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/creasty/defaults"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// TestAppendLogsToSealedChunk checks that appending to a sealed chunk, which
// leaves the row unchanged, is reported instead of silently dropping the logs.
func TestAppendLogsToSealedChunk(t *testing.T) {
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
	defer func() { _ = conn.Close() }()
	mocked := sqlx.NewDb(conn, database.MySQL)
	mocked.Mapper = db.Mapper
	_ = db.Close()
	db.DB.DB = mocked

	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "container_log"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()

	err = appendLogs(context.Background(), db, []schema.ContainerLog{{Logs: "lost\n", Size: 5}})
	if !errors.Is(err, errChunkSealed) {
		t.Errorf("appendLogs() = %v, want %v", err, errChunkSealed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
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
		if err := cls.syncContainerLogs(t.Context(), false); (err != nil) != (status[pod] != 0) {
			t.Fatalf("syncContainerLogs(%s) = %v", pod, err)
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
