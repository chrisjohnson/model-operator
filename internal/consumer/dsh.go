package consumer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// DshHashPrefix starts the first line of a render: "# render-dsh: template sha256 <hex>".
const DshHashPrefix = "# render-dsh: template sha256 "

// DshOptions say how the DeepSeek Harness (dsh) reaches the gateway.
type DshOptions struct {
	// BaseURL is the OpenAI-compatible endpoint callers use (the queue-gated gateway, never a model pod).
	BaseURL string
	// APIKeyEnv is the environment variable that holds the key.
	APIKeyEnv string
	// TanClient is the x-tan-client header value: dsh's self-identity at the take-a-number proxy (its instance name).
	TanClient string
	// StreamIdleTimeoutMs is how long dsh waits on a silent stream (a request queued behind a long generation needs the headroom).
	StreamIdleTimeoutMs int
	// Blocks restricts the render to these block names (the ones in the doc comment above); empty means all of them.
	// A template for a restricted profile (dsh's ACP profile has no kanban, so no kanban-providers block) lists only
	// its blocks: a marker pair for a block outside the list is an error, and a listed block the template lacks is too.
	Blocks []string
}

// Dsh renders dsh's settings file from the catalog. dsh keeps every setting as a row in one YAML file (cordis.patch.yml) with `!!js` tags and long
// comments that a YAML round trip would lose, so the file is a template: everything outside the marker pairs is copied as it is, and each pair
//
//	# >>> render-dsh <block>
//	...whatever is here is replaced...
//	# <<< render-dsh <block>
//
// is replaced by the block generated from the catalog, indented like its opening marker. A marker pair with static content in the file is its own
// fallback: the file stays a valid dsh config when this renderer has not run. Blocks:
//
//	providers        llm-pi-ai providers: one per hardware with a running model (provider id = hardware, model id = the public id LiteLLM serves)
//	kanban-providers kanban.providers list items: {name: <hardware>, tier: local}
//	queues           take-a-number queues list items: {provider: <hardware>, queue: <queue id>}
//	allowed-models   subagent-model-selection-settings.allowedModels list items
//	default-model    the agent-default-model row's provider/model, from PickModel (the owner's pick rule:
//	                 one available model -> it; several -> the lowest active-param count)
//	acp-route        the ACP profile's acp row's provider/model: the same pick
//
// Which model plays which role (kanban.roles, model-switch routes) is a choice, not a catalog fact: it stays
// in the template. The default model is the one exception (owner, 2026-12-21): it follows the catalog through
// PickModel, so the default-model and acp-route blocks fail the render — and the renderer keeps the previous
// file — when no model is available to pick.
func Dsh(cat Catalog, template []byte, o DshOptions) ([]byte, error) {
	if o.StreamIdleTimeoutMs == 0 {
		o.StreamIdleTimeoutMs = 900000
	}
	if o.TanClient == "" {
		o.TanClient = "web"
	}
	sel, err := dshBlockSelection(o.Blocks)
	if err != nil {
		return nil, err
	}
	blocks, err := dshBlocks(cat, o)
	if err != nil {
		return nil, err
	}
	if sel != nil {
		picked := map[string][]string{}
		for _, name := range dshBlockNames {
			if sel[name] {
				picked[name] = blocks[name]
			}
		}
		blocks = picked
	}
	var out bytes.Buffer
	// First line: the hash of the template this was rendered from, so a reader can tell a render of an older template from one of the current template.
	sum := sha256.Sum256(template)
	out.WriteString(DshHashPrefix + hex.EncodeToString(sum[:]) + "\n")
	open := ""
	indent := ""
	seen := map[string]bool{}
	for _, line := range strings.SplitAfter(string(template), "\n") {
		t := strings.TrimSpace(line)
		switch {
		case open == "" && strings.HasPrefix(t, DshHashPrefix): // the hash line of an earlier render, when a render is used as a template: replaced by the new one
		case open == "" && strings.HasPrefix(t, "# >>> render-dsh "):
			open = strings.TrimSpace(strings.TrimPrefix(t, "# >>> render-dsh "))
			gen, ok := blocks[open]
			if !ok {
				if !knownDshBlock(open) {
					return nil, fmt.Errorf("unknown render-dsh block %q (valid blocks: %s)", open, strings.Join(dshBlockNames, ", "))
				}
				return nil, fmt.Errorf("render-dsh block %q is not in the selected blocks (%s)", open, strings.Join(o.Blocks, ", "))
			}
			if seen[open] {
				return nil, fmt.Errorf("render-dsh block %q appears twice", open)
			}
			seen[open] = true
			indent = line[:len(line)-len(strings.TrimLeft(line, " "))]
			out.WriteString(line)
			for _, g := range gen {
				if g == "" {
					out.WriteString("\n")
				} else {
					out.WriteString(indent + g + "\n")
				}
			}
		case open != "" && strings.HasPrefix(t, "# <<< render-dsh "):
			if name := strings.TrimSpace(strings.TrimPrefix(t, "# <<< render-dsh ")); name != open {
				return nil, fmt.Errorf("render-dsh block %q is closed by %q", open, name)
			}
			open = ""
			out.WriteString(line)
		case open != "":
			// the old content of the block: dropped
		default:
			out.WriteString(line)
		}
	}
	if open != "" {
		return nil, fmt.Errorf("render-dsh block %q is never closed", open)
	}
	for name := range blocks {
		if !seen[name] {
			return nil, fmt.Errorf("the template has no render-dsh block %q", name)
		}
	}
	return out.Bytes(), nil
}

