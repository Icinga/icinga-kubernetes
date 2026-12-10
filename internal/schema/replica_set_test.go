package schema

import (
	"testing"

	kappsv1 "k8s.io/api/apps/v1"
)

func TestReplicaSetIcingaState(t *testing.T) {
	tests := []struct {
		name      string
		desired   int32
		available int32
		want      IcingaState
		reason    string
	}{
		{"scaled to zero", 0, 0, Ok, "ReplicaSet default/web-7d9f8b6c5d is scaled to zero."},
		{"none available", 3, 0, Critical, "ReplicaSet default/web-7d9f8b6c5d has no replica available from 3 desired."},
		{"partially available", 3, 1, Warning, "ReplicaSet default/web-7d9f8b6c5d only has 1 out of 3 desired replicas available."},
		{"all available", 3, 3, Ok, "ReplicaSet default/web-7d9f8b6c5d has all 3 desired replicas available."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			replicaSet := &kappsv1.ReplicaSet{
				Namespace: "default",
				Name:      "web-7d9f8b6c5d",
				UID:       "replica-set-uid",
				Spec:      kappsv1.ReplicaSetSpec{Replicas: new(tt.desired)},
				Status: kappsv1.ReplicaSetStatus{
					Replicas:             tt.available,
					FullyLabeledReplicas: tt.available,
					ReadyReplicas:        tt.available,
					AvailableReplicas:    tt.available,
				},
			}

			r := NewReplicaSet().(*ReplicaSet)
			r.Obtain(replicaSet, EnsureUUID("cluster-uid"))

			if r.IcingaState != tt.want || r.IcingaStateReason != tt.reason {
				t.Errorf("IcingaState = %s (%q), want %s (%q)", r.IcingaState, r.IcingaStateReason, tt.want, tt.reason)
			}
		})
	}
}
