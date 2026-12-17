package engine

import (
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

func model() *v1alpha1.Model {
	return &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "mana-vault-default", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			Hardware: "mana-vault", Name: "default",
			Serving: v1alpha1.ServingSpec{ContextTokens: 524288, MaxOutputTokens: 32768, MaxConcurrentSlots: 2},
			Runtime: v1alpha1.RuntimeSpec{
				Engine: "radiance", Image: "x",
				Config: &apiextensionsv1.JSON{Raw: []byte(`{"memory":{"gpu-headroom-mib":768},"models":{"mana-vault-default":{"max-num-seqs":99,"tp":1}}}`)},
			},
			Artifacts: []v1alpha1.ArtifactSpec{{
				Name: "weights", SHA256: strings.Repeat("a", 64), SizeBytes: 1,
				Source: v1alpha1.ArtifactSource{HuggingFace: &v1alpha1.HuggingFaceSource{Repo: "o/r", Revision: strings.Repeat("b", 40), Path: "m.rad"}},
			}},
		},
	}
}

func TestRadianceServingWinsOverConfig(t *testing.T) {
	out, err := Radiance{}.Render(model())
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]map[string]any
	if err := yaml.Unmarshal([]byte(out.Files["radiance.yaml"]), &got); err != nil {
		t.Fatal(err)
	}
	e := got["models"]["mana-vault-default"].(map[string]any)
	if e["max-model-len"].(float64) != 524288 {
		t.Errorf("max-model-len = %v", e["max-model-len"])
	}
	if e["max-num-seqs"].(float64) != 2 { // the config said 99; serving decides
		t.Errorf("max-num-seqs = %v, want 2", e["max-num-seqs"])
	}
	if e["tp"].(float64) != 1 { // untouched engine-native keys survive
		t.Errorf("tp = %v", e["tp"])
	}
	if e["model"] != "/models/m.rad" {
		t.Errorf("model = %v", e["model"])
	}
	if got["memory"]["gpu-headroom-mib"].(float64) != 768 {
		t.Errorf("memory not preserved: %v", got["memory"])
	}
	if got["server"]["port"].(float64) != 8080 {
		t.Errorf("server.port = %v", got["server"]["port"])
	}
}

func TestRadianceDeterministic(t *testing.T) {
	a, _ := Radiance{}.Render(model())
	b, _ := Radiance{}.Render(model())
	if a.Files["radiance.yaml"] != b.Files["radiance.yaml"] {
		t.Fatal("rendering is not deterministic")
	}
}

func TestModelArtifact(t *testing.T) {
	m := model()
	m.Spec.Runtime.ModelArtifact = "nope"
	if _, err := ModelFile(m); err == nil {
		t.Fatal("expected error for unknown modelArtifact")
	}
	m.Spec.Artifacts = nil
	m.Spec.Runtime.ModelArtifact = ""
	if _, err := ModelFile(m); err == nil {
		t.Fatal("expected error for no artifacts")
	}
}

func TestFor(t *testing.T) {
	if _, err := For("radiance"); err != nil {
		t.Fatal(err)
	}
	if _, err := For("fake"); err != nil {
		t.Fatal(err)
	}
	if _, err := For("vllm"); err == nil {
		t.Fatal("unknown engine accepted")
	}
}
