package schema

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/creasty/defaults"
	"github.com/google/uuid"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"
)

// TestEndpointSliceReplacesEndpoints checks that the endpoints of a slice are
// replaced, so removed ones are deleted, also when none are left.
func TestEndpointSliceReplacesEndpoints(t *testing.T) {
	for _, left := range []int{2, 0} {
		t.Run(fmt.Sprintf("%d left", left), func(t *testing.T) {
			db, mock := newReplaceTestDB(t)

			slice := &EndpointSlice{Uuid: newUUID()}
			for range left {
				slice.Endpoints = append(slice.Endpoints, Endpoint{Uuid: newUUID(), EndpointSliceUuid: slice.Uuid})
			}

			expectUpsert(mock, "endpoint_slice", 1)
			expectReplace(mock, slice.Uuid, "endpoint", "endpoint_slice_uuid", left)
			expectReplace(mock, slice.Uuid, "endpoint_target_ref", "endpoint_slice_uuid", 0)
			expectReplace(mock, slice.Uuid, "label", "resource_uuid", 0)

			upsertCascading(t, db, mock, slice)
		})
	}
}

// TestIngressReplacesRulesAndBackends checks that the rules and backends of an
// ingress are replaced, so removed ones are deleted, also when none are left.
func TestIngressReplacesRulesAndBackends(t *testing.T) {
	for _, left := range []int{1, 0} {
		t.Run(fmt.Sprintf("%d left", left), func(t *testing.T) {
			db, mock := newReplaceTestDB(t)

			ingress := &Ingress{Uuid: newUUID()}
			for range left {
				rule := IngressRule{Uuid: newUUID(), IngressUuid: ingress.Uuid}
				ingress.IngressRule = append(ingress.IngressRule, rule)
				ingress.IngressBackendService = append(ingress.IngressBackendService, IngressBackendService{
					ServiceUuid: newUUID(), IngressUuid: ingress.Uuid, IngressRuleUuid: rule.Uuid,
				})
				ingress.IngressBackendResource = append(ingress.IngressBackendResource, IngressBackendResource{
					ResourceUuid: newUUID(), IngressUuid: ingress.Uuid, IngressRuleUuid: rule.Uuid,
				})
			}

			expectUpsert(mock, "ingress", 1)
			expectReplace(mock, ingress.Uuid, "ingress_rule", "ingress_uuid", left)
			expectReplace(mock, ingress.Uuid, "ingress_backend_service", "ingress_uuid", left)
			expectReplace(mock, ingress.Uuid, "ingress_backend_resource", "ingress_uuid", left)
			expectReplace(mock, ingress.Uuid, "ingress_tls", "ingress_uuid", 0)
			expectReplace(mock, ingress.Uuid, "label", "resource_uuid", 0)
			expectReplace(mock, ingress.Uuid, "annotation", "resource_uuid", 0)

			upsertCascading(t, db, mock, ingress)
		})
	}
}

// TestIngressReplacesTlsOncePerKey checks that an ingress with several TLS
// hosts upserts a single row for them. The table has one row per ingress, and
// PostgreSQL rejects an upsert that names the same row twice.
func TestIngressReplacesTlsOncePerKey(t *testing.T) {
	db, mock := newReplaceTestDB(t)

	ingress := &Ingress{Uuid: newUUID()}
	for _, host := range []string{"a.example.com", "b.example.com"} {
		ingress.IngressTls = append(ingress.IngressTls, IngressTls{IngressUuid: ingress.Uuid, TlsHost: host})
	}

	expectUpsert(mock, "ingress", 1)
	expectReplace(mock, ingress.Uuid, "ingress_tls", "ingress_uuid", 1)
	expectReplace(mock, ingress.Uuid, "ingress_rule", "ingress_uuid", 0)
	expectReplace(mock, ingress.Uuid, "ingress_backend_service", "ingress_uuid", 0)
	expectReplace(mock, ingress.Uuid, "ingress_backend_resource", "ingress_uuid", 0)
	expectReplace(mock, ingress.Uuid, "label", "resource_uuid", 0)
	expectReplace(mock, ingress.Uuid, "annotation", "resource_uuid", 0)

	upsertCascading(t, db, mock, ingress)
}

