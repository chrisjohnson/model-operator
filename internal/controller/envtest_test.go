//go:build envtest

package controller

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
	"github.com/chrisjohnson/model-operator/internal/workload"
)

// These tests run the real CRDs and the real controllers against a real kube-apiserver and etcd (no kubelet, no
// controller-manager: nothing starts pods, and the tests play the part of the Job and Deployment controllers).

var (
	cfg *rest.Config
	k   client.Client
)

func TestMain(m *testing.M) {
	env := &envtest.Environment{CRDDirectoryPaths: []string{"../../config/crd"}, ErrorIfCRDPathMissing: true}
	var err error
	if cfg, err = env.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "envtest:", err)
		os.Exit(1)
	}
	s := scheme2()
	if k, err = client.New(cfg, client.Options{Scheme: s}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = k.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: s, Metrics: metricsserver.Options{BindAddress: "0"},
		Cache: cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}}})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := (&ModelReconciler{Client: mgr.GetClient(), Scheme: s, Options: workload.Options{DownloaderImage: "dl@sha256:1"}}).SetupWithManager(mgr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := (&HardwareReconciler{Client: mgr.GetClient(), Namespace: ns}).SetupWithManager(mgr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = mgr.Start(ctx) }()
	code := m.Run()
	cancel()
	_ = env.Stop()
	os.Exit(code)
}

func scheme2() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(v1alpha1.AddToScheme(s))
	return s
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func mk(name string) *v1alpha1.Model {
	m := newModel()
	m.Name, m.Namespace, m.Generation = name, ns, 0
	m.Spec.Hardware, m.Spec.Name = strings.TrimSuffix(name, "-default"), "default"
	return m
}

func TestCRDValidation(t *testing.T) {
	ctx := context.Background()
	size := resource.MustParse("10Gi")
	cases := []struct {
		name    string
		mutate  func(*v1alpha1.Model)
		wantErr string // "" = accepted
	}{
		{"valid", func(m *v1alpha1.Model) {}, ""},
		{"name must follow hardware and name", func(m *v1alpha1.Model) { m.Name = "other-default" }, "metadata.name must be"},
		{"both claim and class", func(m *v1alpha1.Model) { m.Spec.Storage = v1alpha1.StorageSpec{ExistingClaim: "w", Class: "c", Size: &size} }, "set existingClaim, or class and size"},
		{"neither claim nor class", func(m *v1alpha1.Model) { m.Spec.Storage = v1alpha1.StorageSpec{} }, "set existingClaim, or class and size"},
		{"class without size", func(m *v1alpha1.Model) { m.Spec.Storage = v1alpha1.StorageSpec{Class: "c"} }, "size is required"},
		{"class with size", func(m *v1alpha1.Model) { m.Spec.Storage = v1alpha1.StorageSpec{Class: "c", Size: &size} }, ""},
		{"short checksum", func(m *v1alpha1.Model) { m.Spec.Artifacts[0].SHA256 = "abc" }, "sha256"},
		{"branch instead of commit", func(m *v1alpha1.Model) { m.Spec.Artifacts[0].Source.HuggingFace.Revision = "main" }, "revision"},
		{"unknown engine", func(m *v1alpha1.Model) { m.Spec.Runtime.Engine = "vllm" }, "engine"},
		{"path traversal", func(m *v1alpha1.Model) { m.Spec.Artifacts[0].Source.HuggingFace.Path = "../x" }, "path"},
		{"zero slots", func(m *v1alpha1.Model) { m.Spec.Serving.MaxConcurrentSlots = 0 }, "maxConcurrentSlots"},
		{"info: dense and mixture-of-experts parameter counts", func(m *v1alpha1.Model) {
			m.Spec.Info = &v1alpha1.ModelInfo{Name: "qwen4-35b-a3b", Parameters: "35B A3B", Quantization: "IQ4R-V4"}
		}, ""},
		{"info: dense count", func(m *v1alpha1.Model) { m.Spec.Info = &v1alpha1.ModelInfo{Parameters: "27B"} }, ""},
		{"info: parameters in words", func(m *v1alpha1.Model) { m.Spec.Info = &v1alpha1.ModelInfo{Parameters: "35 billion"} }, "parameters"},
		{"info: name with a space", func(m *v1alpha1.Model) { m.Spec.Info = &v1alpha1.ModelInfo{Name: "qwen 4"} }, "name"},
		{"upper-case hardware", func(m *v1alpha1.Model) { m.Spec.Hardware = "Mana" }, "hardware"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := mk(fmt.Sprintf("v%d-default", i))
			c.mutate(m)
			err := k.Create(ctx, m)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("rejected a valid object: %v", err)
			case c.wantErr != "" && err == nil:
				t.Fatalf("accepted an invalid object")
			case c.wantErr != "" && !strings.Contains(err.Error(), c.wantErr):
				t.Fatalf("error %q does not mention %q", err, c.wantErr)
			}
			if err == nil {
				got := &v1alpha1.Model{}
				_ = k.Get(ctx, client.ObjectKeyFromObject(m), got)
				if got.Spec.State != v1alpha1.StateRunning || got.Spec.Runtime.StartupTimeoutSeconds != 900 {
					t.Errorf("defaults not applied: state=%q startup=%d", got.Spec.State, got.Spec.Runtime.StartupTimeoutSeconds)
				}
			}
		})
	}
}

