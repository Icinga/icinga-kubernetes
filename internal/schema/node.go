package schema

import (
	"fmt"
	"net"
	"strings"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/notifications/event"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/pkg/errors"
	kcorev1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	knet "k8s.io/utils/net"
)

type Node struct {
	Meta
	PodCIDR                 string
	NumIps                  int64
	Unschedulable           types.Bool
	Ready                   types.Bool
	CpuCapacity             int64
	CpuAllocatable          int64
	MemoryCapacity          int64
	MemoryAllocatable       int64
	PodCapacity             int64
	Yaml                    string
	Roles                   string
	MachineId               Text
	SystemUUID              Text
	BootId                  Text
	KernelVersion           Text
	OsImage                 Text
	OperatingSystem         Text
	Architecture            Text
	ContainerRuntimeVersion Text
	KubeletVersion          Text
	KubeProxyVersion        Text
	IcingaState             IcingaState
	IcingaStateReason       Text
	Conditions              []NodeCondition `db:"-"`
	Volumes                 []NodeVolume    `db:"-"`
	Labels                  []Label         `db:"-"`
	Annotations             []Annotation    `db:"-"`
}

type NodeCondition struct {
	kdatabase.EntityStub
	NodeUuid       types.UUID
	Type           string
	Status         ConditionStatus
	LastHeartbeat  types.UnixMilli
	LastTransition types.UnixMilli
	Reason         Text
	Message        Text
}

func (n NodeCondition) ID() database.ID {
	return compoundId{id: n.NodeUuid.String() + n.Type}
}

type NodeVolume struct {
	kdatabase.EntityStub
	NodeUuid   types.UUID
	Name       kcorev1.UniqueVolumeName
	DevicePath Text
	Mounted    types.Bool
}

func (n NodeVolume) ID() database.ID {
	return compoundId{id: n.NodeUuid.String() + string(n.Name)}
}

func NewNode() Resource {
	return &Node{}
}

func (n *Node) Obtain(k8s kmetav1.Object, clusterUuid types.UUID) {
	n.ObtainMeta(k8s, clusterUuid)

	node := k8s.(*kcorev1.Node)

	n.PodCIDR = node.Spec.PodCIDR
	if n.PodCIDR != "" {
		_, cidr, err := net.ParseCIDR(n.PodCIDR)
		if err != nil {
			panic(errors.Wrapf(err, "failed to parse CIDR %s", n.PodCIDR))
		}
		n.NumIps = knet.RangeSize(cidr) - 2
	}
	n.Unschedulable = types.MakeBool(node.Spec.Unschedulable)
	n.Ready = types.MakeBool(getNodeConditionStatus(node, kcorev1.NodeReady))
	n.CpuCapacity = node.Status.Capacity.Cpu().MilliValue()
	n.CpuAllocatable = node.Status.Allocatable.Cpu().MilliValue()
	n.MemoryCapacity = node.Status.Capacity.Memory().MilliValue()
	n.MemoryAllocatable = node.Status.Allocatable.Memory().MilliValue()
	n.PodCapacity = node.Status.Allocatable.Pods().Value()
	n.MachineId = Text(node.Status.NodeInfo.MachineID)
	n.SystemUUID = Text(node.Status.NodeInfo.SystemUUID)
	n.BootId = Text(node.Status.NodeInfo.BootID)
	n.KernelVersion = Text(node.Status.NodeInfo.KernelVersion)
	n.OsImage = Text(node.Status.NodeInfo.OSImage)
	n.OperatingSystem = Text(node.Status.NodeInfo.OperatingSystem)
	n.Architecture = Text(node.Status.NodeInfo.Architecture)
	n.ContainerRuntimeVersion = Text(node.Status.NodeInfo.ContainerRuntimeVersion)
	n.KubeletVersion = Text(node.Status.NodeInfo.KubeletVersion)
	n.KubeProxyVersion = Text(node.Status.NodeInfo.KubeProxyVersion) //nolint:staticcheck // deprecated

	var roles []string
	for labelName, labelValue := range node.Labels {
		if strings.Contains(labelName, "node-role") {
			if _, role, ok := strings.Cut(labelName, "/"); ok {
				roles = append(roles, role)
			} else if labelValue != "" {
				roles = append(roles, labelValue)
			}
		}
	}
	n.Roles = strings.Join(roles, ", ")

	icingaState, icingaStateReason := n.getIcingaState(node)
	n.IcingaState, n.IcingaStateReason = icingaState, Text(icingaStateReason)

	for _, condition := range node.Status.Conditions {
		n.Conditions = append(n.Conditions, NodeCondition{
			NodeUuid:       n.Uuid,
			Type:           string(condition.Type),
			Status:         ConditionStatus(condition.Status),
			LastHeartbeat:  types.UnixMilli(condition.LastHeartbeatTime.Time),
			LastTransition: types.UnixMilli(condition.LastTransitionTime.Time),
			Reason:         Text(condition.Reason),
			Message:        Text(condition.Message),
		})
	}

	volumesMounted := make(map[kcorev1.UniqueVolumeName]struct{}, len(node.Status.VolumesInUse))
	for _, name := range node.Status.VolumesInUse {
		volumesMounted[name] = struct{}{}
	}

	for _, volume := range node.Status.VolumesAttached {
		_, mounted := volumesMounted[volume.Name]
		n.Volumes = append(n.Volumes, NodeVolume{
			NodeUuid:   n.Uuid,
			Name:       volume.Name,
			DevicePath: Text(volume.DevicePath),
			Mounted:    types.MakeBool(mounted),
		})
	}

	for labelName, labelValue := range node.Labels {
		labelUuid := NewUUID(n.Uuid, strings.ToLower(labelName+":"+labelValue))
		n.Labels = append(n.Labels, Label{
			Uuid:         labelUuid,
			ResourceUuid: n.Uuid,
			Name:         labelName,
			Value:        labelValue,
		})
	}

	n.Yaml = MarshalYaml(node)

	for annotationName, annotationValue := range node.Annotations {
		annotationUuid := NewUUID(n.Uuid, strings.ToLower(annotationName+":"+annotationValue))
		n.Annotations = append(n.Annotations, Annotation{
			Uuid:         annotationUuid,
			ResourceUuid: n.Uuid,
			Name:         annotationName,
			Value:        []byte(annotationValue),
		})
	}
}

