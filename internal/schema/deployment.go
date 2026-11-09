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

type Deployment struct {
	Meta
	Strategy                string
	MinReadySeconds         int32
	ProgressDeadlineSeconds int32
	Paused                  types.Bool
	DesiredReplicas         int32
	ActualReplicas          int32
	UpdatedReplicas         int32
	ReadyReplicas           int32
	AvailableReplicas       int32
	UnavailableReplicas     int32
	Yaml                    string
	IcingaState             IcingaState
	IcingaStateReason       Text
	Conditions              []DeploymentCondition `db:"-"`
	Owners                  []DeploymentOwner     `db:"-"`
	Labels                  []Label               `db:"-"`
	Annotations             []Annotation          `db:"-"`
}

type DeploymentCondition struct {
	kdatabase.EntityStub
	DeploymentUuid types.UUID
	Type           string
	Status         ConditionStatus
	LastUpdate     types.UnixMilli
	LastTransition types.UnixMilli
	Reason         Text
	Message        Text
}

func (d DeploymentCondition) ID() database.ID {
	return compoundId{id: d.DeploymentUuid.String() + d.Type}
}

type DeploymentOwner struct {
	kdatabase.EntityStub
	DeploymentUuid     types.UUID
	OwnerUuid          types.UUID
	Kind               Text
	Name               Text
	Uid                ktypes.UID
	Controller         types.Bool
	BlockOwnerDeletion types.Bool
}

func (d DeploymentOwner) ID() database.ID {
	return compoundId{id: d.DeploymentUuid.String() + d.OwnerUuid.String()}
}

// ownerRef implements the ownerReference interface.
func (d DeploymentOwner) ownerRef() (string, string) { return string(d.Kind), string(d.Name) }

func NewDeployment() Resource {
	return &Deployment{}
}

