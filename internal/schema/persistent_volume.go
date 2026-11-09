package schema

import (
	"strings"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	kcorev1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ktypes "k8s.io/apimachinery/pkg/types"
)

type PersistentVolume struct {
	Meta
	AccessModes      Bitmask[kpersistentVolumeAccessModesSize]
	Capacity         int64
	ReclaimPolicy    string
	StorageClass     types.String
	VolumeMode       string
	VolumeSourceType string
	VolumeSource     string
	Phase            string
	Reason           types.String
	Message          types.String
	Yaml             string
	Claim            *PersistentVolumeClaimRef `db:"-"`
	Labels           []Label                   `db:"-"`
	Annotations      []Annotation              `db:"-"`
}

type PersistentVolumeClaimRef struct {
	kdatabase.EntityStub
	PersistentVolumeUuid types.UUID
	Kind                 Text
	Name                 Text
	Uid                  ktypes.UID
}

func (p PersistentVolumeClaimRef) ID() database.ID {
	return compoundId{id: p.PersistentVolumeUuid.String() + string(p.Uid)}
}

func NewPersistentVolume() Resource {
	return &PersistentVolume{}
}

func (p *PersistentVolume) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	p.ObtainMeta(k8s, clusterUuid)

	persistentVolume := k8s.(*kcorev1.PersistentVolume)

	p.AccessModes = persistentVolumeAccessModes.Bitmask(persistentVolume.Spec.AccessModes...)
	p.Capacity = persistentVolume.Spec.Capacity.Storage().MilliValue()
	p.ReclaimPolicy = string(persistentVolume.Spec.PersistentVolumeReclaimPolicy)
	p.StorageClass = types.MakeString(persistentVolume.Spec.StorageClassName, types.TransformEmptyStringToNull)
	p.Phase = string(persistentVolume.Status.Phase)
	p.Reason = types.MakeString(persistentVolume.Status.Reason, types.TransformEmptyStringToNull)
	p.Message = types.MakeString(persistentVolume.Status.Message, types.TransformEmptyStringToNull)
	var volumeMode string
	if persistentVolume.Spec.VolumeMode != nil {
		volumeMode = string(*persistentVolume.Spec.VolumeMode)
	} else {
		volumeMode = string(kcorev1.PersistentVolumeFilesystem)
	}
	p.VolumeMode = volumeMode

	var err error
	p.VolumeSourceType, p.VolumeSource, err = MarshalFirstNonNilStructFieldToJSON(persistentVolume.Spec.PersistentVolumeSource)
	if err != nil {
		panic(err)
	}

	if persistentVolume.Spec.ClaimRef != nil {
		p.Claim = &PersistentVolumeClaimRef{
			PersistentVolumeUuid: p.Uuid,
			Kind:                 Text(persistentVolume.Spec.ClaimRef.Kind),
			Name:                 Text(persistentVolume.Spec.ClaimRef.Name),
			Uid:                  persistentVolume.Spec.ClaimRef.UID,
		}
	}

	for labelName, labelValue := range persistentVolume.Labels {
		labelUuid := NewUUID(p.Uuid, strings.ToLower(labelName+":"+labelValue))
		p.Labels = append(p.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: p.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	for annotationName, annotationValue := range persistentVolume.Annotations {
		annotationUuid := NewUUID(p.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		p.Annotations = append(p.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: p.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}

	p.Yaml = MarshalYaml(persistentVolume)
}

func (p *PersistentVolume) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("persistent_volume_uuid")

	return []kdatabase.Relation{
		kdatabase.HasOne(p.Claim, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(p.Labels, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(p.Annotations, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
	}
}
