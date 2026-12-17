package engine

import (
	"os"
	"reflect"
	"testing"

	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// The Model that replaces apps/qwen4-35b must render to exactly the radiance config that runs today. testdata/qwen4-radiance.yaml
// is a copy of apps/qwen4-35b/helm/radiance-config.yaml; when the live file changes (context, slots, tuning), copy it again and
// this test says what the Model has to say.
func TestQwen4MigrationParity(t *testing.T) {
	raw, err := os.ReadFile("testdata/mana-vault-default.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var m v1alpha1.Model
	if err := yaml.UnmarshalStrict(raw, &m); err != nil {
		t.Fatal(err)
	}
	out, err := Radiance{}.Render(&m)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/qwen4-radiance.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var got, live map[string]any
	if err := yaml.Unmarshal([]byte(out.Files["radiance.yaml"]), &got); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(want, &live); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, live) {
		g, _ := yaml.Marshal(got)
		l, _ := yaml.Marshal(live)
		t.Errorf("the Model does not render to the live radiance config.\n--- rendered\n%s\n--- live\n%s", g, l)
	}
}
