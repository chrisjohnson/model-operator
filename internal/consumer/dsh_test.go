package consumer

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

const dshTemplate = `# header kept
- id: llm-pi-ai
  config:
    providers:
      # >>> render-dsh providers
      stale:
        models: []
      # <<< render-dsh providers
      cloud:
        displayName: cloud   # kept: not a catalog fact
- id: kanban
  config:
    providers:
      # >>> render-dsh kanban-providers
      - name: stale
      # <<< render-dsh kanban-providers
      - name: cloud
        tier: local
    roles:
      planner: {provider: mana-vault, model: mana-vault/default}
- id: take-a-number
  config:
    queues:
      # >>> render-dsh queues
      # <<< render-dsh queues
- id: subagent-model-selection-settings
  config:
    allowedModels:
      # >>> render-dsh allowed-models
      # <<< render-dsh allowed-models
      - provider: cloud
        model: deepseek-flash
`

func dshCatalog() Catalog {
	m := mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true)
	m.Spec.Serving.Modalities = &v1alpha1.Modalities{Input: []v1alpha1.Modality{"text", "image"}, Output: []v1alpha1.Modality{"text"}}
	m.Spec.Serving.ContextTokens, m.Spec.Serving.MaxOutputTokens = 524288, 32768
	stopped := mdl("gilded-lotus", "default", 1, v1alpha1.StateStopped, false)
	return Build(nil, []v1alpha1.Model{m, stopped})
}

func TestDshReplacesOnlyTheMarkedBlocks(t *testing.T) {
	raw, err := Dsh(dshCatalog(), []byte(dshTemplate), DshOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY"})
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"# header kept\n", "      mana-vault:\n        displayName: mana-vault\n        apiKeyEnv: KEY\n        api: openai-completions\n        baseURL: https://models.example/v1\n",
		"          x-tan-client: web\n", "        streamIdleTimeoutMs: 900000\n", "          - id: mana-vault/default\n", "            contextWindow: 524288\n", "            maxTokens: 32768\n",
		"            input: [ text, image ]\n", "            reasoningEfforts: false\n",
		"      - name: mana-vault\n        tier: local\n", "      - name: cloud\n", "      planner: {provider: mana-vault, model: mana-vault/default}\n",
		"      - provider: mana-vault\n        queue: mana-vault\n", "      - provider: mana-vault\n        model: mana-vault/default\n", "      - provider: cloud\n        model: deepseek-flash\n",
		"        displayName: cloud   # kept: not a catalog fact\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "stale") || strings.Contains(got, "gilded-lotus") {
		t.Errorf("stale content, or a stopped model's hardware, survived:\n%s", got)
	}
	// rendering its own output changes nothing but the hash line (the markers stay)
	again, _ := Dsh(dshCatalog(), raw, DshOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY"})
	if _, rest, _ := strings.Cut(string(again), "\n"); !strings.HasSuffix(got, rest) || strings.Count(string(again), DshHashPrefix) != 1 {
		t.Errorf("rendering its own output must change nothing but the hash line:\n%s", again)
	}
	sum := sha256.Sum256([]byte(dshTemplate))
	if !strings.HasPrefix(got, DshHashPrefix+hex.EncodeToString(sum[:])+"\n") {
		t.Errorf("first line must carry the template's sha256: %q", got[:100])
	}
}

func TestDshRefusesABrokenTemplate(t *testing.T) {
	for name, tpl := range map[string]string{
		"unclosed":    "      # >>> render-dsh providers\n",
		"mismatched":  "      # >>> render-dsh providers\n      # <<< render-dsh queues\n",
		"unknown":     "      # >>> render-dsh nope\n      # <<< render-dsh nope\n",
		"missing one": "      # >>> render-dsh providers\n      # <<< render-dsh providers\n",
	} {
		if _, err := Dsh(dshCatalog(), []byte(tpl), DshOptions{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestYamlStr(t *testing.T) {
	for in, want := range map[string]string{"mana-vault/default": "mana-vault/default", "https://models.k/v1": "https://models.k/v1", "local-ai-machine (apu)": `"local-ai-machine (apu)"`, `a"b`: `"a\"b"`} {
		if got := yamlStr(in); got != want {
			t.Errorf("yamlStr(%q) = %s, want %s", in, got, want)
		}
	}
}