// TestPodReplacesPvcsWithSimilarNames checks that two PVC rows of a pod are
// both written, even if their volume and claim names read the same when joined.
func TestPodReplacesPvcsWithSimilarNames(t *testing.T) {
	db, mock := newReplaceTestDB(t)

	pod := &Pod{}
	pod.Uuid = newUUID()
	pod.Pvcs = []PodPvc{
		{PodUuid: pod.Uuid, VolumeName: "app", ClaimName: "logsdata"},
		{PodUuid: pod.Uuid, VolumeName: "applogs", ClaimName: "data"},
	}

	expectUpsert(mock, "pod", 1)
	expectReplace(mock, pod.Uuid, "pod_pvc", "pod_uuid", 2)
	expectReplace(mock, pod.Uuid, "pod_condition", "pod_uuid", 0)
	expectReplace(mock, pod.Uuid, "pod_owner", "pod_uuid", 0)
	expectReplace(mock, pod.Uuid, "pod_volume", "pod_uuid", 0)
	expectReplace(mock, pod.Uuid, "label", "resource_uuid", 0)
	expectReplace(mock, pod.Uuid, "annotation", "resource_uuid", 0)

	upsertCascading(t, db, mock, pod)
}

// newReplaceTestDB returns a MySQL DB mocked by the returned sqlmock, which
// expects statements in any order. It lives here, as kdatabase's own test
// helpers can't import the schema types.
func newReplaceTestDB(t *testing.T) (*kdatabase.DB, sqlmock.Sqlmock) {
	t.Helper()

	conn, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	mock.MatchExpectationsInOrder(false)

	cfg := &database.Config{}
	if err := defaults.Set(cfg); err != nil {
		t.Fatal(err)
	}

	db, err := kdatabase.NewFromConfig(cfg, logging.NewLogger(zap.NewNop().Sugar(), time.Second))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}

		_ = conn.Close()
	})

	// NewFromConfig does not connect yet, so its connection pool can simply be
	// replaced.
	mocked := sqlx.NewDb(conn, database.MySQL)
	mocked.Mapper = db.Mapper
	_ = db.Close()
	db.DB.DB = mocked

	return db, mock
}

// expectUpsert expects an upsert of rows rows into table.
func expectUpsert(mock sqlmock.Sqlmock, table string, rows int) {
	mock.ExpectExec(upsertPattern(table, rows)).WillReturnResult(sqlmock.NewResult(0, int64(rows)))
}

// expectReplace expects the replacement of parent's rows in table: the delete
// by foreign key, then an upsert of the rows left, if any, in one transaction.
func expectReplace(mock sqlmock.Sqlmock, parent types.UUID, table, fk string, rows int) {
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(fmt.Sprintf(`DELETE FROM %q WHERE %q IN (?)`, table, fk))).
		WithArgs(parent.UUID[:]).
		WillReturnResult(sqlmock.NewResult(0, 2))
	if rows > 0 {
		expectUpsert(mock, table, rows)
	}
	mock.ExpectCommit()
}

// upsertPattern matches an upsert of exactly rows rows into table.
func upsertPattern(table string, rows int) string {
	values := strings.TrimSuffix(strings.Repeat(`\([^)]*\), ?`, rows), `, ?`)

	return `^` + regexp.QuoteMeta(fmt.Sprintf(`INSERT INTO %q (`, table)) + `[^)]*\) VALUES ` + values + ` ON DUPLICATE KEY UPDATE `
}

// upsertCascading streams entity through UpsertStreamedCascading and stops it
// once all expected statements ran. The stream stays open until then, as in
// the daemon: a closed stream fails relations that got no rows, such as
// favorites.
func upsertCascading(t *testing.T, db *kdatabase.DB, mock sqlmock.Sqlmock, entity database.Entity) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	entities := make(chan database.Entity, 1)
	entities <- entity

	done := make(chan error, 1)
	go func() { done <- db.UpsertStreamedCascading(ctx, entities) }()

	for mock.ExpectationsWereMet() != nil && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func newUUID() types.UUID {
	return types.MakeUUID(uuid.New())
}
