package consumer

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

var (
	lastSuccess = prometheus.NewGauge(prometheus.GaugeOpts{Name: "modelsync_last_success_timestamp_seconds", Help: "Unix time of the last pass that applied the catalog without error."})
	passErrors  = prometheus.NewCounter(prometheus.CounterOpts{Name: "modelsync_errors_total", Help: "Passes that failed."})
	catalogSize = prometheus.NewGauge(prometheus.GaugeOpts{Name: "modelsync_catalog_models", Help: "Models in the catalog the last pass saw."})
)

func init() { metrics.Registry.MustRegister(lastSuccess, passErrors, catalogSize) }

// Watch runs a watcher: any change to a Hardware or Model, and every resync interval (which repairs a consumer that
// restarted or was changed by hand), builds the catalog from the cached API objects and calls apply. Read-only on the API.
func Watch(ctx context.Context, name, namespace string, resync time.Duration, metricsAddr string, apply func(context.Context, Catalog) error) error {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: metricsAddr},
		Cache:   cache.Options{DefaultNamespaces: map[string]cache.Config{namespace: {}}},
	})
	if err != nil {
		return err
	}
	one := func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: namespace, Name: name}}}
	}
	r := reconcile.Func(func(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
		cat, err := FromCluster(ctx, mgr.GetClient(), namespace)
		if err != nil {
			passErrors.Inc()
			return reconcile.Result{}, err
		}
		catalogSize.Set(float64(len(cat.Models)))
		if err := apply(ctx, cat); err != nil {
			passErrors.Inc()
			logf.FromContext(ctx).Error(err, "apply failed")
			return reconcile.Result{}, err
		}
		lastSuccess.SetToCurrentTime()
		return reconcile.Result{RequeueAfter: resync}, nil
	})
	if err := ctrl.NewControllerManagedBy(mgr).Named(name).
		Watches(&v1alpha1.Model{}, handler.EnqueueRequestsFromMapFunc(one)).
		Watches(&v1alpha1.Hardware{}, handler.EnqueueRequestsFromMapFunc(one)).
		Complete(r); err != nil {
		return err
	}
	return mgr.Start(ctx)
}

// WatchFile is Watch for a catalog kept in a file (kubectl get hardware,models -o json), re-read every resync. It needs no
// API access, so a watcher can be rehearsed in a sandbox that has none, and it doubles as a dry-run source.
func WatchFile(ctx context.Context, path string, resync time.Duration, apply func(context.Context, Catalog) error) error {
	pass := func() {
		f, err := os.Open(path)
		if err == nil {
			var cat Catalog
			cat, err = FromList(f)
			f.Close()
			if err == nil {
				catalogSize.Set(float64(len(cat.Models)))
				err = apply(ctx, cat)
			}
		}
		if err != nil {
			passErrors.Inc()
			fmt.Fprintln(os.Stderr, "model-operator:", err)
			return
		}
		lastSuccess.SetToCurrentTime()
	}
	pass()
	t := time.NewTicker(resync)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			pass()
		}
	}
}
