package schema

import (
	"fmt"
	"strings"
	"time"

	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/robfig/cron/v3"
	kbatchv1 "k8s.io/api/batch/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type CronJob struct {
	Meta
	Schedule                   string
	Timezone                   types.String
	StartingDeadlineSeconds    types.Int
	ConcurrencyPolicy          string
	Suspend                    types.Bool
	SuccessfulJobsHistoryLimit int32
	FailedJobsHistoryLimit     int32
	Active                     int32
	LastScheduleTime           types.UnixMilli
	LastSuccessfulTime         types.UnixMilli
	Yaml                       string
	IcingaState                IcingaState
	IcingaStateReason          Text
	Labels                     []Label      `db:"-"`
	Annotations                []Annotation `db:"-"`
}

func NewCronJob() Resource {
	return &CronJob{}
}

func (c *CronJob) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	c.ObtainMeta(k8s, clusterUuid)

	cronJob := k8s.(*kbatchv1.CronJob)

	c.Schedule = cronJob.Spec.Schedule
	if cronJob.Spec.TimeZone != nil {
		c.Timezone = types.MakeString(*cronJob.Spec.TimeZone)
	}
	if cronJob.Spec.StartingDeadlineSeconds != nil {
		c.StartingDeadlineSeconds = types.MakeInt(*cronJob.Spec.StartingDeadlineSeconds)
	}
	c.ConcurrencyPolicy = string(cronJob.Spec.ConcurrencyPolicy)
	// It is safe to use the pointer directly here,
	// as Kubernetes sets it to false by default.
	c.Suspend = types.MakeBool(*cronJob.Spec.Suspend)
	// It is safe to use the pointer directly here,
	// as Kubernetes sets it to 3 if not configured.
	c.SuccessfulJobsHistoryLimit = *cronJob.Spec.SuccessfulJobsHistoryLimit
	// It is safe to use the pointer directly here,
	// as Kubernetes sets it to 1 if not configured.
	c.FailedJobsHistoryLimit = *cronJob.Spec.FailedJobsHistoryLimit

	c.Active = int32(len(cronJob.Status.Active)) // #nosec G115 -- more than MaxInt32 active jobs are unrealistic
	if cronJob.Status.LastScheduleTime != nil {
		c.LastScheduleTime = types.UnixMilli(cronJob.Status.LastScheduleTime.Time)
	}
	if cronJob.Status.LastSuccessfulTime != nil {
		c.LastSuccessfulTime = types.UnixMilli(cronJob.Status.LastSuccessfulTime.Time)
	}

	icingaState, icingaStateReason := c.getIcingaState()
	c.IcingaState, c.IcingaStateReason = icingaState, Text(icingaStateReason)

	for labelName, labelValue := range cronJob.Labels {
		labelUuid := NewUUID(c.Uuid, strings.ToLower(labelName+":"+labelValue))
		c.Labels = append(c.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: c.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	for annotationName, annotationValue := range cronJob.Annotations {
		annotationUuid := NewUUID(c.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		c.Annotations = append(c.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: c.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}

	c.Yaml = MarshalYaml(cronJob)
}

func (c *CronJob) getIcingaState() (IcingaState, string) {
	now := time.Now()

	if c.LastScheduleTime.Time().IsZero() {
		return Warning, fmt.Sprintf("CronJob %s has never been scheduled.", c.Name)
	}

	if c.LastSuccessfulTime.Time().IsZero() {
		return Critical, fmt.Sprintf("CronJob %s has never completed successfully.", c.Name)
	}

	if c.StartingDeadlineSeconds.Valid && !(c.Suspend.Valid && c.Suspend.Bool) {
		spec := c.Schedule
		if c.Timezone.Valid {
			spec = "TZ=" + c.Timezone.String + " " + spec
		}

		// The CronJob controller parses schedules the same way. Without a time zone, it
		// uses the local time zone of kube-controller-manager, which is assumed to be UTC.
		if schedule, err := cron.ParseStandard(spec); err == nil {
			due := schedule.Next(c.LastScheduleTime.Time().UTC())
			deadline := due.Add(time.Duration(c.StartingDeadlineSeconds.Int64) * time.Second)

			if now.After(deadline) {
				return Critical, fmt.Sprintf("CronJob %s missed its starting deadline. Run was due at %v, deadline was %v.",
					c.Name, due.Format(time.RFC3339), deadline.Format(time.RFC3339))
			}
		}
	}

	if c.LastScheduleTime.Time().After(c.LastSuccessfulTime.Time()) {
		return Warning, fmt.Sprintf("CronJob %s has recent schedules without success. Last successful run: %v, last scheduled: %v.",
			c.Name, c.LastSuccessfulTime.Time().Format(time.RFC3339), c.LastScheduleTime.Time().Format(time.RFC3339))
	}

	if c.Suspend.Valid && c.Suspend.Bool {
		return Warning, fmt.Sprintf("CronJob %s is currently suspended.", c.Name)
	}

	return Ok, fmt.Sprintf("CronJob %s is operating normally. Last successful run: %v.",
		c.Name, c.LastSuccessfulTime.Time().Format(time.RFC3339))
}

func (c *CronJob) Relations() []kdatabase.Relation {
	return []kdatabase.Relation{
		kdatabase.HasMany(c.Labels, kdatabase.WithForeignKey("resource_uuid")),
		kdatabase.HasMany(c.Annotations, kdatabase.WithForeignKey("resource_uuid")),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
	}
}
