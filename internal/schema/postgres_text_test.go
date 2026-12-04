package schema

import (
	"strings"
	"testing"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	kcorev1 "k8s.io/api/core/v1"
	keventsv1 "k8s.io/api/events/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestObtainEventDisplayText(t *testing.T) {
	const note = "Error reading volume\x00: accès refusé"
	object := &keventsv1.Event{
		ObjectMeta: kmetav1.ObjectMeta{
			UID:       "551ea7c4-8782-4c0f-a0af-4445d2ec24e2",
			Name:      "worker.mount-failure",
			Namespace: "default",
		},
		Note: note,
		Regarding: kcorev1.ObjectReference{
			Kind: "Pod",
			Name: "worker\x00",
			UID:  "ecbd265c-3a4b-4fcc-96ca-59714105735a",
		},
	}

	var postgres, mysql Event
	postgres.Obtain(object, types.UUID{}, DisplayTextFormatter(database.PostgreSQL))
	mysql.Obtain(object, types.UUID{}, DisplayTextFormatter(database.MySQL))

	if want := "Error reading volume\uFFFD: accès refusé"; postgres.Note != want {
		t.Errorf("PostgreSQL event note = %q, want %q", postgres.Note, want)
	}
	if mysql.Note != note || object.Note != note {
		t.Errorf("MySQL event note = %q and source note = %q, want %q", mysql.Note, object.Note, note)
	}
	if postgres.Yaml != mysql.Yaml || strings.ContainsRune(postgres.Yaml, '\x00') {
		t.Errorf("PostgreSQL YAML = %q, want unchanged text %q", postgres.Yaml, mysql.Yaml)
	}
	if postgres.ReferenceName != "worker\uFFFD" || postgres.ReferenceUuid.String() != string(object.Regarding.UID) {
		t.Errorf("PostgreSQL event reference = %q %s", postgres.ReferenceName, postgres.ReferenceUuid)
	}
}

func TestObtainPodForPostgres(t *testing.T) {
	const message = "Mount failed\x00: volume unavailable"
	const want = "Mount failed\uFFFD: volume unavailable"
	object := &kcorev1.Pod{
		ObjectMeta: kmetav1.ObjectMeta{
			UID:         "97ec2851-78c0-4777-a094-bee957763007",
			Name:        "worker",
			Namespace:   "default",
			Annotations: map[string]string{"example.com/comment": message},
		},
		Spec: kcorev1.PodSpec{
			RestartPolicy: kcorev1.RestartPolicyAlways,
			Containers: []kcorev1.Container{{
				Name:  "worker",
				Image: "example.com/worker:latest",
				VolumeDevices: []kcorev1.VolumeDevice{{
					Name:       "scratch",
					DevicePath: "/dev/scratch\x00",
				}},
			}},
		},
		Status: kcorev1.PodStatus{
			Phase:   kcorev1.PodFailed,
			Reason:  "VolumeMountFailed",
			Message: message,
			Conditions: []kcorev1.PodCondition{{
				Type:    kcorev1.PodReady,
				Status:  kcorev1.ConditionFalse,
				Message: message,
			}},
			ContainerStatuses: []kcorev1.ContainerStatus{{
				Name:  "worker",
				State: kcorev1.ContainerState{Terminated: &kcorev1.ContainerStateTerminated{ExitCode: 1, Message: message}},
			}},
		},
	}

	var pod Pod
	pod.Obtain(object, types.UUID{}, DisplayTextFormatter(database.PostgreSQL))

	if !pod.Message.Valid || pod.Message.String != want {
		t.Errorf("PostgreSQL pod message = %+v, want %q", pod.Message, want)
	}
	if len(pod.Conditions) != 1 || pod.Conditions[0].Message != want {
		t.Errorf("PostgreSQL pod conditions = %+v, want a message of %q", pod.Conditions, want)
	}
	if !strings.Contains(pod.IcingaStateReason, want) ||
		len(pod.Containers) != 1 || !strings.Contains(pod.Containers[0].IcingaStateReason, want) {
		t.Fatalf("expected the pod and its container state reasons to contain %q", want)
	}
	if devices := pod.Containers[0].Devices; len(devices) != 1 || devices[0].Path != "/dev/scratch\uFFFD" {
		t.Errorf("PostgreSQL pod container devices = %+v, want the formatted device path", devices)
	}
	if len(pod.Annotations) != 1 || string(pod.Annotations[0].Value) != message {
		t.Errorf("PostgreSQL pod annotations = %+v, want original bytes %q", pod.Annotations, message)
	}
}
