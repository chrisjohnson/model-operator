package engine

import (
	"strconv"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// Fake runs the operator's own `fake-engine` subcommand: an HTTP stub with /health, /metrics and /v1/models. It lets the
// whole controller (volumes, downloads, rollout, status, consumers) be rehearsed in the cluster without a GPU.
type Fake struct{}

// Render implements Engine.
func (Fake) Render(m *v1alpha1.Model) (Output, error) {
	return Output{
		Command: []string{"/model-operator"},
		Args: []string{
			"fake-engine",
			"--port", strconv.Itoa(int(Port)),
			"--model", m.ServedName(),
			"--context", strconv.FormatInt(m.Spec.Serving.ContextTokens, 10),
			"--slots", strconv.Itoa(int(m.Spec.Serving.MaxConcurrentSlots)),
		},
		HealthPath:  "/health",
		MetricsPath: "/metrics",
	}, nil
}
