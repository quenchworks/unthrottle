package policy

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestAdmission(t *testing.T) {
	b, err := Admission([]Fixed{
		{"Deployment", "shop", "api", "app"},
		{"Deployment", "shop", "api", "sidecar"},
		{"StatefulSet", "db", "pg", "postgres"},
	}, "Deny")
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.Split(string(b), "---\n")
	if len(docs) != 2 {
		t.Fatalf("want a policy and a binding:\n%s", b)
	}
	var p struct {
		Kind string
		Spec struct {
			Variables []struct{ Name, Expression string }
		}
	}
	if err := yaml.Unmarshal([]byte(docs[0]), &p); err != nil {
		t.Fatal(err)
	}
	if p.Kind != "ValidatingAdmissionPolicy" || p.Spec.Variables[0].Expression != `{"Deployment/shop/api":["app","sidecar"],"StatefulSet/db/pg":["postgres"]}` {
		t.Fatalf("policy wrong:\n%s", docs[0])
	}
	if !strings.Contains(docs[1], "- Deny") || !strings.Contains(docs[1], "policyName: "+Name) {
		t.Fatalf("binding wrong:\n%s", docs[1])
	}
}