// dshBlockNames are the blocks a template may carry, in a stable order (error messages list them in this order).
var dshBlockNames = []string{"providers", "kanban-providers", "queues", "allowed-models", "default-model", "acp-route"}

func knownDshBlock(name string) bool {
	for _, n := range dshBlockNames {
		if n == name {
			return true
		}
	}
	return false
}

// dshBlockSelection validates a requested subset of block names. nil means "all of them" (no --blocks).
func dshBlockSelection(list []string) (map[string]bool, error) {
	if len(list) == 0 {
		return nil, nil
	}
	sel := map[string]bool{}
	for _, n := range list {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil, fmt.Errorf("empty render-dsh block name (valid blocks: %s)", strings.Join(dshBlockNames, ", "))
		}
		if !knownDshBlock(n) {
			return nil, fmt.Errorf("unknown render-dsh block %q (valid blocks: %s)", n, strings.Join(dshBlockNames, ", "))
		}
		sel[n] = true
	}
	return sel, nil
}

// dshBlocks are the generated lines of each block, relative to the marker's indentation. The two pick blocks
// (default-model, acp-route) are only generated when the render needs one of them; a needed pick with no
// available model is an error, so the renderer keeps the previous file instead of writing a row without values.
func dshBlocks(cat Catalog, o DshOptions) (map[string][]string, error) {
	byHW := map[string][]Model{}
	for _, m := range cat.Models {
		if m.Running {
			byHW[m.Hardware] = append(byHW[m.Hardware], m)
		}
	}
	hws := make([]string, 0, len(byHW))
	for hw := range byHW {
		hws = append(hws, hw)
	}
	sort.Strings(hws)

	var providers, kanban, queues, allowed []string
	for _, hw := range hws {
		providers = append(providers,
			hw+":",
			"  displayName: "+yamlStr(hw),
			"  apiKeyEnv: "+o.APIKeyEnv,
			"  api: openai-completions",
			"  baseURL: "+yamlStr(o.BaseURL),
			"  headers:",
			"    x-tan-client: "+yamlStr(o.TanClient),
			fmt.Sprintf("  streamIdleTimeoutMs: %d", o.StreamIdleTimeoutMs),
			"  models:",
		)
		models := byHW[hw]
		sort.Slice(models, func(i, j int) bool { return models[i].Name < models[j].Name })
		for _, m := range models {
			in := []string{"text"}
			if m.Serving.Modalities != nil {
				in = strs(m.Serving.Modalities.Input, in)
			}
			providers = append(providers,
				"    - id: "+yamlStr(m.PublicID), // what goes on the wire: LiteLLM and take-a-number know this name
				fmt.Sprintf("      contextWindow: %d", m.Serving.ContextTokens),
				fmt.Sprintf("      maxTokens: %d", m.Serving.MaxOutputTokens),
				"      input: [ "+strings.Join(in, ", ")+" ]",
				// The Model records only that the engine can reason, not the effort levels its template accepts, and a wrong level is a silent no-op.
				"      reasoningEfforts: false",
			)
			allowed = append(allowed, "- provider: "+yamlStr(hw), "  model: "+yamlStr(m.PublicID))
		}
		kanban = append(kanban, "- name: "+yamlStr(hw), "  tier: local")
	}
	for _, q := range cat.Queues {
		if _, ok := byHW[q.ID]; ok {
			queues = append(queues, "- provider: "+yamlStr(q.ID), "  queue: "+yamlStr(q.ID))
		}
	}
	out := map[string][]string{"providers": providers, "kanban-providers": kanban, "queues": queues, "allowed-models": allowed}
	if dshWants(o, "default-model") || dshWants(o, "acp-route") {
		def, ok := PickModel(cat)
		if !ok {
			return nil, fmt.Errorf("no model is both Running and ready: the pick rule (one available -> it; several -> lowest active-param count) has nothing to pick, refusing to render the default-model/acp-route blocks without values")
		}
		pick := []string{"provider: " + yamlStr(def.Hardware), "model: " + yamlStr(def.PublicID)}
		out["default-model"] = pick
		out["acp-route"] = pick
	}
	return out, nil
}

// dshWants: is this block needed — an empty Blocks list means all of them.
func dshWants(o DshOptions, name string) bool {
	if len(o.Blocks) == 0 {
		return true
	}
	for _, b := range o.Blocks {
		if b == name {
			return true
		}
	}
	return false
}

// yamlStr quotes a scalar only when it needs it (a model id has a slash, a provider may have spaces and parentheses).
func yamlStr(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:", r)) }) < 0 {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
