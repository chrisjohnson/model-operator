package engine

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// Render produces the engine container's launch spec from the Model's spec, with no compiled adapter: the engine is
// data (runtime.command/args/env/configFiles + servingMap), and spec.serving is mapped onto it through {{...}}
// placeholders. See DESIGN-generic-engine.md.
//
// Placeholders resolve against:
//
//	.Serving.ContextTokens, .Serving.MaxOutputTokens, .Serving.MaxConcurrentSlots
//	.Port          the fixed engine listen port (8080)
//	.ModelFile     the in-container path of the main artifact (/models/<file>)
//	.ServedName    runtime.servedModelName, or <hardware>-<name>
//
// An unknown placeholder is an error, never a silent empty string: a typo'd config must fail the reconcile loudly.
func Render(m *v1alpha1.Model) (Output, error) {
	rt := m.Spec.Runtime
	ctx, err := newPlaceholderContext(m)
	if err != nil {
		return Output{}, err
	}

	out := Output{}

	// command / args: placeholders resolved, empty means "keep the image's own".
	if len(rt.Command) > 0 {
		cmd := make([]string, len(rt.Command))
		for i, c := range rt.Command {
			if cmd[i], err = resolve(c, ctx); err != nil {
				return Output{}, fmt.Errorf("runtime.command[%d]: %w", i, err)
			}
		}
		out.Command = cmd
	}
	if len(rt.Args) > 0 {
		args := make([]string, len(rt.Args))
		for i, a := range rt.Args {
			if args[i], err = resolve(a, ctx); err != nil {
				return Output{}, fmt.Errorf("runtime.args[%d]: %w", i, err)
			}
		}
		out.Args = args
	}

	// env: static runtime.env (placeholders resolved) plus servingMap.env (placeholders resolved), the latter winning
	// on a name collision so the serving-derived value is never silently overridden by a static one.
	env := map[string]string{}
	var order []string
	addEnv := func(name, value string) {
		if _, seen := env[name]; !seen {
			order = append(order, name)
		}
		env[name] = value
	}
	for _, e := range rt.Env {
		v, err := resolve(e.Value, ctx)
		if err != nil {
			return Output{}, fmt.Errorf("runtime.env[%s]: %w", e.Name, err)
		}
		addEnv(e.Name, v)
	}
	if rt.ServingMap != nil {
		for _, name := range sortedKeys(rt.ServingMap.Env) {
			v, err := resolve(rt.ServingMap.Env[name], ctx)
			if err != nil {
				return Output{}, fmt.Errorf("runtime.servingMap.env[%s]: %w", name, err)
			}
			addEnv(name, v)
		}
	}
	for _, name := range order {
		out.Env = append(out.Env, corev1.EnvVar{Name: name, Value: env[name]})
	}

	// configFiles: each rendered into the ConfigMap, placeholders resolved.
	if len(rt.ConfigFiles) > 0 {
		out.Files = map[string]string{}
		for _, name := range sortedFileKeys(rt.ConfigFiles) {
			v, err := resolve(rt.ConfigFiles[name], ctx)
			if err != nil {
				return Output{}, fmt.Errorf("runtime.configFiles[%s]: %w", name, err)
			}
			out.Files[name] = v
		}
	}

	out.HealthPath = rt.HealthPath
	if out.HealthPath == "" {
		out.HealthPath = "/health"
	}
	out.MetricsPath = rt.MetricsPath
	if out.MetricsPath == "" {
		out.MetricsPath = "/metrics"
	}
	return out, nil
}

// placeholderContext is the set of values {{...}} may reference.
type placeholderContext struct {
	serving   v1alpha1.ServingSpec
	port      int32
	modelFile string
	served    string
}

func newPlaceholderContext(m *v1alpha1.Model) (placeholderContext, error) {
	file, err := ModelFile(m)
	if err != nil {
		// A model with no artifacts still renders (its fetch Job is pending); the placeholder is simply unavailable,
		// so {{.ModelFile}} will error at resolve time if referenced. ModelFile's own error is surfaced then.
		file = ""
		if len(m.Spec.Artifacts) > 0 {
			return placeholderContext{}, err
		}
	}
	return placeholderContext{
		serving:   m.Spec.Serving,
		port:      Port,
		modelFile: file,
		served:    m.ServedName(),
	}, nil
}

// placeholder matches {{ .Field }} or {{.Field}} — a dotted path under a known root.
var placeholder = regexp.MustCompile(`{{\s*\.\s*([A-Za-z0-9_.]+)\s*}}`)

// resolve substitutes every {{...}} placeholder in s. An unknown field is an error.
func resolve(s string, ctx placeholderContext) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	var firstErr error
	out := placeholder.ReplaceAllStringFunc(s, func(match string) string {
		sub := placeholder.FindStringSubmatch(match)
		if sub == nil {
			return match
		}
		v, err := lookup(sub[1], ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return match
		}
		return v
	})
	if firstErr != nil {
		return "", firstErr
	}
	// A stray {{ that is not a known placeholder (e.g. {{ oops }} with no leading dot, or a typo'd field the regexp
	// did not match) must not pass through silently.
	if strings.Contains(out, "{{") {
		return "", fmt.Errorf("unresolved placeholder in %q", s)
	}
	return out, nil
}

func lookup(path string, ctx placeholderContext) (string, error) {
	switch path {
	case "Port":
		return fmt.Sprintf("%d", ctx.port), nil
	case "ModelFile":
		if ctx.modelFile == "" {
			return "", fmt.Errorf("{{.ModelFile}} but the model has no artifacts")
		}
		return ctx.modelFile, nil
	case "ServedName":
		return ctx.served, nil
	case "Serving.ContextTokens":
		return fmt.Sprintf("%d", ctx.serving.ContextTokens), nil
	case "Serving.MaxOutputTokens":
		return fmt.Sprintf("%d", ctx.serving.MaxOutputTokens), nil
	case "Serving.MaxConcurrentSlots":
		return fmt.Sprintf("%d", ctx.serving.MaxConcurrentSlots), nil
	}
	return "", fmt.Errorf("unknown placeholder {{.%s}}", path)
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func sortedFileKeys(m map[string]string) []string { return sortedKeys(m) }
