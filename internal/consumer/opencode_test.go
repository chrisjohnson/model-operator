package consumer

import (
	"encoding/json"
	"testing"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

func TestOpenCode(t *testing.T) {
	m := mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense")
	m.Spec.Serving.Modalities = &v1alpha1.Modalities{Input: []v1alpha1.Modality{"text", "image"}, Output: []v1alpha1.Modality{"text"}}
	m.Spec.Serving.Capabilities = v1alpha1.Capabilities{Reasoning: true, ToolCalls: true}
	m.Spec.Serving.ContextTokens, m.Spec.Serving.MaxOutputTokens = 524288, 32768
	stopped := mdl("gilded-lotus", "default", 1, v1alpha1.StateStopped, false)
	raw, err := OpenCode(Build(nil, []v1alpha1.Model{m, stopped}), OpenCodeOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Provider map[string]struct {
			Name    string
			Env     []string
			Options map[string]string
			Models  map[string]struct {
				ID         string
				Attachment bool
				Reasoning  bool
				ToolCall   bool `json:"tool_call"`
				Limit      map[string]int64
				Modalities map[string][]string
			}
		}
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Provider) != 1 {
		t.Fatalf("a stopped model's hardware must not appear: %s", raw)
	}
	e := got.Provider["mana-vault"].Models["default"]
	if e.ID != "mana-vault/default" || !e.Attachment || !e.Reasoning || !e.ToolCall || e.Limit["context"] != 524288 || e.Limit["output"] != 32768 {
		t.Errorf("model = %+v", e)
	}
	if got.Provider["mana-vault"].Options["baseURL"] != "https://models.example/v1" || got.Provider["mana-vault"].Env[0] != "KEY" {
		t.Errorf("provider = %+v", got.Provider["mana-vault"])
	}
}
