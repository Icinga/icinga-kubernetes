package schema

import (
	"fmt"
	"strconv"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	kcorev1 "k8s.io/api/core/v1"
)

const (
	PodInitializing   = "PodInitializing" // https://github.com/kubernetes/kubernetes/blob/v1.30.1/pkg/kubelet/kubelet_pods.go#L80
	ContainerCreating = "ContainerCreating"

	ErrImagePull        = "ErrImagePull" // https://github.com/kubernetes/kubernetes/blob/v1.30.1/pkg/kubelet/images/types.go#L27
	ErrImagePullBackOff = "ImagePullBackOff"

	ErrCrashLoopBackOff = "CrashLoopBackOff" // https://github.com/kubernetes/kubernetes/blob/v1.31.0/pkg/kubelet/container/sync_result.go#L29
)

type ContainerCommon struct {
	kdatabase.EntityStub
	Uuid              types.UUID
	PodUuid           types.UUID
	Name              string
	Image             Text
	ImagePullPolicy   string
	State             types.String
	StateDetails      types.String
	IcingaState       IcingaState
	IcingaStateReason Text
	Devices           []ContainerDevice `db:"-"`
	Mounts            []ContainerMount  `db:"-"`
}

func (c ContainerCommon) ID() database.ID {
	return c.Uuid
}

func (c *ContainerCommon) Obtain(podUuid types.UUID, container kcorev1.Container, status kcorev1.ContainerStatus) {
	c.Uuid = NewUUID(podUuid, container.Name)
	c.PodUuid = podUuid
	c.Name = container.Name
	c.Image = Text(container.Image)
	c.ImagePullPolicy = string(container.ImagePullPolicy)

	state, stateDetails, err := MarshalFirstNonNilStructFieldToJSON(status.State)
	if err != nil {
		panic(err)
	}

	c.State = types.MakeString(state, types.TransformEmptyStringToNull)
	c.StateDetails = types.MakeString(stateDetails, types.TransformEmptyStringToNull)
	icingaState, icingaStateReason := GetContainerState(container, status)
	c.IcingaState, c.IcingaStateReason = icingaState, Text(icingaStateReason)

	for _, device := range container.VolumeDevices {
		c.Devices = append(c.Devices, ContainerDevice{
			ContainerUuid: c.Uuid,
			PodUuid:       c.PodUuid,
			Name:          device.Name,
			Path:          Text(device.DevicePath),
		})
	}

	for _, mount := range container.VolumeMounts {
		c.Mounts = append(c.Mounts, ContainerMount{
			ContainerUuid: c.Uuid,
			PodUuid:       c.PodUuid,
			VolumeName:    mount.Name,
			Path:          Text(mount.MountPath),
			SubPath:       types.MakeString(mount.SubPath, types.TransformEmptyStringToNull),
			ReadOnly:      types.MakeBool(mount.ReadOnly),
		})
	}
}

func (c *ContainerCommon) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("container_uuid")

	return []kdatabase.Relation{
		kdatabase.HasMany(c.Devices, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(c.Mounts, fk, kdatabase.WithReplaceOnUpsert()),

		// Allow to automatically remove the logs when a container is deleted.
		// Otherwise, we will have some dangling container logs in the database
		// if the logs aren't deleted before removing the container, since any
		// error can interrupt the deletion process of the logs when using the
		// `on success` mechanism.
		kdatabase.HasMany([]ContainerLog(nil), fk),
		kdatabase.HasMany([]PrometheusContainerMetric(nil), fk),
	}
}

type ContainerResources struct {
	CpuLimits      types.Int
	CpuRequests    types.Int
	MemoryLimits   types.Int
	MemoryRequests types.Int
}

func (c *ContainerResources) Obtain(container kcorev1.Container) {
	if !container.Resources.Limits.Cpu().IsZero() {
		c.CpuLimits = types.MakeInt(container.Resources.Limits.Cpu().MilliValue())
	}

	if !container.Resources.Requests.Cpu().IsZero() {
		c.CpuRequests = types.MakeInt(container.Resources.Requests.Cpu().MilliValue())
	}

	if !container.Resources.Limits.Memory().IsZero() {
		c.MemoryLimits = types.MakeInt(container.Resources.Limits.Memory().MilliValue())
	}

	if !container.Resources.Requests.Memory().IsZero() {
		c.MemoryRequests = types.MakeInt(container.Resources.Requests.Memory().MilliValue())
	}
}

type ContainerRestartable struct {
	Ready        types.Bool
	Started      types.Bool
	RestartCount int32
}

