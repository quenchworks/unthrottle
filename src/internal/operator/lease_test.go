package operator

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// With --leader-elect the operator only reconciles once it holds the Lease, and gives it up on shutdown so the
// next replica takes over without waiting out the lease.
func TestLeaderElection(t *testing.T) {
	kube := fake.NewClientset()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := Config{Listen: "127.0.0.1:0", Interval: time.Hour, Window: time.Minute, Threshold: 0.05,
		AgentNamespace: "ut", AgentSelector: "x", LeaderElect: true, LeaseNamespace: "ut", LeaseName: "unthrottle-operator", Identity: "pod-a"}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, kube, nil) }()
	for {
		l, err := kube.CoordinationV1().Leases("ut").Get(ctx, "unthrottle-operator", metav1.GetOptions{})
		if err == nil && l.Spec.HolderIdentity != nil && *l.Spec.HolderIdentity == "pod-a" {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("pod-a never took the lease")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run after losing the context: %v", err)
	}
	l, err := kube.CoordinationV1().Leases("ut").Get(context.Background(), "unthrottle-operator", metav1.GetOptions{})
	if err != nil || (l.Spec.HolderIdentity != nil && *l.Spec.HolderIdentity != "") {
		t.Fatalf("lease not released on shutdown: %+v %v", l.Spec, err)
	}
}
