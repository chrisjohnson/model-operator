// Command model-operator runs the controller (default), or one of its helper subcommands.
package main

import (
	"flag"
	"fmt"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
	"github.com/chrisjohnson/model-operator/internal/controller"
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
	default:
		err = fmt.Errorf("unknown command %q (manager, fake-engine)", cmd)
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
	if err := (&controller.ModelReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), Options: workload.Options{DownloaderImage: *downloader}}).SetupWithManager(mgr); err != nil {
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