func (c *ContainerRestartable) Obtain(status kcorev1.ContainerStatus) {
	var started bool
	if status.Started != nil {
		started = *status.Started
	}

	c.Ready = types.MakeBool(status.Ready)
	c.Started = types.MakeBool(started)
	c.RestartCount = status.RestartCount
}

type InitContainer struct {
	ContainerCommon
	ContainerResources
}

func NewInitContainer(podUuid types.UUID, container kcorev1.Container, status kcorev1.ContainerStatus) *InitContainer {
	if container.RestartPolicy != nil && *container.RestartPolicy == kcorev1.ContainerRestartPolicyAlways {
		// Sidecar container.
		return nil
	}

	c := &InitContainer{}
	c.ContainerCommon.Obtain(podUuid, container, status)
	c.ContainerResources.Obtain(container)

	return c
}

type SidecarContainer struct {
	ContainerCommon
	ContainerResources
	ContainerRestartable
}

func NewSidecarContainer(podUuid types.UUID, container kcorev1.Container, status kcorev1.ContainerStatus) *SidecarContainer {
	if container.RestartPolicy == nil || *container.RestartPolicy != kcorev1.ContainerRestartPolicyAlways {
		// Init container.
		return nil
	}

	c := &SidecarContainer{}
	c.ContainerCommon.Obtain(podUuid, container, status)
	c.ContainerResources.Obtain(container)
	c.ContainerRestartable.Obtain(status)

	return c
}

type Container struct {
	ContainerCommon
	ContainerResources
	ContainerRestartable
}

func NewContainer(podUuid types.UUID, container kcorev1.Container, status kcorev1.ContainerStatus) *Container {
	c := &Container{}
	c.ContainerCommon.Obtain(podUuid, container, status)
	c.ContainerResources.Obtain(container)
	c.ContainerRestartable.Obtain(status)

	return c
}

type ContainerDevice struct {
	kdatabase.EntityStub
	ContainerUuid types.UUID
	PodUuid       types.UUID
	Name          string
	Path          Text
}

func (c ContainerDevice) ID() database.ID {
	return compoundId{id: c.ContainerUuid.String() + c.Name}
}

type ContainerMount struct {
	kdatabase.EntityStub
	ContainerUuid types.UUID
	PodUuid       types.UUID
	VolumeName    string
	Path          Text
	SubPath       types.String
	ReadOnly      types.Bool
}

func (c ContainerMount) ID() database.ID {
	return compoundId{id: c.ContainerUuid.String() + c.VolumeName}
}

type ContainerLog struct {
	kdatabase.EntityStub
	PodUuid       types.UUID
	ContainerUuid types.UUID
	ChunkStart    types.UnixMilli
	Logs          Text
	// Uncompressed size of the logs in bytes.
	Size   int
	Sealed types.Bool
	// Timestamp of the last log line in nanoseconds, so that a resumed sync can
	// tell the already written lines from the new ones.
	LastUpdate int64

	Namespace     string `db:"-"`
	PodName       string `db:"-"`
	ContainerName string `db:"-"`
}

func (cl ContainerLog) ID() database.ID {
	return compoundId{id: cl.ContainerUuid.String() + strconv.FormatInt(cl.ChunkStart.Time().UnixMilli(), 10)}
}

// ChunkStarted reports whether the chunk has a start, i.e. has been started.
func (cl ContainerLog) ChunkStarted() bool {
	return !cl.ChunkStart.Time().IsZero()
}

// IsSealed reports whether the chunk is sealed, i.e. compressed and never appended to again.
func (cl ContainerLog) IsSealed() bool {
	return cl.Sealed.Bool
}

type ContainerStateReasonAndMessage [2]string

func (c ContainerStateReasonAndMessage) String() string {
	msg := removeTrailingWhitespaceAndFullStop(c[1])

	if msg != "" {
		return c[0] + ": " + msg
	}

	return c[0]
}

