// Command model-operator runs the controller (default), or one of its helper subcommands.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/yaml"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
	"github.com/chrisjohnson/model-operator/internal/consumer"
	"github.com/chrisjohnson/model-operator/internal/controller"
	"github.com/chrisjohnson/model-operator/internal/engine"
	"github.com/chrisjohnson/model-operator/internal/fakeengine"
	"github.com/chrisjohnson/model-operator/internal/workload"
)

func main() {
	cmd := "manager"
	args := os.Args[1:]
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "manager":
		err = runManager(args)
	case "fake-engine":
		err = fakeengine.Run(args)
	case "tan-sync":
		err = runTANSync(args)
	case "litellm-sync":
		err = runLiteLLMSync(args)
	case "render-opencode":
		err = runRenderOpenCode(args)
	case "render-dsh":
		err = runRenderDsh(os.Args[2:])
	case "render-workload":
		err = runRenderWorkload(args)
	default:
		err = fmt.Errorf("unknown command %q (manager, fake-engine, tan-sync, litellm-sync, render-opencode, render-dsh, render-workload)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "model-operator:", err)
		os.Exit(1)
	}
}

func runManager(args []string) error {
	fs := flag.NewFlagSet("manager", flag.ContinueOnError)
	namespace := fs.String("namespace", "models", "the one namespace whose Hardware and Model objects are served")
	downloader := fs.String("downloader-image", "", "image of the weights downloader (curl, sh, flock, sha256sum), pinned by digest")
	metricsAddr := fs.String("metrics-bind-address", ":8080", "metrics listen address")
	probeAddr := fs.String("health-probe-bind-address", ":8081", "health probe listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *downloader == "" {
		return fmt.Errorf("--downloader-image is required")
	}

	ctrl.SetLogger(zap.New())
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: *metricsAddr},
		HealthProbeBindAddress: *probeAddr,
		// One replica with a Recreate rollout, so no leader election and no Lease permission to grant.
		LeaderElection: false,
		// Namespaced objects only in our namespace; Nodes are cluster-scoped and cached cluster-wide.
		Cache: cache.Options{DefaultNamespaces: map[string]cache.Config{*namespace: {}}},
	})
	if err != nil {
		return err
	}
	pods, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		return err
	}
	if err := (&controller.ModelReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), Pods: pods, Options: workload.Options{DownloaderImage: *downloader}}).SetupWithManager(mgr); err != nil {
		return err
	}
	if err := (&controller.HardwareReconciler{Client: mgr.GetClient(), Namespace: *namespace}).SetupWithManager(mgr); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}

