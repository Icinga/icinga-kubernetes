package schema

import (
	"testing"

	kappsv1 "k8s.io/api/apps/v1"
)

func TestDeploymentIcingaState(t *testing.T) {
	tests := []struct {
		name        string
		desired     int32
		available   int32
		unavailable int32
		want        IcingaState
		reason      string
	}{
		{"scaled to zero", 0, 0, 0, Ok, "Deployment default/web is scaled to zero."},
		{"unavailable replicas", 3, 1, 2, Critical, "Deployment default/web has 2 unavailable replicas."},
		{"partially available", 3, 1, 0, Warning, "Deployment default/web only has 1 out of 3 desired replicas available."},
		{"all available", 3, 3, 0, Ok, "Deployment default/web has all 3 desired replicas available."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deployment := &kappsv1.Deployment{
				Namespace: "default",
				Name:      "web",
				UID:       "deployment-uid",
				Spec: kappsv1.DeploymentSpec{
					Replicas:                new(tt.desired),
					ProgressDeadlineSeconds: new(int32(600)),
				},
				Status: kappsv1.DeploymentStatus{
					Replicas:            tt.available + tt.unavailable,
					UpdatedReplicas:     tt.available + tt.unavailable,
					ReadyReplicas:       tt.available,
					AvailableReplicas:   tt.available,
					UnavailableReplicas: tt.unavailable,
				},
			}

			d := NewDeployment().(*Deployment)
			d.Obtain(deployment, EnsureUUID("cluster-uid"))

			if d.IcingaState != tt.want || d.IcingaStateReason != tt.reason {
				t.Errorf("IcingaState = %s (%q), want %s (%q)", d.IcingaState, d.IcingaStateReason, tt.want, tt.reason)
			}
		})
	}
}