func (n *Node) MarshalEvent() *event.Event {
	return &event.Event{
		Name: n.Name,
		URL:  fmt.Sprintf("kubernetes/node?id=%s", n.Uuid),
		Tags: map[string]string{
			"uuid":         n.Uuid.String(),
			"cluster_uuid": n.ClusterUuid.String(),
			"name":         n.Name,
			"resource":     "node",
		},
		Severity: n.IcingaState.ToSeverity(),
		Message:  string(n.IcingaStateReason),
		Incident: types.MakeBool(true),
		Relations: map[string]any{
			"object": map[string]any{
				"kind":   "node",
				"name":   n.Name,
				"labels": LabelsToMap(n.Labels),
			},
			"owners": nil, // Nodes don't have any owners.
			"node": map[string]any{
				"name": n.Name,
			},
		},
	}
}

func (n *Node) getIcingaState(node *kcorev1.Node) (IcingaState, string) {
	// if node.Status.Phase == kcorev1.NodePending {
	//	return Pending, fmt.Sprintf("Node %s is pending.", node.Name)
	// }
	//
	// if node.Status.Phase == kcorev1.NodeTerminated {
	//	return Ok, fmt.Sprintf("Node %s is terminated.", node.Name)
	// }

	var state IcingaState
	var reason []string

	for _, condition := range node.Status.Conditions {
		switch condition.Type {
		case kcorev1.NodeDiskPressure:
			if condition.Status == kcorev1.ConditionTrue {
				state = Critical
				reason = append(reason, fmt.Sprintf("Node %s is running out of disk space", node.Name))
			}
		case kcorev1.NodeMemoryPressure:
			if condition.Status == kcorev1.ConditionTrue {
				state = Critical
				reason = append(reason, fmt.Sprintf("Node %s is running out of available memory", node.Name))
			}
		case kcorev1.NodePIDPressure:
			if condition.Status == kcorev1.ConditionTrue {
				state = Critical
				reason = append(reason, fmt.Sprintf("Node %s is running out of process IDs", node.Name))
			}
		case kcorev1.NodeNetworkUnavailable:
			if condition.Status == kcorev1.ConditionTrue {
				state = Critical
				reason = append(reason, fmt.Sprintf("Node %s network is not correctly configured", node.Name))
			}
		case kcorev1.NodeReady:
			switch condition.Status {
			case kcorev1.ConditionFalse:
				state = Critical
				reason = append(reason, fmt.Sprintf("Node %s has 'NodeReady' condition 'false'", node.Name))
			case kcorev1.ConditionUnknown:
				state = max(state, Unknown)
				reason = append(reason, fmt.Sprintf("Node %s has 'NodeReady' condition 'unknown'", node.Name))
			}
		}
	}

	if state != Ok {
		return state, strings.Join(reason, ". ") + "."
	}

	return Ok, fmt.Sprintf("Node %s is ok.", node.Name)
}

func (n *Node) Relations() []kdatabase.Relation {
	fk := kdatabase.WithForeignKey("node_uuid")

	return []kdatabase.Relation{
		kdatabase.HasMany(n.Conditions, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(n.Volumes, fk, kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(n.Labels, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),
		kdatabase.HasMany(n.Annotations, kdatabase.WithForeignKey("resource_uuid"), kdatabase.WithReplaceOnUpsert()),

		// Delete-only relations.
		kdatabase.HasMany([]Favorite(nil), kdatabase.WithForeignKey("resource_uuid")),
		kdatabase.HasMany([]PrometheusNodeMetric(nil), fk),
	}
}

func getNodeConditionStatus(node *kcorev1.Node, conditionType kcorev1.NodeConditionType) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == conditionType && condition.Status == kcorev1.ConditionTrue {
			return true
		}
	}

	return false
}