func TestHardwareValidation(t *testing.T) {
	ctx := context.Background()
	hw := &v1alpha1.Hardware{ObjectMeta: metav1.ObjectMeta{Name: "hwval", Namespace: ns}, Spec: v1alpha1.HardwareSpec{Node: "n", Device: &v1alpha1.DeviceSpec{Resource: "amd.com/gpu"}}}
	if err := k.Create(ctx, hw); err != nil {
		t.Fatal(err)
	}
	_ = k.Get(ctx, client.ObjectKeyFromObject(hw), hw)
	if hw.Spec.Device.Count != 1 {
		t.Errorf("device count default = %d", hw.Spec.Device.Count)
	}
	bad := &v1alpha1.Hardware{ObjectMeta: metav1.ObjectMeta{Name: "hwbad", Namespace: ns}}
	if err := k.Create(ctx, bad); err == nil {
		t.Error("a Hardware without a node must be rejected")
	}
}

func TestReconcileAgainstARealAPIServer(t *testing.T) {
	ctx := context.Background()
	if err := k.Create(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "weights", Namespace: ns},
		Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}}}); err != nil {
		t.Fatal(err)
	}
	if err := k.Create(ctx, &v1alpha1.Hardware{ObjectMeta: metav1.ObjectMeta{Name: "rt", Namespace: ns},
		Spec: v1alpha1.HardwareSpec{Node: "node-x", Device: &v1alpha1.DeviceSpec{Resource: "amd.com/gpu"}}}); err != nil {
		t.Fatal(err)
	}
	m := mk("rt-default")
	if err := k.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	key := workload.TargetsKey(m)
	nn := func(name string) types.NamespacedName { return types.NamespacedName{Namespace: ns, Name: name} }

	// the fetch Job and its ConfigMap appear, owned by the Model
	job := &batchv1.Job{}
	waitFor(t, "fetch job", func() bool { return k.Get(ctx, nn(workload.FetchName(m, key)), job) == nil })
	if len(job.OwnerReferences) != 1 || job.OwnerReferences[0].Name != m.Name {
		t.Errorf("owner = %+v", job.OwnerReferences)
	}
	if job.Spec.Template.Spec.NodeSelector["kubernetes.io/hostname"] != "node-x" {
		t.Errorf("nodeSelector = %v", job.Spec.Template.Spec.NodeSelector)
	}

	// play the Job controller
	now := metav1.Now()
	job.Status = batchv1.JobStatus{StartTime: &now, CompletionTime: &now, Succeeded: 1,
		Conditions: []batchv1.JobCondition{{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue}, {Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}
	if err := k.Status().Update(ctx, job); err != nil {
		t.Fatalf("job status: %v", err)
	}

	// the server appears; play the Deployment controller
	dep := &appsv1.Deployment{}
	waitFor(t, "deployment", func() bool { return k.Get(ctx, nn(m.Name), dep) == nil })
	if q := dep.Spec.Template.Spec.Containers[0].Resources.Limits["amd.com/gpu"]; q.Value() != 1 {
		t.Errorf("device limit missing: %v", dep.Spec.Template.Spec.Containers[0].Resources.Limits)
	}
	waitFor(t, "deployment status write", func() bool {
		if err := k.Get(ctx, nn(m.Name), dep); err != nil {
			return false
		}
		dep.Status = appsv1.DeploymentStatus{ObservedGeneration: dep.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
		return k.Status().Update(ctx, dep) == nil
	})
	got := &v1alpha1.Model{}
	waitFor(t, "Ready", func() bool { return k.Get(ctx, nn(m.Name), got) == nil && got.Status.Ready })
	if got.Status.Phase != v1alpha1.PhaseReady || got.Status.PublicID != "rt/default" || got.Status.Effective == nil || got.Status.Effective.ContextTokens != 4096 {
		t.Errorf("status = %+v", got.Status)
	}

	// the hardware reports it
	hw := &v1alpha1.Hardware{}
	waitFor(t, "hardware status", func() bool {
		return k.Get(ctx, nn("rt"), hw) == nil && len(hw.Status.Models) == 1 && hw.Status.QueueLimit == 2
	})

	// stop it
	waitFor(t, "stop", func() bool {
		if k.Get(ctx, nn(m.Name), got) != nil {
			return false
		}
		got.Spec.State = v1alpha1.StateStopped
		return k.Update(ctx, got) == nil
	})
	waitFor(t, "replicas 0", func() bool { return k.Get(ctx, nn(m.Name), dep) == nil && *dep.Spec.Replicas == 0 })
}

// A server that is up must not be rewritten on every reconcile: each Update of a Deployment bumps its generation (also for an
// annotation change), the Deployment controller re-adds what we dropped, and the two fight forever (seen in the cluster).
func TestReconcileDoesNotRewriteAnUpToDateDeployment(t *testing.T) {
	ctx := context.Background()
	if err := k.Create(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "weights-stable", Namespace: ns},
		Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}}}); err != nil {
		t.Fatal(err)
	}
	m := mk("stable-default")
	m.Spec.Storage = v1alpha1.StorageSpec{ExistingClaim: "weights-stable"}
	m.Spec.Artifacts = nil // nothing to download: the server appears at once
	if err := k.Create(ctx, &v1alpha1.Hardware{ObjectMeta: metav1.ObjectMeta{Name: "stable", Namespace: ns}, Spec: v1alpha1.HardwareSpec{Node: "node-s"}}); err != nil {
		t.Fatal(err)
	}
	if err := k.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	nn := types.NamespacedName{Namespace: ns, Name: m.Name}
	dep := &appsv1.Deployment{}
	waitFor(t, "deployment", func() bool { return k.Get(ctx, nn, dep) == nil })
	// play the Deployment controller: add its revision annotation (metadata), as the real one does, and report the rollout done
	waitFor(t, "kcm annotation", func() bool {
		if k.Get(ctx, nn, dep) != nil {
			return false
		}
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations["deployment.kubernetes.io/revision"] = "1"
		return k.Update(ctx, dep) == nil
	})
	waitFor(t, "status", func() bool {
		if k.Get(ctx, nn, dep) != nil {
			return false
		}
		dep.Status = appsv1.DeploymentStatus{ObservedGeneration: dep.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
		return k.Status().Update(ctx, dep) == nil
	})
	time.Sleep(500 * time.Millisecond)
	if err := k.Get(ctx, nn, dep); err != nil {
		t.Fatal(err)
	}
	gen := dep.Generation
	// five more reconciles of the Model
	for i := 0; i < 5; i++ {
		cur := &v1alpha1.Model{}
		waitFor(t, "touch", func() bool {
			if k.Get(ctx, nn, cur) != nil {
				return false
			}
			if cur.Annotations == nil {
				cur.Annotations = map[string]string{}
			}
			cur.Annotations["touch"] = fmt.Sprint(i)
			return k.Update(ctx, cur) == nil
		})
		time.Sleep(300 * time.Millisecond)
	}
	if err := k.Get(ctx, nn, dep); err != nil {
		t.Fatal(err)
	}
	if dep.Generation != gen {
		t.Errorf("the Deployment was rewritten by reconciles that changed nothing: generation %d -> %d", gen, dep.Generation)
	}
	if dep.Annotations["deployment.kubernetes.io/revision"] != "1" {
		t.Errorf("the Deployment controller's annotation was removed: %v", dep.Annotations)
	}
}
