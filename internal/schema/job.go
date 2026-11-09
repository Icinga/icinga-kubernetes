package schema

import (
	"fmt"
	"strings"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/strcase"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	kbatchv1 "k8s.io/api/batch/v1"
	kcorev1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ktypes "k8s.io/apimachinery/pkg/types"
)

type Job struct {
	Meta
	Parallelism             types.Int
	Completions             types.Int
	ActiveDeadlineSeconds   types.Int
	BackoffLimit            types.Int
	TtlSecondsAfterFinished types.Int
	CompletionMode          types.String
	Suspend                 types.Bool
	StartTime               types.UnixMilli
	CompletionTime          types.UnixMilli
	Active                  int32
	Succeeded               int32
	Failed                  int32
	Yaml                    string
	IcingaState             IcingaState
	IcingaStateReason       Text
	Conditions              []JobCondition `db:"-"`
	Labels                  []Label        `db:"-"`
	Annotations             []Annotation   `db:"-"`
	Owners                  []JobOwner     `db:"-"`
}

type JobCondition struct {
	kdatabase.EntityStub
	JobUuid        types.UUID
	Type           string
	Status         ConditionStatus
	LastProbe      types.UnixMilli
	LastTransition types.UnixMilli
	Reason         Text
	Message        Text
}

func (j JobCondition) ID() database.ID {
	return compoundId{id: j.JobUuid.String() + j.Type}
}

type JobOwner struct {
	kdatabase.EntityStub
	JobUuid            types.UUID
	OwnerUuid          types.UUID
	Kind               Text
	Name               Text
	Uid                ktypes.UID
	Controller         types.Bool
	BlockOwnerDeletion types.Bool
}

func (j JobOwner) ID() database.ID {
	return compoundId{id: j.JobUuid.String() + j.OwnerUuid.String()}
}

// ownerRef implements the ownerReference interface.
func (j JobOwner) ownerRef() (string, string) { return string(j.Kind), string(j.Name) }

func NewJob() Resource {
	return &Job{}
}

