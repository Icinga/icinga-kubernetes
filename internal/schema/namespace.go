package schema

import (
	"strings"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	kcorev1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Namespace struct {
	Meta
	Phase       string
	Yaml        string
	Conditions  []NamespaceCondition `db:"-"`
	Labels      []Label              `db:"-"`
	Annotations []Annotation         `db:"-"`
}

type NamespaceCondition struct {
	kdatabase.EntityStub
	NamespaceUuid  types.UUID
	Type           string
	Status         ConditionStatus
	LastTransition types.UnixMilli
	Reason         Text
	Message        Text
}

func (n NamespaceCondition) ID() database.ID {
	return compoundId{id: n.NamespaceUuid.String() + n.Type}
}

func NewNamespace() Resource {
	return &Namespace{}
}

func (n *Namespace) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	n.ObtainMeta(k8s, clusterUuid)

	namespace := k8s.(*kcorev1.Namespace)

	n.Phase = string(namespace.Status.Phase)

	for _, condition := range namespace.Status.Conditions {
		n.Conditions = append(n.Conditions, NamespaceCondition{
			NamespaceUuid:  n.Uuid,
			Type:           string(condition.Type),
			Status:         ConditionStatus(condition.Status),
			LastTransition: types.UnixMilli(condition.LastTransitionTime.Time),
			Reason:         Text(condition.Reason),
			Message:        Text(condition.Message),
		})
	}

	for labelName, labelValue := range namespace.Labels {
		labelUuid := NewUUID(n.Uuid, strings.ToLower(labelName+":"+labelValue))
		n.Labels = append(n.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: n.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	for annotationName, annotationValue := range namespace.Annotations {
		annotationUuid := NewUUID(n.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		n.Annotations = append(n.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: n.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}

	n.Yaml = MarshalYaml(namespace)
}

func (n *Namespace) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("namespace_uuid")

	return []kdatabase.Relation{
		kdatabase.HasMany(n.Conditions, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(n.Labels, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(n.Annotations, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
	}
}
