package schema

import (
	"fmt"
	"strings"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/notifications/event"
	"github.com/icinga/icinga-go-library/strcase"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	kappsv1 "k8s.io/api/apps/v1"
	kcorev1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ktypes "k8s.io/apimachinery/pkg/types"
)

type ReplicaSet struct {
	Meta
	DesiredReplicas      int32
	MinReadySeconds      int32
	ActualReplicas       int32
	FullyLabeledReplicas int32
	ReadyReplicas        int32
	AvailableReplicas    int32
	Yaml                 string
	IcingaState          IcingaState
	IcingaStateReason    Text
	Conditions           []ReplicaSetCondition `db:"-"`
	Owners               []ReplicaSetOwner     `db:"-"`
	Labels               []Label               `db:"-"`
	Annotations          []Annotation          `db:"-"`
}

type ReplicaSetCondition struct {
	kdatabase.EntityStub
	ReplicaSetUuid types.UUID
	Type           string
	Status         ConditionStatus
	LastTransition types.UnixMilli
	Reason         Text
	Message        Text
}

func (r ReplicaSetCondition) ID() database.ID {
	return compoundId{id: r.ReplicaSetUuid.String() + r.Type}
}

type ReplicaSetOwner struct {
	kdatabase.EntityStub
	ReplicaSetUuid     types.UUID
	OwnerUuid          types.UUID
	Kind               Text
	Name               Text
	Uid                ktypes.UID
	Controller         types.Bool
	BlockOwnerDeletion types.Bool
}

func (r ReplicaSetOwner) ID() database.ID {
	return compoundId{id: r.ReplicaSetUuid.String() + r.OwnerUuid.String()}
}

// ownerRef implements the ownerReference interface.
func (r ReplicaSetOwner) ownerRef() (string, string) { return string(r.Kind), string(r.Name) }

func NewReplicaSet() Resource {
	return &ReplicaSet{}
}

func (r *ReplicaSet) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	r.ObtainMeta(k8s, clusterUuid)

	replicaSet := k8s.(*kappsv1.ReplicaSet)

	var desiredReplicas int32
	if replicaSet.Spec.Replicas != nil {
		desiredReplicas = *replicaSet.Spec.Replicas
	}
	r.DesiredReplicas = desiredReplicas
	r.MinReadySeconds = replicaSet.Spec.MinReadySeconds
	r.ActualReplicas = replicaSet.Status.Replicas
	r.FullyLabeledReplicas = replicaSet.Status.FullyLabeledReplicas
	r.ReadyReplicas = replicaSet.Status.ReadyReplicas
	r.AvailableReplicas = replicaSet.Status.AvailableReplicas

	for _, condition := range replicaSet.Status.Conditions {
		r.Conditions = append(r.Conditions, ReplicaSetCondition{
			ReplicaSetUuid: r.Uuid,
			Type:           string(condition.Type),
			Status:         ConditionStatus(condition.Status),
			LastTransition: types.UnixMilli(condition.LastTransitionTime.Time),
			Reason:         Text(condition.Reason),
			Message:        Text(condition.Message),
		})
	}

	icingaState, icingaStateReason := r.getIcingaState()
	r.IcingaState, r.IcingaStateReason = icingaState, Text(icingaStateReason)

	for _, ownerReference := range replicaSet.OwnerReferences {
		var blockOwnerDeletion, controller bool
		if ownerReference.BlockOwnerDeletion != nil {
			blockOwnerDeletion = *ownerReference.BlockOwnerDeletion
		}
		if ownerReference.Controller != nil {
			controller = *ownerReference.Controller
		}
		r.Owners = append(r.Owners, ReplicaSetOwner{
			ReplicaSetUuid:     r.Uuid,
			OwnerUuid:          EnsureUUID(ownerReference.UID),
			Kind:               Text(strcase.Snake(ownerReference.Kind)),
			Name:               Text(ownerReference.Name),
			Uid:                ownerReference.UID,
			BlockOwnerDeletion: types.MakeBool(blockOwnerDeletion),
			Controller:         types.MakeBool(controller),
		})
	}

	for labelName, labelValue := range replicaSet.Labels {
		labelUuid := NewUUID(r.Uuid, strings.ToLower(labelName+":"+labelValue))
		r.Labels = append(r.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: r.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	for annotationName, annotationValue := range replicaSet.Annotations {
		annotationUuid := NewUUID(r.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		r.Annotations = append(r.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: r.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}

	r.Yaml = MarshalYaml(replicaSet)
}

func (r *ReplicaSet) MarshalEvent() *event.Event {
	return &event.Event{
		Name: r.Namespace + ": " + r.Name,
		URL:  fmt.Sprintf("kubernetes/replicaset?id=%s", r.Uuid),
		Tags: map[string]string{
			"uuid":         r.Uuid.String(),
			"cluster_uuid": r.ClusterUuid.String(),
			"name":         r.Name,
			"namespace":    r.Namespace,
			"resource":     "replica_set",
		},
		Severity: r.IcingaState.ToSeverity(),
		Message:  string(r.IcingaStateReason),
		Incident: types.MakeBool(true),
		Relations: map[string]any{
			"object": map[string]any{
				"kind":      "replica_set",
				"name":      r.Name,
				"namespace": r.Namespace,
				"labels":    LabelsToMap(r.Labels),
			},
			"owners": OwnersToRelation(r.Owners),
			"node":   nil, // ReplicaSets don't have a node relation.
		},
	}
}

// getIcingaState derives the Icinga state and its reason from the ReplicaSet conditions
// and replica counts. The conditions have to be collected before calling it.
func (r *ReplicaSet) getIcingaState() (IcingaState, string) {
	for _, condition := range r.Conditions {
		if condition.Type == string(kappsv1.ReplicaSetReplicaFailure) && condition.Status == ConditionStatus(kcorev1.ConditionTrue) {
			reason := fmt.Sprintf("ReplicaSet %s/%s has a failure condition: %s.", r.Namespace, r.Name, removeTrailingWhitespaceAndFullStop(string(condition.Message)))

			return Critical, reason
		}
	}

	switch {
	case r.AvailableReplicas < 1 && r.DesiredReplicas > 0:
		reason := fmt.Sprintf("ReplicaSet %s/%s has no replica available from %d desired.", r.Namespace, r.Name, r.DesiredReplicas)

		return Critical, reason
	case r.AvailableReplicas < r.DesiredReplicas:
		reason := fmt.Sprintf("ReplicaSet %s/%s only has %d out of %d desired replicas available.", r.Namespace, r.Name, r.AvailableReplicas, r.DesiredReplicas)

		return Warning, reason
	case r.DesiredReplicas == 0:
		reason := fmt.Sprintf("ReplicaSet %s/%s is scaled to zero.", r.Namespace, r.Name)

		return Ok, reason
	default:
		reason := fmt.Sprintf("ReplicaSet %s/%s has all %d desired replicas available.", r.Namespace, r.Name, r.DesiredReplicas)

		return Ok, reason
	}
}

func (r *ReplicaSet) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("replica_set_uuid")

	return []kdatabase.Relation{
		kdatabase.HasMany(r.Conditions, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(r.Owners, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(r.Labels, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(r.Annotations, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
	}
}
