// Package engine turns a Model's spec into what an inference engine needs: its own config files, command line and
// environment. One adapter per engine; spec.serving is the source of truth for the values harnesses care about.
package engine

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

const (
	// ConfigDir is where Files are mounted (read-only) in the engine container.
	ConfigDir = "/config"
	// ModelsDir is where the artifact volume is mounted (read-only) in the engine container.
	ModelsDir = "/models"
	// Port is the engine's listen port, by convention for every engine (network policy relies on it).
	Port int32 = 8080
)

// Output is everything the workload builder needs from an adapter.
type Output struct {
	// Files are rendered into a ConfigMap and mounted at ConfigDir.
	Files map[string]string
	// Command and Args of the engine container (Command may be empty to keep the image's entrypoint).
	Command []string
	Args    []string
	Env     []corev1.EnvVar
	// HealthPath serves 200 when the engine can take requests; MetricsPath serves Prometheus text ("" if none).
	HealthPath  string
	MetricsPath string
}

// Engine renders one model.
type Engine interface {
	Render(m *v1alpha1.Model) (Output, error)
}

// For returns the adapter for an engine name.
func For(name string) (Engine, error) {
	switch name {
	case "radiance":
		return Radiance{}, nil
	case "fake":
		return Fake{}, nil
	}
	return nil, fmt.Errorf("unknown engine %q", name)
}

// ModelFile returns the path inside the engine container of the model's main artifact.
func ModelFile(m *v1alpha1.Model) (string, error) {
	if len(m.Spec.Artifacts) == 0 {
		return "", fmt.Errorf("model %s has no artifacts", m.Name)
	}
	pick := m.Spec.Artifacts[0]
	if want := m.Spec.Runtime.ModelArtifact; want != "" {
		found := false
		for _, a := range m.Spec.Artifacts {
			if a.Name == want {
				pick, found = a, true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("runtime.modelArtifact %q is not in artifacts", want)
		}
	}
	if pick.Source.HuggingFace == nil {
		return "", fmt.Errorf("artifact %q has no source", pick.Name)
	}
	return ModelsDir + "/" + pick.Source.HuggingFace.Path, nil
}
