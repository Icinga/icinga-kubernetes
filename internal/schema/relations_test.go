package schema

import (
	"embed"
	"maps"
	"regexp"
	"testing"

	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	k8schema "github.com/icinga/icinga-kubernetes/schema"
)

// TestRelationsForeignKeys checks for every kind that its labels, annotations,
// favorites and selectors are deleted through the column that references the
// kind. The cascade tests in kdatabase only use test entities, so a kind that
// loses such a foreign key would go unnoticed there.
func TestRelationsForeignKeys(t *testing.T) {
	resource := map[string]string{"label": "resource_uuid", "annotation": "resource_uuid"}
	// Favorites are written by Icinga for Kubernetes Web, so nothing but these
	// delete-only relations removes them along with their kind.
	favorable := map[string]string{"label": "resource_uuid", "annotation": "resource_uuid", "favorite": "resource_uuid"}

	// Keep this list in sync with the kinds synchronized in
	// cmd/icinga-kubernetes/main.go, as new kinds are not covered otherwise.
	tests := map[string]struct {
		entity kdatabase.HasRelations
		// Foreign keys by the table of the related entities.
		fks map[string]string
	}{
		"ConfigMap":  {&ConfigMap{}, resource},
		"CronJob":    {&CronJob{}, favorable},
		"DaemonSet":  {&DaemonSet{}, favorable},
		"Deployment": {&Deployment{}, favorable},
		// Endpoint slices store no annotations.
		"EndpointSlice":    {&EndpointSlice{}, map[string]string{"label": "resource_uuid"}},
		"Ingress":          {&Ingress{}, favorable},
		"Job":              {&Job{}, favorable},
		"Namespace":        {&Namespace{}, favorable},
		"Node":             {&Node{}, favorable},
		"PersistentVolume": {&PersistentVolume{}, favorable},
		"Pod":              {&Pod{}, favorable},
		"Pvc":              {&Pvc{}, favorable},
		"ReplicaSet":       {&ReplicaSet{}, favorable},
		"Secret":           {&Secret{}, resource},
		"Service": {&Service{}, map[string]string{
			"label":            "resource_uuid",
			"annotation":       "resource_uuid",
			"favorite":         "resource_uuid",
			"service_selector": "service_uuid",
		}},
		"StatefulSet": {&StatefulSet{}, favorable},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// DeleteStreamedCascading calls Relations on zero values as well.
			relations := make(map[string]kdatabase.Relation)
			for _, r := range tt.entity.Relations() {
				relations[r.TableName()] = r
			}

			for table, fk := range tt.fks {
				r, ok := relations[table]
				if !ok {
					t.Errorf("%s: no relation", table)

					continue
				}

				if got := r.ForeignKey(); got != fk {
					t.Errorf("%s: got foreign key %q, want %q", table, got, fk)
				}

				if !r.CascadeDelete() {
					t.Errorf("%s: not deleted by cascade", table)
				}
			}
		})
	}
}

// replaced pins, per kind, the relations that are replaced on upsert, by the
// table of the relation and its foreign key. Shared, metric and service_pod
// tables must not be replaced this way.
//
// Keep it in sync with the kinds synced in cmd/icinga-kubernetes/main.go.
var replaced = map[string]struct {
	entity kdatabase.HasRelations
	rows   map[string]string
}{
	"ConfigMap": {&ConfigMap{}, resourceRows},
	"CronJob":   {&CronJob{}, resourceRows},
	"DaemonSet": {&DaemonSet{}, withResourceRows(map[string]string{
		"daemon_set_condition": "daemon_set_uuid",
		"daemon_set_owner":     "daemon_set_uuid",
	})},
	"Deployment": {&Deployment{}, withResourceRows(map[string]string{
		"deployment_condition": "deployment_uuid",
		"deployment_owner":     "deployment_uuid",
	})},
	"EndpointSlice": {&EndpointSlice{}, map[string]string{
		"endpoint":            "endpoint_slice_uuid",
		"endpoint_target_ref": "endpoint_slice_uuid",
		"label":               "resource_uuid",
	}},
	"Ingress": {&Ingress{}, withResourceRows(map[string]string{
		"ingress_tls":              "ingress_uuid",
		"ingress_backend_service":  "ingress_uuid",
		"ingress_backend_resource": "ingress_uuid",
		"ingress_rule":             "ingress_uuid",
	})},
	"Job": {&Job{}, withResourceRows(map[string]string{
		"job_condition": "job_uuid",
		"job_owner":     "job_uuid",
	})},
	"Namespace": {&Namespace{}, withResourceRows(map[string]string{"namespace_condition": "namespace_uuid"})},
	"Node": {&Node{}, withResourceRows(map[string]string{
		"node_condition": "node_uuid",
		"node_volume":    "node_uuid",
	})},
	"PersistentVolume": {&PersistentVolume{}, withResourceRows(map[string]string{
		"persistent_volume_claim_ref": "persistent_volume_uuid",
	})},
	"Pod": {&Pod{}, withResourceRows(map[string]string{
		"pod_condition": "pod_uuid",
		"pod_owner":     "pod_uuid",
		"pod_pvc":       "pod_uuid",
		"pod_volume":    "pod_uuid",
	})},
	"Pvc": {&Pvc{}, withResourceRows(map[string]string{"pvc_condition": "pvc_uuid"})},
	"ReplicaSet": {&ReplicaSet{}, withResourceRows(map[string]string{
		"replica_set_condition": "replica_set_uuid",
		"replica_set_owner":     "replica_set_uuid",
	})},
	"Secret": {&Secret{}, resourceRows},
	"Service": {&Service{}, withResourceRows(map[string]string{
		"service_condition": "service_uuid",
		"service_port":      "service_uuid",
		"service_selector":  "service_uuid",
	})},
	"StatefulSet": {&StatefulSet{}, withResourceRows(map[string]string{
		"stateful_set_condition": "stateful_set_uuid",
		"stateful_set_owner":     "stateful_set_uuid",
	})},
}