func (j *Job) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	j.ObtainMeta(k8s, clusterUuid)

	job := k8s.(*kbatchv1.Job)

	var parallelism types.Int
	if job.Spec.Parallelism != nil {
		parallelism = types.MakeInt(int64(*job.Spec.Parallelism))
	}
	var completions types.Int
	if job.Spec.Completions != nil {
		completions = types.MakeInt(int64(*job.Spec.Completions))
	}
	var activeDeadlineSeconds types.Int
	if job.Spec.ActiveDeadlineSeconds != nil {
		activeDeadlineSeconds = types.MakeInt(*job.Spec.ActiveDeadlineSeconds)
	}
	var backoffLimit types.Int
	if job.Spec.BackoffLimit != nil {
		backoffLimit = types.MakeInt(int64(*job.Spec.BackoffLimit))
	}
	var ttlSecondsAfterFinished types.Int
	if job.Spec.TTLSecondsAfterFinished != nil {
		ttlSecondsAfterFinished = types.MakeInt(int64(*job.Spec.TTLSecondsAfterFinished))
	}
	var suspend types.Bool
	if job.Spec.Suspend != nil {
		suspend = types.MakeBool(*job.Spec.Suspend)
	}
	var startTime kmetav1.Time
	if job.Status.StartTime != nil {
		startTime = *job.Status.StartTime
	}
	var completionTime kmetav1.Time
	if job.Status.CompletionTime != nil {
		completionTime = *job.Status.CompletionTime
	}

	j.Parallelism = parallelism
	j.Completions = completions
	j.ActiveDeadlineSeconds = activeDeadlineSeconds
	j.BackoffLimit = backoffLimit
	j.TtlSecondsAfterFinished = ttlSecondsAfterFinished
	j.Suspend = suspend
	if job.Spec.CompletionMode != nil {
		j.CompletionMode = types.MakeString(string(*job.Spec.CompletionMode))
	}
	j.StartTime = types.UnixMilli(startTime.Time)
	j.CompletionTime = types.UnixMilli(completionTime.Time)
	j.Active = job.Status.Active
	j.Succeeded = job.Status.Succeeded
	j.Failed = job.Status.Failed
	icingaState, icingaStateReason := j.getIcingaState(job)
	j.IcingaState, j.IcingaStateReason = icingaState, Text(icingaStateReason)

	for _, condition := range job.Status.Conditions {
		j.Conditions = append(j.Conditions, JobCondition{
			JobUuid:        j.Uuid,
			Type:           string(condition.Type),
			Status:         ConditionStatus(condition.Status),
			LastProbe:      types.UnixMilli(condition.LastProbeTime.Time),
			LastTransition: types.UnixMilli(condition.LastTransitionTime.Time),
			Reason:         Text(condition.Reason),
			Message:        Text(condition.Message),
		})
	}

	for labelName, labelValue := range job.Labels {
		labelUuid := NewUUID(j.Uuid, strings.ToLower(labelName+":"+labelValue))
		j.Labels = append(j.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: j.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	for annotationName, annotationValue := range job.Annotations {
		annotationUuid := NewUUID(j.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		j.Annotations = append(j.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: j.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}

	for _, ownerReference := range job.OwnerReferences {
		var blockOwnerDeletion, controller bool
		if ownerReference.BlockOwnerDeletion != nil {
			blockOwnerDeletion = *ownerReference.BlockOwnerDeletion
		}
		if ownerReference.Controller != nil {
			controller = *ownerReference.Controller
		}
		j.Owners = append(j.Owners, JobOwner{
			JobUuid:            j.Uuid,
			OwnerUuid:          EnsureUUID(ownerReference.UID),
			Kind:               Text(strcase.Snake(ownerReference.Kind)),
			Name:               Text(ownerReference.Name),
			Uid:                ownerReference.UID,
			BlockOwnerDeletion: types.MakeBool(blockOwnerDeletion),
			Controller:         types.MakeBool(controller),
		})
	}

	j.Yaml = MarshalYaml(job)
}

func (j *Job) getIcingaState(job *kbatchv1.Job) (IcingaState, string) {
	conditions := make(map[kbatchv1.JobConditionType]kbatchv1.JobCondition, len(job.Status.Conditions))
	for _, condition := range job.Status.Conditions {
		if condition.Status == kcorev1.ConditionTrue {
			conditions[condition.Type] = condition
		}
	}

	// The Job controller keeps the interim FailureTarget and SuccessCriteriaMet
	// conditions after adding the terminal Failed or Complete condition.
	// Terminal conditions therefore take precedence regardless of their order.
	if condition, ok := conditions[kbatchv1.JobFailed]; ok {
		return Critical, fmt.Sprintf(
			"Job %s/%s has failed its execution. %s: %s.",
			j.Namespace, j.Name, condition.Reason, condition.Message)
	}

	if _, ok := conditions[kbatchv1.JobComplete]; ok {
		reason := fmt.Sprintf(
			"Job %s/%s has completed its execution successfully with",
			j.Namespace, j.Name)

		if j.Completions.Valid {
			reason += fmt.Sprintf(" %d necessary pod completions.", j.Completions.Int64)
		} else {
			reason += " any pod completion."
		}

		return Ok, reason
	}

	if _, ok := conditions[kbatchv1.JobSuccessCriteriaMet]; ok {
		return Ok, fmt.Sprintf(
			"Job %s/%s met its success criteria.",
			j.Namespace, j.Name)
	}

	if condition, ok := conditions[kbatchv1.JobFailureTarget]; ok {
		return Warning, fmt.Sprintf(
			"Job %s/%s is about to fail its execution. %s: %s.",
			j.Namespace, j.Name, condition.Reason, condition.Message)
	}

	if _, ok := conditions[kbatchv1.JobSuspended]; ok {
		return Ok, fmt.Sprintf(
			"Job %s/%s is suspended.",
			j.Namespace, j.Name)
	}

	var completions string
	if j.Completions.Valid {
		completions = fmt.Sprintf("%d pod completions", j.Completions.Int64)
	} else {
		completions = "any pod completion"
	}

	reason := fmt.Sprintf(
		"Job %s/%s is running since %s with currently %d active, %d completed and %d failed pods. "+
			"Successful termination requires %s. The back-off limit is %d.",
		j.Namespace, j.Name, job.Status.StartTime, j.Active, j.Succeeded, j.Failed, completions, *job.Spec.BackoffLimit)

	if job.Spec.ActiveDeadlineSeconds != nil {
		reason += fmt.Sprintf(" Deadline for completion is %d.", *job.Spec.ActiveDeadlineSeconds)
	}

	return Pending, reason
}

func (j *Job) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("job_uuid")

	return []kdatabase.Relation{
		kdatabase.HasMany(j.Conditions, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(j.Labels, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(j.Annotations, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(j.Owners, fk, kdatabase.WithReplaceOnUpsert()),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
	}
}
