package consumer

import (
	"encoding/json"
	"sort"
)

// OpenCodeOptions say how OpenCode reaches the gateway.
type OpenCodeOptions struct {
	// BaseURL is the OpenAI-compatible endpoint callers use (the queue-gated gateway, never a model pod).
	BaseURL string
	// APIKeyEnv is the environment variable that holds the key.
	APIKeyEnv string
}

// OpenCode renders an extra OpenCode config file: one provider per hardware, one model per running Model, with the limits
// and capabilities OpenCode needs. It is meant for OPENCODE_CONFIG, which OpenCode merges over the global file
// (checked 2026-12-16 on 1.18.34); OpenCode reads it once per instance, so a swap is picked up by the next start.
func OpenCode(cat Catalog, o OpenCodeOptions) ([]byte, error) {
	providers := map[string]map[string]any{}
	for _, m := range cat.Models {
		if !m.Running {
			continue
		}
		p, ok := providers[m.Hardware]
		if !ok {
			p = map[string]any{
				"name":    m.Hardware,
				"npm":     "@ai-sdk/openai-compatible",
				"env":     []string{o.APIKeyEnv},
				"options": map[string]any{"baseURL": o.BaseURL},
				"models":  map[string]any{},
			}
			providers[m.Hardware] = p
		}
		in, out := []string{"text"}, []string{"text"}
		if m.Serving.Modalities != nil {
			in, out = strs(m.Serving.Modalities.Input, in), strs(m.Serving.Modalities.Output, out)
		}
		image := false
		for _, x := range in {
			image = image || x == "image"
		}
		p["models"].(map[string]any)[m.Name] = map[string]any{
			"id":         m.PublicID, // what goes on the wire: LiteLLM and take-a-number know this name
			"name":       m.PublicID,
			"attachment": image,
			"modalities": map[string]any{"input": in, "output": out},
			"reasoning":  m.Serving.Capabilities.Reasoning,
			"tool_call":  m.Serving.Capabilities.ToolCalls,
			"limit":      map[string]any{"context": m.Serving.ContextTokens, "output": m.Serving.MaxOutputTokens},
		}
	}
	ids := make([]string, 0, len(providers))
	for id := range providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tree := map[string]any{"$schema": "https://opencode.ai/config.json", "provider": providers}
	return json.MarshalIndent(tree, "", "  ")
}

func strs[T ~string](in []T, def []string) []string {
	if len(in) == 0 {
		return def
	}
	out := make([]string, len(in))
	for i, x := range in {
		out[i] = string(x)
	}
	return out
}
