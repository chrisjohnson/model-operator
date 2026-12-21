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
- id: agent-default-model
  config:
    # >>> render-dsh default-model
    provider: stale
    model: stale/model
    # <<< render-dsh default-model
- id: acp
  config:
    # >>> render-dsh acp-route
    provider: stale
    model: stale/model
    # <<< render-dsh acp-route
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

// The ACP profile's settings file: no kanban, so no kanban-providers marker pair.
const dshAcpTemplate = `# acp header kept
- id: llm-pi-ai
  config:
    providers:
      # >>> render-dsh providers
      # <<< render-dsh providers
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
`

func TestDshBlocks(t *testing.T) {
	acpBlocks := []string{"providers", "queues", "allowed-models"}

	// empty Blocks is today's behaviour: every block required, and the full template renders
	if _, err := Dsh(dshCatalog(), []byte(dshTemplate), DshOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY"}); err != nil {
		t.Errorf("default (all blocks) on the full template: %v", err)
	}
	if _, err := Dsh(dshCatalog(), []byte(dshAcpTemplate), DshOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY"}); err == nil {
		t.Errorf("default (all blocks) on a template without kanban-providers: want an error")
	}

	// subset: only the listed blocks are generated and required
	raw, err := Dsh(dshCatalog(), []byte(dshAcpTemplate), DshOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY", Blocks: acpBlocks})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "- id: mana-vault/default\n") {
		t.Errorf("subset render dropped the providers block:\n%s", raw)
	}

	// a marker pair for a block outside the list is an error
	extra := dshAcpTemplate + "- id: kanban\n  config:\n    providers:\n      # >>> render-dsh kanban-providers\n      # <<< render-dsh kanban-providers\n"
	if _, err := Dsh(dshCatalog(), []byte(extra), DshOptions{Blocks: acpBlocks}); err == nil {
		t.Errorf("subset with an unlisted marker pair: want an error")
	}

	// a listed block the template lacks is an error
	short := "- id: llm-pi-ai\n  config:\n    providers:\n      # >>> render-dsh providers\n      # <<< render-dsh providers\n"
	if _, err := Dsh(dshCatalog(), []byte(short), DshOptions{Blocks: acpBlocks}); err == nil {
		t.Errorf("listed block missing from the template: want an error")
	}

	// an unknown name is an error naming the valid blocks
	_, err = Dsh(dshCatalog(), []byte(dshTemplate), DshOptions{Blocks: []string{"providers", "nope"}})
	if err == nil || !strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "kanban-providers") {
		t.Errorf("unknown block name: want an error naming it and the valid blocks, got %v", err)
	}

	// rendering its own output again with the same subset changes nothing but the hash line
	again, err := Dsh(dshCatalog(), raw, DshOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY", Blocks: acpBlocks})
	if err != nil {
		t.Fatal(err)
	}
	if _, rest, _ := strings.Cut(string(again), "\n"); !strings.HasSuffix(string(raw), rest) || strings.Count(string(again), DshHashPrefix) != 1 {
		t.Errorf("subset render must be stable:\n%s", again)
	}
}

func TestYamlStr(t *testing.T) {
	for in, want := range map[string]string{"mana-vault/default": "mana-vault/default", "https://models.k/v1": "https://models.k/v1", "local-ai-machine (apu)": `"local-ai-machine (apu)"`, `a"b`: `"a\"b"`} {
		if got := yamlStr(in); got != want {
			t.Errorf("yamlStr(%q) = %s, want %s", in, got, want)
		}
	}
}

// The pick blocks (default-model, acp-route): a template carrying only them, for the block-subset tests.
const dshPickTemplate = `- id: agent-default-model
  config:
    # >>> render-dsh default-model
    provider: stale
    model: stale/model
    # <<< render-dsh default-model
- id: acp
  config:
    # >>> render-dsh acp-route
    provider: stale
    model: stale/model
    # <<< render-dsh acp-route
`

func TestDshPickBlocks(t *testing.T) {
	// the full template, all blocks: the pick rows carry the picked model (dshCatalog: mana-vault is the
	// only Running+ready one), replacing the stale fallbacks
	raw, err := Dsh(dshCatalog(), []byte(dshTemplate), DshOptions{BaseURL: "https://models.example/v1", APIKeyEnv: "KEY"})
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "    provider: mana-vault\n    model: mana-vault/default\n") {
		t.Errorf("the pick rows did not render the pick:\n%s", got)
	}
	if strings.Contains(got, "stale") {
		t.Errorf("stale fallback content survived:\n%s", got)
	}

	// the ACP profile's subset carries both pick blocks and renders
	raw, err = Dsh(dshCatalog(), []byte(dshPickTemplate), DshOptions{Blocks: []string{"default-model", "acp-route"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "    provider: mana-vault\n    model: mana-vault/default\n") {
		t.Errorf("subset render dropped the pick blocks:\n%s", raw)
	}

	// no model available to pick: an error, so the renderer keeps the previous file
	none := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateStopped, false)})
	if _, err := Dsh(none, []byte(dshPickTemplate), DshOptions{Blocks: []string{"default-model", "acp-route"}}); err == nil {
		t.Error("want an error when no model is available to pick")
	}

	// a render that needs no pick does not require one: the providers-only subset renders on the same catalog
	only := "- id: x\n  config:\n    # >>> render-dsh providers\n    # <<< render-dsh providers\n"
	if _, err := Dsh(none, []byte(only), DshOptions{Blocks: []string{"providers"}}); err != nil {
		t.Errorf("a render that needs no pick must not require one: %v", err)
	}
}
