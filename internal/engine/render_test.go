package engine

import (
	"os"
	"reflect"
	"testing"

	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// TestGenericRendererRadianceParity is the Phase B gate: the generic (data-driven) renderer must produce EXACTLY what
// the compiled Radiance adapter produces for mana-vault-default — same radiance.yaml, same args, same env, same
// health/metrics — so switching the live Model from `engine: radiance` to the generic form is a no-op at the
// Deployment level. If this fails, the live Model must not be switched (Phase C).
func TestGenericRendererRadianceParity(t *testing.T) {
	// The compiled-adapter output (what runs today).
	legacyRaw, err := os.ReadFile("testdata/mana-vault-default.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var legacy v1alpha1.Model
	if err := yaml.UnmarshalStrict(legacyRaw, &legacy); err != nil {
		t.Fatal(err)
	}
	want, err := Radiance{}.Render(&legacy)
	if err != nil {
		t.Fatal(err)
	}

	// The generic renderer's output for the data-driven form of the same Model.
	genericRaw, err := os.ReadFile("testdata/mana-vault-default-generic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var generic v1alpha1.Model
	if err := yaml.UnmarshalStrict(genericRaw, &generic); err != nil {
		t.Fatal(err)
	}
	got, err := Render(&generic)
	if err != nil {
		t.Fatal(err)
	}

	// 1. the rendered radiance.yaml must parse to the same structure as the compiled adapter's.
	var gotYAML, wantYAML map[string]any
	if err := yaml.Unmarshal([]byte(got.Files["radiance.yaml"]), &gotYAML); err != nil {
		t.Fatalf("rendered radiance.yaml does not parse: %v\n%s", err, got.Files["radiance.yaml"])
	}
	if err := yaml.Unmarshal([]byte(want.Files["radiance.yaml"]), &wantYAML); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotYAML, wantYAML) {
		g, _ := yaml.Marshal(gotYAML)
		w, _ := yaml.Marshal(wantYAML)
		t.Errorf("generic radiance.yaml != compiled radiance.yaml.\n--- generic\n%s\n--- compiled\n%s", g, w)
	}

	// 2. the whole Output must match: args, env, command, health, metrics.
	if !reflect.DeepEqual(got.Args, want.Args) {
		t.Errorf("args differ:\n generic %v\n compiled %v", got.Args, want.Args)
	}
	if !reflect.DeepEqual(got.Command, want.Command) {
		t.Errorf("command differ:\n generic %v\n compiled %v", got.Command, want.Command)
	}
	if !reflect.DeepEqual(got.Env, want.Env) {
		t.Errorf("env differ:\n generic %+v\n compiled %+v", got.Env, want.Env)
	}
	if got.HealthPath != want.HealthPath || got.MetricsPath != want.MetricsPath {
		t.Errorf("probe paths differ: generic %q/%q compiled %q/%q", got.HealthPath, got.MetricsPath, want.HealthPath, want.MetricsPath)
	}

	// 3. and the rendered file must equal the live config the migration test pins (qwen4-radiance.yaml).
	live, err := os.ReadFile("testdata/qwen4-radiance.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var liveYAML map[string]any
	if err := yaml.Unmarshal(live, &liveYAML); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotYAML, liveYAML) {
		g, _ := yaml.Marshal(gotYAML)
		l, _ := yaml.Marshal(liveYAML)
		t.Errorf("generic radiance.yaml != live qwen4-radiance.yaml.\n--- generic\n%s\n--- live\n%s", g, l)
	}
}

// TestRenderPlaceholderErrors checks the loud-failure discipline: an unknown placeholder must error, not silently
// render empty (a typo'd config has to fail the reconcile, like the radiance adapter's ngram-placement: ram).
func TestRenderPlaceholderErrors(t *testing.T) {
	m := &v1alpha1.Model{}
	m.Spec.Hardware = "hw"
	m.Spec.Name = "default"
	m.Spec.Serving = v1alpha1.ServingSpec{ContextTokens: 1, MaxOutputTokens: 1, MaxConcurrentSlots: 1}
	m.Spec.Runtime.Image = "img"
	m.Spec.Runtime.Command = []string{"run", "{{ .Bogus }}"}
	if _, err := Render(m); err == nil {
		t.Error("expected an error for an unknown placeholder {{ .Bogus }}, got nil")
	}
	// a stray {{ that is not a placeholder must not pass through silently either
	m.Spec.Runtime.Command = []string{"run", "{{ oops }}"}
	if _, err := Render(m); err == nil {
		t.Error("expected an error for a stray {{, got nil")
	}
}
