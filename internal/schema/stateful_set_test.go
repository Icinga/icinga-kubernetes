package schema

import (
	"testing"

	kappsv1 "k8s.io/api/apps/v1"
)

func TestStatefulSetIcingaState(t *testing.T) {
	tests := []struct {
		name      string
		desired   int32
		available int32
		want      IcingaState
		reason    string
	}{
		{"scaled to zero", 0, 0, Ok, "StatefulSet default/db is scaled to zero."},
		{"none available", 2, 0, Critical, "StatefulSet default/db has no replica available from 2 desired."},
		{"partially available", 2, 1, Warning, "StatefulSet default/db only has 1 out of 2 desired replicas available."},
		{"all available", 2, 2, Ok, "StatefulSet default/db has all 2 desired replicas available."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statefulSet := &kappsv1.StatefulSet{
				Namespace: "default",
				Name:      "db",
				UID:       "stateful-set-uid",
				Spec:      kappsv1.StatefulSetSpec{Replicas: new(tt.desired)},
				Status: kappsv1.StatefulSetStatus{
					Replicas:          tt.available,
					ReadyReplicas:     tt.available,
					AvailableReplicas: tt.available,
				},
			}

			s := NewStatefulSet().(*StatefulSet)
			s.Obtain(statefulSet, EnsureUUID("cluster-uid"))

			if s.IcingaState != tt.want || string(s.IcingaStateReason) != tt.reason {
				t.Errorf("IcingaState = %s (%q), want %s (%q)", s.IcingaState, s.IcingaStateReason, tt.want, tt.reason)
			}
		})
	}
}