func (d *Deployment) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	d.ObtainMeta(k8s, clusterUuid)

	deployment := k8s.(*kappsv1.Deployment)

	d.Strategy = string(deployment.Spec.Strategy.Type)
	d.MinReadySeconds = deployment.Spec.MinReadySeconds
	// It is safe to use the pointer directly here,
	// as Kubernetes sets it to 600s if no deadline is configured.
	d.ProgressDeadlineSeconds = *deployment.Spec.ProgressDeadlineSeconds
	d.Paused = types.MakeBool(deployment.Spec.Paused)
	// It is safe to use the pointer directly here,
	// as Kubernetes sets it to 1 if no replicas are configured.
	d.DesiredReplicas = *deployment.Spec.Replicas
	d.ActualReplicas = deployment.Status.Replicas
	d.UpdatedReplicas = deployment.Status.UpdatedReplicas
	d.AvailableReplicas = deployment.Status.AvailableReplicas
	d.ReadyReplicas = deployment.Status.ReadyReplicas
	d.UnavailableReplicas = deployment.Status.UnavailableReplicas

	for _, condition := range deployment.Status.Conditions {
		d.Conditions = append(d.Conditions, DeploymentCondition{
			DeploymentUuid: d.Uuid,
			Type:           string(condition.Type),
			Status:         ConditionStatus(condition.Status),
			LastUpdate:     types.UnixMilli(condition.LastUpdateTime.Time),
			LastTransition: types.UnixMilli(condition.LastTransitionTime.Time),
			Reason:         Text(condition.Reason),
			Message:        Text(condition.Message),
		})
	}

	icingaState, icingaStateReason := d.getIcingaState()
	d.IcingaState, d.IcingaStateReason = icingaState, Text(icingaStateReason)

	for _, ownerReference := range deployment.OwnerReferences {
		var blockOwnerDeletion, controller bool
		if ownerReference.BlockOwnerDeletion != nil {
			blockOwnerDeletion = *ownerReference.BlockOwnerDeletion
		}
		if ownerReference.Controller != nil {
			controller = *ownerReference.Controller
		}
		d.Owners = append(d.Owners, DeploymentOwner{
			DeploymentUuid:     d.Uuid,
			OwnerUuid:          EnsureUUID(ownerReference.UID),
			Kind:               Text(strcase.Snake(ownerReference.Kind)),
			Name:               Text(ownerReference.Name),
			Uid:                ownerReference.UID,
			BlockOwnerDeletion: types.MakeBool(blockOwnerDeletion),
			Controller:         types.MakeBool(controller),
		})
	}

	for labelName, labelValue := range deployment.Labels {
		labelUuid := NewUUID(d.Uuid, strings.ToLower(labelName+":"+labelValue))
		d.Labels = append(d.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: d.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	for annotationName, annotationValue := range deployment.Annotations {
		annotationUuid := NewUUID(d.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		d.Annotations = append(d.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: d.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}

	d.Yaml = MarshalYaml(deployment)
}

func (d *Deployment) MarshalEvent() *event.Event {
	return &event.Event{
		Name: d.Namespace + ": " + d.Name,
		URL:  fmt.Sprintf("kubernetes/deployment?id=%s", d.Uuid),
		Tags: map[string]string{
			"uuid":         d.Uuid.String(),
			"cluster_uuid": d.ClusterUuid.String(),
			"name":         d.Name,
			"namespace":    d.Namespace,
			"resource":     "deployment",
		},
		Severity: d.IcingaState.ToSeverity(),
		Message:  string(d.IcingaStateReason),
		Incident: types.MakeBool(true),
		Relations: map[string]any{
			"object": map[string]any{
				"kind":      "deployment",
				"name":      d.Name,
				"namespace": d.Namespace,
				"labels":    LabelsToMap(d.Labels),
			},
			"owners": OwnersToRelation(d.Owners),
			"node":   nil, // Deployments don't have a node relation.
		},
	}
}

// getIcingaState derives the Icinga state and its reason from the Deployment conditions
// and replica counts. The conditions have to be collected before calling it.
func (d *Deployment) getIcingaState() (IcingaState, string) {
	for _, condition := range d.Conditions {
		if condition.Type == string(kappsv1.DeploymentAvailable) && condition.Status != ConditionStatus(kcorev1.ConditionTrue) {
			reason := fmt.Sprintf("Deployment %s/%s is not available: %s.", d.Namespace, d.Name, removeTrailingWhitespaceAndFullStop(string(condition.Message)))

			return Critical, reason
		}
		if condition.Type == string(kappsv1.DeploymentReplicaFailure) && condition.Status == ConditionStatus(kcorev1.ConditionTrue) {
			reason := fmt.Sprintf("Deployment %s/%s has replica failure: %s.", d.Namespace, d.Name, removeTrailingWhitespaceAndFullStop(string(condition.Message)))

			return Critical, reason
		}
	}

	switch {
	case d.UnavailableReplicas > 0:
		reason := fmt.Sprintf("Deployment %s/%s has %d unavailable replicas.", d.Namespace, d.Name, d.UnavailableReplicas)

		return Critical, reason
	case d.AvailableReplicas < d.DesiredReplicas:
		reason := fmt.Sprintf("Deployment %s/%s only has %d out of %d desired replicas available.", d.Namespace, d.Name, d.AvailableReplicas, d.DesiredReplicas)

		return Warning, reason
	case d.DesiredReplicas == 0:
		reason := fmt.Sprintf("Deployment %s/%s is scaled to zero.", d.Namespace, d.Name)

		return Ok, reason
	default:
		reason := fmt.Sprintf("Deployment %s/%s has all %d desired replicas available.", d.Namespace, d.Name, d.DesiredReplicas)

		return Ok, reason
	}
}

func (d *Deployment) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("deployment_uuid")

	return []kdatabase.Relation{
		kdatabase.HasMany(d.Conditions, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(d.Owners, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(d.Labels, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(d.Annotations, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
	}
}