func GetContainerState(container kcorev1.Container, status kcorev1.ContainerStatus) (IcingaState, string) {
	if status.State.Terminated != nil {
		// TODO(el): Check.
		if !status.Ready && container.ReadinessProbe != nil && status.LastTerminationState.Terminated != nil {
			return Critical, fmt.Sprintf(
				"Container %s is critical as it's not ready due to failing readiness probes."+
					" Last termination with non-zero exit code %d and signal %d was at %s. %s.",
				container.Name,
				status.LastTerminationState.Terminated.ExitCode,
				status.LastTerminationState.Terminated.Signal,
				status.LastTerminationState.Terminated.FinishedAt,
				ContainerStateReasonAndMessage{
					status.LastTerminationState.Terminated.Reason,
					status.LastTerminationState.Terminated.Message,
				})
		}

		if status.State.Terminated.ExitCode == 0 {
			return Ok, fmt.Sprintf(
				"Container %s terminated successfully at %s.", container.Name, status.State.Terminated.FinishedAt)
		}

		if status.State.Terminated.Signal != 0 {
			return Critical, fmt.Sprintf(
				"Container %s terminated with signal %d at %s. %s.",
				container.Name,
				status.State.Terminated.Signal,
				status.State.Terminated.FinishedAt,
				ContainerStateReasonAndMessage{
					status.State.Terminated.Reason,
					status.State.Terminated.Message,
				})
		}

		return Critical, fmt.Sprintf(
			"Container %s terminated with non-zero exit code %d at %s. %s.",
			container.Name,
			status.State.Terminated.ExitCode,
			status.State.Terminated.FinishedAt,
			ContainerStateReasonAndMessage{
				status.State.Terminated.Reason,
				status.State.Terminated.Message,
			})
	}

	if status.State.Running != nil {
		if status.Started == nil || !*status.Started {
			if container.StartupProbe != nil && status.LastTerminationState.Terminated != nil {
				return Critical, fmt.Sprintf(
					"Container %s is critical as it's not ready due to failing startup probes."+
						" Last termination with non-zero exit code %d and signal %d was at %s. %s.",
					container.Name,
					status.LastTerminationState.Terminated.ExitCode,
					status.LastTerminationState.Terminated.Signal,
					status.LastTerminationState.Terminated.FinishedAt,
					ContainerStateReasonAndMessage{
						status.LastTerminationState.Terminated.Reason,
						status.LastTerminationState.Terminated.Message,
					})
			}

			return Pending, fmt.Sprintf("Container %s is pending.", container.Name)
		}

		if !status.Ready {
			// TODO(el): Check.
			if container.ReadinessProbe != nil && status.LastTerminationState.Terminated != nil {
				return Critical, fmt.Sprintf(
					"Container %s is critical as it's not ready due to failing readiness probes."+
						" Last termination with non-zero exit code %d and signal %d was at %s. %s.",
					container.Name,
					status.LastTerminationState.Terminated.ExitCode,
					status.LastTerminationState.Terminated.Signal,
					status.LastTerminationState.Terminated.FinishedAt,
					ContainerStateReasonAndMessage{
						status.LastTerminationState.Terminated.Reason,
						status.LastTerminationState.Terminated.Message,
					})
			}

			return Pending, fmt.Sprintf("Container %s is pending.", container.Name)
		}

		return Ok, fmt.Sprintf(
			"Container %s is running since %s.", container.Name, status.State.Running.StartedAt)
	}

	if status.State.Waiting != nil {
		// TODO(el): Add Kubernetes code ref.
		if status.State.Waiting.Reason == "" {
			return Pending, fmt.Sprintf("Container %s is pending as it's waiting to be started.",
				container.Name)
		}

		if status.State.Waiting.Reason == PodInitializing {
			return Pending, fmt.Sprintf("Container %s is pending as the Pod it's running on is initializing.",
				container.Name)
		}

		if status.State.Waiting.Reason == ContainerCreating {
			return Pending, fmt.Sprintf("Container %s is pending as it's still being created.", container.Name)
		}

		if status.State.Waiting.Reason == ErrImagePull {
			// TODO(el): Don't flap. Does that work?
			if status.LastTerminationState.Terminated != nil &&
				status.LastTerminationState.Terminated.Reason == ErrImagePullBackOff {
				return Critical, fmt.Sprintf(
					"Container %s cannot start. %s.",
					container.Name,
					ContainerStateReasonAndMessage{
						status.LastTerminationState.Terminated.Reason,
						removeTrailingWhitespaceAndFullStop(status.LastTerminationState.Terminated.Message),
					})
			}

			return Warning, fmt.Sprintf("Container %s is waiting to start as its image cannot be pulled: %s.",
				container.Name, status.State.Waiting.Message)
		}

		return Critical, fmt.Sprintf(
			"Container %s cannot start. %s.",
			container.Name,
			ContainerStateReasonAndMessage{
				status.State.Waiting.Reason,
				removeTrailingWhitespaceAndFullStop(status.State.Waiting.Message),
			})
	}

	var reason string
	field, _json, err := MarshalFirstNonNilStructFieldToJSON(status.State)
	if err != nil {
		reason = err.Error()
	} else if field == "" {
		reason = "No state provided"
	} else {
		reason = fmt.Sprintf("%s: %s", field, _json)

	}

	return Unknown, fmt.Sprintf(
		"Container %s is unknown as its state could not be obtained: %s.",
		container.Name, reason)
}

// Assert that the Container type satisfies the interface compliance.
var (
	_ kdatabase.HasRelations = (*ContainerCommon)(nil)
)
