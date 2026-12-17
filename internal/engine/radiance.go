package engine

import (
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// Radiance renders radiance 2.x, whose only launch surface is one YAML file (`--config`). spec.runtime.config is the
// whole tree (memory, extra model options, ...); the adapter forces what spec.serving and the volume decide.
type Radiance struct{}

// Render implements Engine.
func (Radiance) Render(m *v1alpha1.Model) (Output, error) {
	tree := map[string]any{}
	if c := m.Spec.Runtime.Config; c != nil && len(c.Raw) > 0 {
		if err := json.Unmarshal(c.Raw, &tree); err != nil {
			return Output{}, fmt.Errorf("runtime.config: %w", err)
		}
	}
	file, err := ModelFile(m)
	if err != nil {
		return Output{}, err
	}

	server := sub(tree, "server")
	server["host"] = "0.0.0.0"
	server["port"] = int64(Port)

	models := sub(tree, "models")
	entry := sub(models, m.ServedName())
	entry["model"] = file
	entry["max-model-len"] = m.Spec.Serving.ContextTokens
	entry["max-num-seqs"] = int64(m.Spec.Serving.MaxConcurrentSlots)

	raw, err := yaml.Marshal(tree)
	if err != nil {
		return Output{}, err
	}
	return Output{
		Files: map[string]string{"radiance.yaml": string(raw)},
		Args:  []string{"--config", ConfigDir + "/radiance.yaml"},
		Env: []corev1.EnvVar{
			// let HIP allocate the whole card (as in the 2026-12-12 rehearsal)
			{Name: "GPU_MAX_ALLOC_PERCENT", Value: "100"},
			{Name: "GPU_MAX_HEAP_SIZE", Value: "100"},
		},
		HealthPath:  "/health",
		MetricsPath: "/metrics",
	}, nil
}

// sub returns tree[key] as a map, creating it (or replacing a non-map) when needed.
func sub(tree map[string]any, key string) map[string]any {
	if v, ok := tree[key].(map[string]any); ok {
		return v
	}
	v := map[string]any{}
	tree[key] = v
	return v
}
