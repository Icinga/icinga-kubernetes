package schema

import (
	"database/sql/driver"
	"testing"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	kcorev1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEmptyAnnotationBindsAsEmptyBytes(t *testing.T) {
	var configMap ConfigMap
	configMap.Obtain(&kcorev1.ConfigMap{
		ObjectMeta: kmetav1.ObjectMeta{
			UID:         "45c9939d-aa50-44e1-bc97-06a24820a9ac",
			Name:        "settings",
			Namespace:   "default",
			Annotations: map[string]string{"example.com/comment": ""},
		},
	}, types.UUID{}, DisplayTextFormatter(database.PostgreSQL))

	if len(configMap.Annotations) != 1 {
		t.Fatalf("got %d annotations, want 1", len(configMap.Annotations))
	}

	got, err := driver.DefaultParameterConverter.ConvertValue(configMap.Annotations[0].Value)
	if err != nil {
		t.Fatal(err)
	}

	if value, ok := got.([]byte); !ok || value == nil || len(value) != 0 {
		t.Errorf("empty annotation binds as %#v, want a non-nil empty byte slice", got)
	}
}
