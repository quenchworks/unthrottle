package operator

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func vpa(name, kind, target, mode string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "autoscaling.k8s.io/v1", "kind": "VerticalPodAutoscaler",
		"metadata": map[string]any{"name": name, "namespace": "ns"},
		"spec":     map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": kind, "name": target}},
	}}
	if mode != "" {
		_ = unstructured.SetNestedField(u.Object, mode, "spec", "updatePolicy", "updateMode")
	}
	return u
}

// A VPA that updates pods owns their CPU; one in Off or Initial mode only recommends, so it does not count.
func TestVPAFor(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "autoscaling.k8s.io", Version: "v1", Resource: "verticalpodautoscalers"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "VerticalPodAutoscalerList"},
		vpa("web-vpa", "Deployment", "web", ""), vpa("api-vpa", "Deployment", "api", "Off"), vpa("db-vpa", "StatefulSet", "db", "Recreate"))
	o := &operator{dyn: dyn}
	cases := map[workloadKey]string{
		{Namespace: "ns", Kind: "Deployment", Name: "web"}: "web-vpa",
		{Namespace: "ns", Kind: "Deployment", Name: "api"}: "",
		{Namespace: "ns", Kind: "StatefulSet", Name: "db"}: "db-vpa",
		{Namespace: "ns", Kind: "Deployment", Name: "db"}:  "",
	}
	for wk, want := range cases {
		if got := o.vpaFor(context.Background(), wk, map[string][]unstructured.Unstructured{}); got != want {
			t.Errorf("%v: got %q, want %q", wk, got, want)
		}
	}
	none := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "VerticalPodAutoscalerList"})
	none.PrependReactor("list", "verticalpodautoscalers", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(gvr.GroupResource(), "")
	})
	if got := (&operator{dyn: none}).vpaFor(context.Background(), workloadKey{Namespace: "ns", Kind: "Deployment", Name: "web"}, map[string][]unstructured.Unstructured{}); got != "" {
		t.Errorf("no VPA CRD: got %q", got)
	}
}