// resourceRows are the replaced labels and annotations that most kinds have.
var resourceRows = map[string]string{"label": "resource_uuid", "annotation": "resource_uuid"}

// withResourceRows returns m plus resourceRows.
func withResourceRows(m map[string]string) map[string]string {
	out := maps.Clone(m)
	maps.Copy(out, resourceRows)

	return out
}

func TestRelationsReplaceOnUpsert(t *testing.T) {
	for name, tt := range replaced {
		t.Run(name, func(t *testing.T) {
			got := make(map[string]string)
			for _, r := range tt.entity.Relations() {
				if r.ReplaceOnUpsert() {
					got[r.TableName()] = r.ForeignKey()
				}
			}

			if !maps.Equal(got, tt.rows) {
				t.Errorf("got replaced relations %v, want %v", got, tt.rows)
			}
		})
	}
}

// leadingInTables returns the columns that lead a key declared inside a table,
// by table. tables matches each CREATE TABLE as name and body, and keys matches
// the keys in a body as the column that leads them.
func leadingInTables(ddl string, tables, keys *regexp.Regexp) map[string]map[string]bool {
	found := tables.FindAllStringSubmatch(ddl, -1)

	leading := make(map[string]map[string]bool, len(found))
	for _, table := range found {
		leading[table[1]] = map[string]bool{}
		for _, key := range keys.FindAllStringSubmatch(table[2], -1) {
			leading[table[1]][key[1]] = true
		}
	}

	return leading
}

// TestForeignKeysAreIndexed checks that every foreign key that a replacement
// deletes by starts an index, so it does not scan a whole table. It checks the
// schema of each supported database.
func TestForeignKeysAreIndexed(t *testing.T) {
	// leadingMySQL returns the columns that lead an index, by table. MySQL
	// declares its indexes inside the table.
	leadingMySQL := func(ddl string) map[string]map[string]bool {
		return leadingInTables(ddl,
			regexp.MustCompile(`(?ms)^CREATE TABLE (\w+) \((.*?)^\) ENGINE`),
			regexp.MustCompile(`(?m)^\s*(?:PRIMARY KEY|(?:UNIQUE )?(?:INDEX|KEY) \w+) \((\w+)`))
	}

	// leadingPgsql does the same for PostgreSQL, which declares only the primary
	// key inside the table and every other index in a CREATE INDEX statement.
	leadingPgsql := func(ddl string) map[string]map[string]bool {
		leading := leadingInTables(ddl,
			regexp.MustCompile(`(?ms)^CREATE TABLE (\w+) \((.*?)^\);`),
			regexp.MustCompile(`(?m)^\s*CONSTRAINT \w+ PRIMARY KEY \((\w+)`))

		indexes := regexp.MustCompile(`(?m)^CREATE (?:UNIQUE )?INDEX \w+ ON (\w+) \((\w+)`)
		for _, index := range indexes.FindAllStringSubmatch(ddl, -1) {
			if _, ok := leading[index[1]]; ok {
				leading[index[1]][index[2]] = true
			}
		}

		return leading
	}

	schemas := map[string]struct {
		dir     embed.FS
		file    string
		leading func(ddl string) map[string]map[string]bool
	}{
		"MySQL":      {k8schema.MySQLSchemaDir, "mysql/schema.sql", leadingMySQL},
		"PostgreSQL": {k8schema.PgsqlSchemaDir, "pgsql/schema.sql", leadingPgsql},
	}

	entities := map[string]kdatabase.HasRelations{
		"Container":        &Container{},
		"InitContainer":    &InitContainer{},
		"SidecarContainer": &SidecarContainer{},
	}
	for name, tt := range replaced {
		entities[name] = tt.entity
	}

	for dbName, schema := range schemas {
		t.Run(dbName, func(t *testing.T) {
			ddl, err := schema.dir.ReadFile(schema.file)
			if err != nil {
				t.Fatal(err)
			}

			leading := schema.leading(string(ddl))
			for name, entity := range entities {
				for _, r := range entity.Relations() {
					if !r.ReplaceOnUpsert() {
						continue
					}

					if _, ok := leading[r.TableName()]; !ok {
						t.Errorf("%s: table %q is not in %s", name, r.TableName(), schema.file)
					} else if !leading[r.TableName()][r.ForeignKey()] {
						t.Errorf("%s: no index of %q starts with %q", name, r.TableName(), r.ForeignKey())
					}
				}
			}
		})
	}
}
