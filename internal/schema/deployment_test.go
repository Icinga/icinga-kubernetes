package schema

import (
	"testing"

	kappsv1 "k8s.io/api/apps/v1"
	kcorev1 "k8s.io/api/core/v1"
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

			if d.IcingaState != tt.want || string(d.IcingaStateReason) != tt.reason {
				t.Errorf("IcingaState = %s (%q), want %s (%q)", d.IcingaState, d.IcingaStateReason, tt.want, tt.reason)
			}
		})
	}
}

func TestDeploymentIcingaStateConditions(t *testing.T) {
	const quotaExceeded = `pods "web-7d9f8b6c5d-x2k8q" is forbidden: exceeded quota: compute-resources, ` +
		`requested: limits.cpu=500m, used: limits.cpu=2, limited: limits.cpu=2`

	available := kappsv1.DeploymentCondition{
		Type:    kappsv1.DeploymentAvailable,
		Status:  kcorev1.ConditionTrue,
		Reason:  "MinimumReplicasAvailable",
		Message: "Deployment has minimum availability.",
	}

	tests := []struct {
		name       string
		conditions []kappsv1.DeploymentCondition
		want       IcingaState
		reason     string
	}{
		{
			name: "not available",
			conditions: []kappsv1.DeploymentCondition{{
				Type:    kappsv1.DeploymentAvailable,
				Status:  kcorev1.ConditionFalse,
				Reason:  "MinimumReplicasUnavailable",
				Message: "Deployment does not have minimum availability.",
			}},
			want:   Critical,
			reason: "Deployment default/web is not available: Deployment does not have minimum availability.",
		},
		{
			name: "replica failure",
			conditions: []kappsv1.DeploymentCondition{available, {
				Type:    kappsv1.DeploymentReplicaFailure,
				Status:  kcorev1.ConditionTrue,
				Reason:  "FailedCreate",
				Message: quotaExceeded,
			}},
			want:   Critical,
			reason: "Deployment default/web has replica failure: " + quotaExceeded + ".",
		},
		{
			name: "replica failure cleared",
			conditions: []kappsv1.DeploymentCondition{available, {
				Type:   kappsv1.DeploymentReplicaFailure,
				Status: kcorev1.ConditionFalse,
			}},
			want:   Warning,
			reason: "Deployment default/web only has 2 out of 3 desired replicas available.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deployment := &kappsv1.Deployment{
				Namespace: "default",
				Name:      "web",
				UID:       "deployment-uid",
				Spec: kappsv1.DeploymentSpec{
					Replicas:                new(int32(3)),
					ProgressDeadlineSeconds: new(int32(600)),
				},
				Status: kappsv1.DeploymentStatus{
					Replicas:          2,
					UpdatedReplicas:   2,
					ReadyReplicas:     2,
					AvailableReplicas: 2,
					Conditions:        tt.conditions,
				},
			}

			d := NewDeployment().(*Deployment)
			d.Obtain(deployment, EnsureUUID("cluster-uid"))

			if d.IcingaState != tt.want || string(d.IcingaStateReason) != tt.reason {
				t.Errorf("IcingaState = %s (%q), want %s (%q)", d.IcingaState, d.IcingaStateReason, tt.want, tt.reason)
			}
		})
	}
}
