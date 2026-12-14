package schema

import (
	"fmt"
	"strings"
	"time"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/notifications/event"
	"github.com/icinga/icinga-go-library/strcase"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	kcorev1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ktypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

type PodFactory struct {
	clientset *kubernetes.Clientset
}

type Pod struct {
	Meta
	NodeName          types.String
	NominatedNodeName types.String
	Ip                types.String
	Phase             string
	IcingaState       IcingaState
	IcingaStateReason Text
	CpuLimits         types.Int
	CpuRequests       types.Int
	MemoryLimits      types.Int
	MemoryRequests    types.Int
	Reason            types.String
	Message           types.String
	Qos               types.String
	RestartPolicy     string
	Yaml              string
	Conditions        []PodCondition      `db:"-"`
	Containers        []*Container        `db:"-"`
	InitContainers    []*InitContainer    `db:"-"`
	SidecarContainers []*SidecarContainer `db:"-"`
	Owners            []PodOwner          `db:"-"`
	Labels            []Label             `db:"-"`
	Annotations       []Annotation        `db:"-"`
	Pvcs              []PodPvc            `db:"-"`
	Volumes           []PodVolume         `db:"-"`
	factory           *PodFactory
}

type PodYaml struct {
	PodId      types.Binary
	Kind       string
	ApiVersion string
	YamlData   string
}

type PodCondition struct {
	kdatabase.EntityStub
	PodUuid        types.UUID
	Type           string
	Status         ConditionStatus
	LastProbe      types.UnixMilli
	LastTransition types.UnixMilli
	Reason         Text
	Message        Text
}

func (p PodCondition) ID() database.ID {
	return compoundId{id: p.PodUuid.String() + p.Type}
}

type PodOwner struct {
	kdatabase.EntityStub
	PodUuid            types.UUID
	OwnerUuid          types.UUID
	Kind               Text
	Name               Text
	Uid                ktypes.UID
	Controller         types.Bool
	BlockOwnerDeletion types.Bool
}

func (p PodOwner) ID() database.ID {
	return compoundId{id: p.PodUuid.String() + p.OwnerUuid.String()}
}

// ownerRef implements the ownerReference interface.
func (p PodOwner) ownerRef() (string, string) { return string(p.Kind), string(p.Name) }

type PodVolume struct {
	kdatabase.EntityStub
	PodUuid    types.UUID
	VolumeName string
	Type       string
	Source     string
}

func (p PodVolume) ID() database.ID {
	return compoundId{id: p.PodUuid.String() + p.VolumeName}
}

type PodPvc struct {
	kdatabase.EntityStub
	PodUuid    types.UUID
	VolumeName string
	ClaimName  string
	ReadOnly   types.Bool
}

func (p PodPvc) ID() database.ID {
	// Both names vary in length, so separate them with a character neither can
	// hold. Otherwise two different rows can have the same ID.
	return compoundId{id: p.PodUuid.String() + p.VolumeName + "/" + p.ClaimName}
}

func NewPodFactory(clientset *kubernetes.Clientset) *PodFactory {
	return &PodFactory{
		clientset: clientset,
	}
}

func (f *PodFactory) New() Resource {
	return &Pod{factory: f}
}

func (p *Pod) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	p.ObtainMeta(k8s, clusterUuid)

	pod := k8s.(*kcorev1.Pod)

	p.NodeName = types.MakeString(pod.Spec.NodeName, types.TransformEmptyStringToNull)
	p.NominatedNodeName = types.MakeString(pod.Status.NominatedNodeName, types.TransformEmptyStringToNull)
	p.Ip = types.MakeString(pod.Status.PodIP, types.TransformEmptyStringToNull)
	p.Phase = string(pod.Status.Phase)
	p.Reason = types.MakeString(pod.Status.Reason, types.TransformEmptyStringToNull)
	p.Message = types.MakeString(pod.Status.Message, types.TransformEmptyStringToNull)
	p.RestartPolicy = string(pod.Spec.RestartPolicy)
	p.Qos = types.MakeString(string(pod.Status.QOSClass), types.TransformEmptyStringToNull)

	for _, condition := range pod.Status.Conditions {
		p.Conditions = append(p.Conditions, PodCondition{
			PodUuid:        p.Uuid,
			Type:           string(condition.Type),
			Status:         ConditionStatus(condition.Status),
			LastProbe:      types.UnixMilli(condition.LastProbeTime.Time),
			LastTransition: types.UnixMilli(condition.LastTransitionTime.Time),
			Reason:         Text(condition.Reason),
			Message:        Text(condition.Message),
		})
	}

	p.Containers = NewContainers[Container](p, pod.Spec.Containers, pod.Status.ContainerStatuses, NewContainer)
	p.InitContainers = NewContainers[InitContainer](p, pod.Spec.InitContainers, pod.Status.InitContainerStatuses, NewInitContainer)
	p.SidecarContainers = NewContainers[SidecarContainer](p, pod.Spec.InitContainers, pod.Status.InitContainerStatuses, NewSidecarContainer)

	icingaState, icingaStateReason := p.getIcingaState(pod)
	p.IcingaState, p.IcingaStateReason = icingaState, Text(icingaStateReason)

	for _, container := range pod.Spec.Containers {
		if !container.Resources.Limits.Cpu().IsZero() {
			p.CpuLimits = types.MakeInt(p.CpuLimits.Int64 + container.Resources.Limits.Cpu().MilliValue())
		}

		if !container.Resources.Requests.Cpu().IsZero() {
			p.CpuRequests = types.MakeInt(p.CpuRequests.Int64 + container.Resources.Requests.Cpu().MilliValue())
		}

		if !container.Resources.Limits.Memory().IsZero() {
			p.MemoryLimits = types.MakeInt(p.MemoryLimits.Int64 + container.Resources.Limits.Memory().MilliValue())
		}

		if !container.Resources.Requests.Memory().IsZero() {
			p.MemoryRequests = types.MakeInt(p.MemoryRequests.Int64 + container.Resources.Requests.Memory().MilliValue())
		}
	}

	// https://kubernetes.io/docs/concepts/workloads/pods/init-containers/#resources
	for _, container := range pod.Spec.InitContainers {
		// Init container must complete successfully before the next one starts,
		// so we don't have to sum their resources.
		if !container.Resources.Limits.Cpu().IsZero() {
			p.CpuLimits = types.MakeInt(MaxInt(p.CpuLimits.Int64, container.Resources.Limits.Cpu().MilliValue()))
		}

		if !container.Resources.Requests.Cpu().IsZero() {
			p.CpuRequests = types.MakeInt(MaxInt(p.CpuRequests.Int64, container.Resources.Requests.Cpu().MilliValue()))
		}

		if !container.Resources.Limits.Memory().IsZero() {
			p.MemoryLimits = types.MakeInt(MaxInt(p.MemoryLimits.Int64, container.Resources.Limits.Memory().MilliValue()))
		}

		if !container.Resources.Requests.Memory().IsZero() {
			p.MemoryRequests = types.MakeInt(MaxInt(p.MemoryRequests.Int64, container.Resources.Requests.Memory().MilliValue()))
		}
	}

	for labelName, labelValue := range pod.Labels {
		labelUuid := NewUUID(p.Uuid, strings.ToLower(labelName+":"+labelValue))
		p.Labels = append(p.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: p.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	for annotationName, annotationValue := range pod.Annotations {
		annotationUuid := NewUUID(p.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		p.Annotations = append(p.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: p.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}

	for _, ownerReference := range pod.OwnerReferences {
		var blockOwnerDeletion, controller bool
		if ownerReference.BlockOwnerDeletion != nil {
			blockOwnerDeletion = *ownerReference.BlockOwnerDeletion
		}
		if ownerReference.Controller != nil {
			controller = *ownerReference.Controller
		}
		p.Owners = append(p.Owners, PodOwner{
			PodUuid:            p.Uuid,
			OwnerUuid:          EnsureUUID(ownerReference.UID),
			Kind:               Text(strcase.Snake(ownerReference.Kind)),
			Name:               Text(ownerReference.Name),
			Uid:                ownerReference.UID,
			BlockOwnerDeletion: types.MakeBool(blockOwnerDeletion),
			Controller:         types.MakeBool(controller),
		})
	}

	for _, volume := range pod.Spec.Volumes {
		if volume.PersistentVolumeClaim != nil {
			p.Pvcs = append(p.Pvcs, PodPvc{
				PodUuid:    p.Uuid,
				VolumeName: volume.Name,
				ClaimName:  volume.PersistentVolumeClaim.ClaimName,
				ReadOnly:   types.MakeBool(volume.PersistentVolumeClaim.ReadOnly),
			})
		} else {
			t, source, err := MarshalFirstNonNilStructFieldToJSON(volume.VolumeSource)
			if err != nil {
				panic(err)
			}

			p.Volumes = append(p.Volumes, PodVolume{
				PodUuid:    p.Uuid,
				VolumeName: volume.Name,
				Type:       t,
				Source:     source,
			})
		}
	}

	p.Yaml = MarshalYaml(pod)
}

func (p *Pod) MarshalEvent() *event.Event {
	var node map[string]any
	if p.NodeName.Valid {
		node = map[string]any{
			"name": p.NodeName.String,
		}
	}

	return &event.Event{
		Name: p.Namespace + ": " + p.Name,
		URL:  fmt.Sprintf("kubernetes/pod?id=%s", p.Uuid),
		Tags: map[string]string{
			"uuid":         p.Uuid.String(),
			"cluster_uuid": p.ClusterUuid.String(),
			"name":         p.Name,
			"namespace":    p.Namespace,
			"resource":     "pod",
		},
		Severity: p.IcingaState.ToSeverity(),
		Message:  string(p.IcingaStateReason),
		Incident: types.MakeBool(true),
		Relations: map[string]any{
			"object": map[string]any{
				"kind":      "pod",
				"name":      p.Name,
				"namespace": p.Namespace,
				"labels":    LabelsToMap(p.Labels),
			},
			"owners": OwnersToRelation(p.Owners),
			"node":   node,
		},
	}
}

func (p *Pod) getIcingaState(pod *kcorev1.Pod) (IcingaState, string) {
	if pod.Status.Reason == "NodeLost" {
		return Unknown, fmt.Sprintf(
			"Pod %s/%s is unknown as the node which was running the pod is unresponsive.", pod.Namespace, pod.Name)
	}

	if PodIsShutDown(pod) {
		return Ok, fmt.Sprintf(
			"Pod %s/%s is being deleted at %s.", pod.Namespace, pod.Name, pod.DeletionTimestamp)
	}

	if PodIsEvicted(pod) {
		return Critical, fmt.Sprintf(
			"Pod %s/%s is terminal: %s: %s.", pod.Namespace, pod.Name, pod.Status.Reason, removeTrailingWhitespaceAndFullStop(pod.Status.Message))
	}

	podConditions := make(map[kcorev1.PodConditionType]kcorev1.PodCondition)
	for _, condition := range pod.Status.Conditions {
		podConditions[condition.Type] = condition
	}

	if evicted, ok := podConditions[kcorev1.DisruptionTarget]; ok {
		return Critical, fmt.Sprintf(
			"Pod %s/%s is terminal: %s: %s.", pod.Namespace, pod.Name, evicted.Reason, removeTrailingWhitespaceAndFullStop(evicted.Message))
	}

	if pod.Status.Phase == kcorev1.PodSucceeded {
		return Ok, fmt.Sprintf(
			"Pod %s/%s is succeeded as all its containers have been terminated successfully and"+
				" will not be restarted.",
			pod.Namespace, pod.Name)
	}

	if podConditions[kcorev1.PodScheduled].Status == kcorev1.ConditionFalse {
		return Critical, fmt.Sprintf(
			"Pod %s/%s cannot be scheduled: %s: %s.",
			pod.Namespace,
			pod.Name,
			podConditions[kcorev1.PodScheduled].Reason,
			podConditions[kcorev1.PodScheduled].Message)
	}

	if pod.Status.Phase == kcorev1.PodFailed {
		state, reasons, _ := collectContainerStates(p)

		return state, fmt.Sprintf(
			"Pod %s/%s has failed as all its containers have been terminated and will not be restarted.\n%s",
			pod.Namespace,
			pod.Name,
			reasons)
	}

	if podConditions[kcorev1.PodReadyToStartContainers].Status == kcorev1.ConditionFalse {
		return Critical, fmt.Sprintf(
			"Pod %s/%s is not ready to start containers.", pod.Namespace, pod.Name)
	}

	if podConditions[kcorev1.PodInitialized].Status == kcorev1.ConditionFalse ||
		podConditions[kcorev1.ContainersReady].Status == kcorev1.ConditionFalse ||
		podConditions[kcorev1.PodReady].Status == kcorev1.ConditionFalse {

		state, reasons, _ := collectContainerStates(p)

		return state, fmt.Sprintf("Pod %s/%s is %s.\n%s", pod.Namespace, pod.Name, state, reasons)
	}

	state, reasons, notRunning := collectContainerStates(p)

	return state, fmt.Sprintf(
		"Pod %s/%s is %s with %d out of %d containers running.\n%s",
		pod.Namespace,
		pod.Name,
		state,
		len(p.Containers)+len(p.SidecarContainers)-notRunning,
		len(p.Containers)+len(p.SidecarContainers),
		reasons,
	)
}

func NewContainers[T any](
	p *Pod,
	containers []kcorev1.Container,
	statuses []kcorev1.ContainerStatus,
	factory func(types.UUID, kcorev1.Container, kcorev1.ContainerStatus) *T,
) []*T {
	obtained := make([]*T, 0, len(containers))

	statusesIdx := make(map[string]kcorev1.ContainerStatus, len(containers))
	for _, status := range statuses {
		statusesIdx[status.Name] = status
	}

	for _, container := range containers {
		if c := factory(p.Uuid, container, statusesIdx[container.Name]); c != nil {
			obtained = append(obtained, c)
		}
	}

	return obtained
}

func (p *Pod) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("pod_uuid")

	return []kdatabase.Relation{
		kdatabase.HasMany(p.Conditions, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(p.Containers, fk),
		kdatabase.HasMany(p.InitContainers, fk),
		kdatabase.HasMany(p.SidecarContainers, fk),
		kdatabase.HasMany(p.Owners, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(p.Labels, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(p.Annotations, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(p.Pvcs, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(p.Volumes, fk, kdatabase.WithReplaceOnUpsert()),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
		kdatabase.HasMany([]PrometheusPodMetric(nil), fk),
		kdatabase.HasMany([]ServicePod(nil), fk),
	}
}

// PodIsEvicted returns true if the reported pod status is due to an eviction.
func PodIsEvicted(pod *kcorev1.Pod) bool {
	// Reason is the reason reported back in status.
	const Reason = "Evicted"

	return pod.Status.Phase == kcorev1.PodFailed && pod.Status.Reason == Reason
}

// PodIsShutDown returns true if kubelet is done with the pod, or it was force-deleted.
func PodIsShutDown(pod *kcorev1.Pod) bool {
	// A pod has a deletionTimestamp and a zero deletionGracePeriodSeconds if it:
	// a) has been processed by kubelet and was marked for deletion by the API server:
	//    https://github.com/kubernetes/kubernetes/blob/v1.31.1/pkg/kubelet/status/status_manager.go#L897-L912
	// or
	// b) was force-deleted.
	if pod.DeletionTimestamp != nil && pod.DeletionGracePeriodSeconds != nil {
		if *pod.DeletionGracePeriodSeconds == 0 {
			return true
		}

		now := time.Now()
		deletionTime := pod.DeletionTimestamp.Time
		gracePeriod := time.Duration(*pod.DeletionGracePeriodSeconds) * time.Second
		if now.After(deletionTime.Add(gracePeriod)) {
			// Pod is stuck terminating (e.g. if the node is lost).
			return true
		}
	}

	return false
}

func removeTrailingWhitespaceAndFullStop(input string) string {
	trimmed := strings.TrimSpace(input)

	if strings.HasSuffix(trimmed, ".") {
		return trimmed[:len(trimmed)-1]
	}

	return trimmed
}

// collectContainerStates returns the highest state of all containers of the given pod,
// one reason line per container, and the number of app and sidecar containers that are
// not OK.
func collectContainerStates(pod *Pod) (IcingaState, string, int) {
	state := Ok
	reasons := make([]string, 0, len(pod.Containers)+len(pod.SidecarContainers)+len(pod.InitContainers))
	notRunning := 0

	for _, c := range pod.InitContainers {
		if c.IcingaState != Ok {
			state = max(state, c.IcingaState)
		}

		reasons = append(reasons, fmt.Sprintf(
			"[%s] %s", strings.ToUpper(c.IcingaState.String()), c.IcingaStateReason))
	}

	for _, c := range pod.SidecarContainers {
		if c.IcingaState != Ok {
			state = max(state, c.IcingaState)
			notRunning++
		}

		reasons = append(reasons, fmt.Sprintf(
			"[%s] %s", strings.ToUpper(c.IcingaState.String()), c.IcingaStateReason))
	}

	for _, c := range pod.Containers {
		if c.IcingaState != Ok {
			state = max(state, c.IcingaState)
			notRunning++
		}

		reasons = append(reasons, fmt.Sprintf(
			"[%s] %s", strings.ToUpper(c.IcingaState.String()), c.IcingaStateReason))
	}

	return state, strings.Join(reasons, "\n"), notRunning
}