func runTANSync(args []string) error {
	fs := flag.NewFlagSet("tan-sync", flag.ContinueOnError)
	namespace := fs.String("namespace", "models", "namespace of the Hardware and Model objects")
	url := fs.String("tan-url", "http://take-a-number.take-a-number.svc:4100", "take-a-number daemon (dashboard/API port)")
	resync := fs.Duration("resync", 30*time.Second, "re-apply this often (repairs a take-a-number restart)")
	keep := fs.String("keep", "", "comma-separated queues take-a-number has that no Model maps to but must stay (hardware not on the operator yet); every other queue without a running model is removed")
	var routers repeatFlag
	fs.Var(&routers, "router", "router alias to publish in the set-limits payload (repeatable; default none: no `routers` key, the daemon keeps its routers). Each router routes between the public ids of every running model, and is omitted when fewer than 2 are running")
	routerTTL := fs.Int("router-ttl-minutes", 30, "TTL, in minutes, of a --router's alternate policy")
	metrics := fs.String("metrics-bind-address", ":8080", "metrics listen address")
	file := fs.String("catalog-file", "", "read `kubectl get hardware,models -o json` from this file instead of the API (sandbox, dry run)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctrl.SetLogger(zap.New())
	tan := &consumer.TAN{BaseURL: *url}
	apply := func(ctx context.Context, cat consumer.Catalog) error {
		var specs []consumer.RouterSpec
		for _, id := range routers {
			specs = append(specs, consumer.RouterSpec{ID: id, TTLMinutes: *routerTTL})
		}
		_, err := consumer.SyncTAN(ctx, tan, cat, splitList(*keep), consumer.TANRouters(cat, specs))
		return err
	}
	if *file != "" {
		return consumer.WatchFile(ctrl.SetupSignalHandler(), *file, *resync, apply)
	}
	return consumer.Watch(ctrl.SetupSignalHandler(), "tan-sync", *namespace, *resync, *metrics, apply)
}

// repeatFlag collects a flag that may be given more than once (Go's flag package has no repeatable string).
type repeatFlag []string

func (r *repeatFlag) String() string     { return strings.Join(*r, ",") }
func (r *repeatFlag) Set(v string) error { *r = append(*r, v); return nil }

func runLiteLLMSync(args []string) error {
	fs := flag.NewFlagSet("litellm-sync", flag.ContinueOnError)
	namespace := fs.String("namespace", "models", "namespace of the Hardware and Model objects")
	url := fs.String("litellm-url", "http://litellm.litellm.svc:4000", "LiteLLM proxy (management API)")
	keyEnv := fs.String("key-env", "LITELLM_MASTER_KEY", "environment variable holding the admin key")
	adopt := fs.String("adopt", "", "comma-separated names of existing rows this watcher may take over (a migrated role name)")
	retire := fs.String("retire", "", "comma-separated names of existing rows to delete when no model wants them (a retired role name); idempotent, remove the flag afterwards")
	resync := fs.Duration("resync", 30*time.Second, "re-apply this often")
	metrics := fs.String("metrics-bind-address", ":8080", "metrics listen address")
	file := fs.String("catalog-file", "", "read `kubectl get hardware,models -o json` from this file instead of the API (sandbox, dry run)")
	keyModels := fs.String("key-models", "off", "policy for virtual keys' allowed-models lists: off leaves them alone; all gives every key an empty list (LiteLLM reads that as every model), so a key never 403s when the catalog swaps models under it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	key := os.Getenv(*keyEnv)
	if key == "" {
		return fmt.Errorf("environment variable %s is empty", *keyEnv)
	}
	names, retired := splitList(*adopt), splitList(*retire)
	ctrl.SetLogger(zap.New())
	l := &consumer.LiteLLM{BaseURL: *url, Key: key}
	apply := func(ctx context.Context, cat consumer.Catalog) error {
		a, err := consumer.SyncLiteLLM(ctx, l, cat, names, retired)
		if len(a.Create)+len(a.Update)+len(a.Delete) > 0 || len(a.Conflicts) > 0 {
			ctrl.Log.Info("litellm", "created", len(a.Create), "updated", len(a.Update), "deleted", len(a.Delete), "conflicts", a.Conflicts)
		}
		if err != nil {
			return err
		}
		keys, err := consumer.SyncKeys(ctx, l, *keyModels)
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			who := make([]string, len(keys))
			for i, k := range keys {
				if k.Alias != "" {
					who[i] = k.Alias
				} else {
					who[i] = k.Token
				}
			}
			ctrl.Log.Info("litellm keys", "unrestricted", who)
		}
		return err
	}
	if *file != "" {
		return consumer.WatchFile(ctrl.SetupSignalHandler(), *file, *resync, apply)
	}
	return consumer.Watch(ctrl.SetupSignalHandler(), "litellm-sync", *namespace, *resync, *metrics, apply)
}

// runRenderOpenCode reads `kubectl get hardware,models -n models -o json` on stdin (or --input) and writes the extra
// OpenCode config file (--output, or stdout). It needs no cluster access of its own.
func runRenderOpenCode(args []string) error {
	fs := flag.NewFlagSet("render-opencode", flag.ContinueOnError)
	input := fs.String("input", "-", "kubectl JSON (- for stdin)")
	output := fs.String("output", "-", "file to write (- for stdout); written atomically")
	baseURL := fs.String("base-url", "https://models.k.johnsonlab.dev/v1", "the queue-gated OpenAI-compatible endpoint")
	keyEnv := fs.String("api-key-env", "LOCAL_AI_MACHINE_API_KEY", "environment variable that holds the key")
	plugin := fs.String("tan-plugin", "", "take-a-number plugin spec (e.g. github:chrisjohnson/take-a-number#v0.9.0): also write its `queues` option")
	instance := fs.String("tan-instance", "opencode", "the plugin's instance name")
	baseConfig := fs.String("base-config", "", "the global opencode.json: its plugin queues the catalog does not manage are carried over (re-read on every pass in --watch mode)")
	watch := fs.Bool("watch", false, "keep running: re-render into --output whenever a Hardware or Model changes and every --resync (reads the API; needs --output)")
	namespace := fs.String("namespace", "models", "namespace of the Hardware and Model objects (--watch)")
	resync := fs.Duration("resync", 60*time.Second, "re-render this often (--watch)")
	metrics := fs.String("metrics-bind-address", ":8080", "metrics listen address (--watch)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	render := func(cat consumer.Catalog) ([]byte, error) {
		if len(cat.Models) == 0 {
			return nil, fmt.Errorf("no models in the input: refusing to write an empty config")
		}
		var base []byte
		if *baseConfig != "" {
			var err error
			if base, err = os.ReadFile(*baseConfig); err != nil {
				return nil, err
			}
		}
		raw, err := consumer.OpenCode(cat, consumer.OpenCodeOptions{BaseURL: *baseURL, APIKeyEnv: *keyEnv, Plugin: *plugin, PluginInstance: *instance, BaseConfig: base})
		if err != nil {
			return nil, err
		}
		return append(raw, '\n'), nil
	}
	if *watch {
		if *output == "-" {
			return fmt.Errorf("--watch needs --output")
		}
		ctrl.SetLogger(zap.New())
		apply := func(ctx context.Context, cat consumer.Catalog) error {
			raw, err := render(cat)
			if err != nil {
				return err
			}
			changed, err := writeFileIfChanged(*output, raw)
			if changed {
				ctrl.Log.Info("opencode config written", "path", *output, "bytes", len(raw))
			}
			return err
		}
		return consumer.Watch(ctrl.SetupSignalHandler(), "render-opencode", *namespace, *resync, *metrics, apply)
	}
	in := os.Stdin
	if *input != "-" {
		f, err := os.Open(*input)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	cat, err := consumer.FromList(in)
	if err != nil {
		return err
	}
	raw, err := render(cat)
	if err != nil {
		return err
	}
	if *output == "-" {
		_, err = os.Stdout.Write(raw)
		return err
	}
	_, err = writeFileIfChanged(*output, raw)
	return err
}

// runRenderDsh renders dsh's settings file (cordis.patch.yml) from a template whose catalog-derived blocks sit between `# >>> render-dsh <block>` markers
// (internal/consumer/dsh.go). Like render-opencode it reads `kubectl get hardware,models -n models -o json` on stdin (or --input), or with --watch
// follows the cluster and rewrites --output on every change; the template is re-read on every pass.
func runRenderDsh(args []string) error {
	fs := flag.NewFlagSet("render-dsh", flag.ContinueOnError)
	input := fs.String("input", "-", "kubectl JSON (- for stdin)")
	output := fs.String("output", "-", "file to write (- for stdout); written atomically")
	template := fs.String("template", "", "the settings file with render-dsh marker blocks (required)")
	baseURL := fs.String("base-url", "https://models.k.johnsonlab.dev/v1", "the queue-gated OpenAI-compatible endpoint")
	keyEnv := fs.String("api-key-env", "LOCAL_AI_MACHINE_API_KEY", "environment variable that holds the key")
	tanClient := fs.String("tan-client", "web", "the x-tan-client header: dsh's self-identity at the take-a-number proxy")
	blocks := fs.String("blocks", "", "comma-separated blocks to render, e.g. providers,queues,allowed-models (default: all; a template for a partial profile like dsh's ACP profile, which has no kanban, lists only the blocks it carries)")
	watch := fs.Bool("watch", false, "keep running: re-render into --output whenever a Hardware or Model changes and every --resync (reads the API; needs --output)")
	namespace := fs.String("namespace", "models", "namespace of the Hardware and Model objects (--watch)")
	resync := fs.Duration("resync", 60*time.Second, "re-render this often (--watch)")
	metrics := fs.String("metrics-bind-address", ":8080", "metrics listen address (--watch)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *template == "" {
		return fmt.Errorf("--template is required")
	}
	render := func(cat consumer.Catalog) ([]byte, error) {
		if len(cat.Models) == 0 {
			return nil, fmt.Errorf("no models in the input: refusing to write an empty config")
		}
		tpl, err := os.ReadFile(*template)
		if err != nil {
			return nil, err
		}
		var blockList []string
		if *blocks != "" {
			blockList = strings.Split(*blocks, ",")
		}
		return consumer.Dsh(cat, tpl, consumer.DshOptions{BaseURL: *baseURL, APIKeyEnv: *keyEnv, TanClient: *tanClient, Blocks: blockList})
	}
	if *watch {
		if *output == "-" {
			return fmt.Errorf("--watch needs --output")
		}
		ctrl.SetLogger(zap.New())
		apply := func(ctx context.Context, cat consumer.Catalog) error {
			raw, err := render(cat)
			if err != nil {
				return err
			}
			changed, err := writeFileIfChanged(*output, raw)
			if changed {
				ctrl.Log.Info("dsh config written", "path", *output, "bytes", len(raw))
			}
			return err
		}
		return consumer.Watch(ctrl.SetupSignalHandler(), "render-dsh", *namespace, *resync, *metrics, apply)
	}
	in := os.Stdin
	if *input != "-" {
		f, err := os.Open(*input)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	cat, err := consumer.FromList(in)
	if err != nil {
		return err
	}
	raw, err := render(cat)
	if err != nil {
		return err
	}
	if *output == "-" {
		_, err = os.Stdout.Write(raw)
		return err
	}
	_, err = writeFileIfChanged(*output, raw)
	return err
}

// writeFileIfChanged writes atomically (temp file in the same directory, then rename) and only when the content differs, so a
// reader (OpenCode starting) never sees a half-written file and an unchanged catalog does not touch the file.
func writeFileIfChanged(path string, raw []byte) (bool, error) {
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, raw) {
		return false, nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, path)
}

// runRenderWorkload prints what the controller would create for a Model (as YAML), without a cluster: a dry run for review, and
// the way to compare a Model with the Deployment it replaces.
func runRenderWorkload(args []string) error {
	fs := flag.NewFlagSet("render-workload", flag.ContinueOnError)
	file := fs.String("model", "", "Model manifest (YAML or JSON)")
	node := fs.String("node", "", "the node the hardware is on (what a Hardware's spec.node would say)")
	device := fs.String("device", "", "the device resource (what a Hardware's spec.device.resource would say), empty for CPU")
	downloader := fs.String("downloader-image", "docker.io/curlimages/curl:8.23.0", "downloader image")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" || *node == "" {
		return fmt.Errorf("--model and --node are required")
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	var m v1alpha1.Model
	if err := yaml.UnmarshalStrict(raw, &m); err != nil {
		return err
	}
	// Mirror the controller: a Model with no engine uses the generic data-driven renderer; one that names an
	// engine (radiance, fake) uses the compiled adapter. Without this, render-workload could not preview a
	// generic Model (engine.For("") is "unknown engine").
	var out engine.Output
	if m.Spec.Runtime.Engine == "" {
		out, err = engine.Render(&m)
	} else {
		var eng engine.Engine
		eng, err = engine.For(m.Spec.Runtime.Engine)
		if err == nil {
			out, err = eng.Render(&m)
		}
	}
	if err != nil {
		return err
	}
	pl := workload.Placement{NodeName: *node}
	if *device != "" {
		pl.DeviceResource, pl.DeviceCount = *device, 1
	}
	opts := workload.Options{DownloaderImage: *downloader}
	key := workload.TargetsKey(&m)
	objs := []any{}
	if m.Spec.Storage.Class != "" {
		objs = append(objs, workload.PVC(&m))
	}
	objs = append(objs, workload.FetchConfigMap(&m, key), workload.FetchJob(&m, key, pl, opts))
	if len(out.Files) > 0 {
		objs = append(objs, workload.EngineConfigMap(&m, out))
	}
	replicas := int32(1)
	if m.Spec.State == v1alpha1.StateStopped {
		replicas = 0
	}
	objs = append(objs, workload.Service(&m), workload.Deployment(&m, out, pl, key, replicas, opts))
	for i, o := range objs {
		switch x := o.(type) { // builders return bare objects; kinds make the output readable and appliable
		case *corev1.PersistentVolumeClaim:
			x.APIVersion, x.Kind = "v1", "PersistentVolumeClaim"
		case *corev1.ConfigMap:
			x.APIVersion, x.Kind = "v1", "ConfigMap"
		case *corev1.Service:
			x.APIVersion, x.Kind = "v1", "Service"
		case *batchv1.Job:
			x.APIVersion, x.Kind = "batch/v1", "Job"
		case *appsv1.Deployment:
			x.APIVersion, x.Kind = "apps/v1", "Deployment"
		}
		b, err := yaml.Marshal(o)
		if err != nil {
			return err
		}
		if i > 0 {
			fmt.Println("---")
		}
		fmt.Print(string(b))
	}
	return nil
}

// splitList reads a comma-separated flag.
func splitList(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}
