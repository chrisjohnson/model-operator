package controller

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
	"github.com/chrisjohnson/model-operator/internal/workload"
)

const ns = "models"

func scheme(t *testing.T) *runtime.Scheme {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func hex(c byte, n int) string { return strings.Repeat(string(c), n) }

func newModel() *v1alpha1.Model {
	return &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "mana-vault-default", Namespace: ns, Generation: 1},
		Spec: v1alpha1.ModelSpec{
			Hardware: "mana-vault", Name: "default", State: v1alpha1.StateRunning,
			Serving: v1alpha1.ServingSpec{ContextTokens: 4096, MaxOutputTokens: 512, MaxConcurrentSlots: 2},
			Runtime: v1alpha1.RuntimeSpec{Engine: "fake", Image: "op@sha256:1", Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}},
			Storage: v1alpha1.StorageSpec{ExistingClaim: "weights"},
			Artifacts: []v1alpha1.ArtifactSpec{{Name: "weights", SHA256: hex('a', 64), SizeBytes: 5,
				Source: v1alpha1.ArtifactSource{HuggingFace: &v1alpha1.HuggingFaceSource{Repo: "o/r", Revision: hex('b', 40), Path: "m.bin"}}}},
		},
	}
}

func newHardware() *v1alpha1.Hardware {
	return &v1alpha1.Hardware{
		ObjectMeta: metav1.ObjectMeta{Name: "mana-vault", Namespace: ns},
		Spec:       v1alpha1.HardwareSpec{Node: "mox-pearl", Device: &v1alpha1.DeviceSpec{Resource: "amd.com/gpu", Count: 1}},
	}
}

func harness(t *testing.T, objs ...client.Object) (*ModelReconciler, client.Client) {
	t.Helper()
	s := scheme(t)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.Model{}, &v1alpha1.Hardware{}, &appsv1.Deployment{}, &batchv1.Job{}).Build()
	return &ModelReconciler{Client: c, Scheme: s, Options: workload.Options{DownloaderImage: "dl@sha256:1"}}, c
}

func step(t *testing.T, r *ModelReconciler, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

func get[T client.Object](t *testing.T, c client.Client, obj T, name string) T {
	t.Helper()
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, obj); err != nil {
		t.Fatalf("get %T %s: %v", obj, name, err)
	}
	return obj
}

func claim() *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "weights", Namespace: ns}}
}

func completeJob(t *testing.T, c client.Client, name string) {
	t.Helper()
	j := get(t, c, &batchv1.Job{}, name)
	j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	j.Status.Succeeded = 1
	if err := c.Status().Update(context.Background(), j); err != nil {
		t.Fatal(err)
	}
}

func makeAvailable(t *testing.T, c client.Client, name string) {
	t.Helper()
	d := get(t, c, &appsv1.Deployment{}, name)
	n := *d.Spec.Replicas
	d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: n, UpdatedReplicas: n, AvailableReplicas: n, ReadyReplicas: n}
	if err := c.Status().Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

// startRollout does what the API server and the Deployment controller do after a spec change: bump the generation and
// leave the status behind until the new pods are up (the fake client does neither).
func startRollout(t *testing.T, c client.Client, name string) {
	t.Helper()
	d := get(t, c, &appsv1.Deployment{}, name)
	old := d.Generation
	d.Generation = old + 1
	if err := c.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	d = get(t, c, &appsv1.Deployment{}, name)
	d.Status = appsv1.DeploymentStatus{ObservedGeneration: old, Replicas: 1, UpdatedReplicas: 0, AvailableReplicas: 0}
	if err := c.Status().Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownHardwarePending(t *testing.T) {
	r, c := harness(t, newModel(), claim())
	if res := step(t, r, "mana-vault-default"); res.RequeueAfter == 0 {
		t.Error("should retry while the hardware is missing")
	}
	m := get(t, c, &v1alpha1.Model{}, "mana-vault-default")
	if m.Status.Phase != v1alpha1.PhasePending || m.Status.Ready {
		t.Errorf("status = %+v", m.Status)
	}
	if m.Status.PublicID != "mana-vault/default" {
		t.Errorf("publicId = %q", m.Status.PublicID)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "mana-vault-default"}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Error("no workload without hardware")
	}
}

func TestCPUModelUsesNodeName(t *testing.T) {
	m := newModel()
	m.Spec.Hardware, m.Name = "mox-pearl", "mox-pearl-default"
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "mox-pearl"}}
	r, c := harness(t, m, claim(), node)
	step(t, r, m.Name)
	j := get(t, c, &batchv1.Job{}, workload.FetchName(m, workload.TargetsKey(m)))
	if j.Spec.Template.Spec.NodeSelector["kubernetes.io/hostname"] != "mox-pearl" {
		t.Errorf("nodeSelector = %v", j.Spec.Template.Spec.NodeSelector)
	}
}

func TestFullLifecycle(t *testing.T) {
	m := newModel()
	r, c := harness(t, m, newHardware(), claim())
	key := workload.TargetsKey(m)
	fetch := workload.FetchName(m, key)

	// 1. first pass: a fetch Job and its ConfigMap, no server yet
	step(t, r, m.Name)
	get(t, c, &batchv1.Job{}, fetch)
	get(t, c, &corev1.ConfigMap{}, fetch)
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: m.Name}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Fatal("server must wait for the download")
	}
	if got := get(t, c, &v1alpha1.Model{}, m.Name); got.Status.Phase != v1alpha1.PhasePending {
		t.Errorf("phase = %s", got.Status.Phase)
	}

	// 2. downloading
	j := get(t, c, &batchv1.Job{}, fetch)
	j.Status.Active = 1
	_ = c.Status().Update(context.Background(), j)
	step(t, r, m.Name)
	if got := get(t, c, &v1alpha1.Model{}, m.Name); got.Status.Phase != v1alpha1.PhaseDownloading || got.Status.Artifacts[0].State != v1alpha1.ArtifactDownloading {
		t.Errorf("status = %+v", got.Status)
	}

	// 3. verified: the server is created
	completeJob(t, c, fetch)
	step(t, r, m.Name)
	d := get(t, c, &appsv1.Deployment{}, m.Name)
	if d.Spec.Template.Spec.NodeSelector["kubernetes.io/hostname"] != "mox-pearl" {
		t.Error("placement")
	}
	if q := d.Spec.Template.Spec.Containers[0].Resources.Limits["amd.com/gpu"]; q.Value() != 1 {
		t.Error("device limit")
	}
	if len(d.OwnerReferences) == 0 || !ptr.Deref(d.OwnerReferences[0].Controller, false) {
		t.Error("deployment must be owned by the Model")
	}
	get(t, c, &corev1.Service{}, m.Name)
	if got := get(t, c, &v1alpha1.Model{}, m.Name); got.Status.Phase != v1alpha1.PhaseStarting || got.Status.Ready {
		t.Errorf("phase = %s ready = %v", got.Status.Phase, got.Status.Ready)
	}

	// 4. available
	makeAvailable(t, c, m.Name)
	step(t, r, m.Name)
	got := get(t, c, &v1alpha1.Model{}, m.Name)
	if got.Status.Phase != v1alpha1.PhaseReady || !got.Status.Ready {
		t.Fatalf("status = %+v", got.Status)
	}
	if got.Status.Effective == nil || got.Status.Effective.ContextTokens != 4096 || got.Status.Effective.MaxConcurrentSlots != 2 {
		t.Errorf("effective = %+v", got.Status.Effective)
	}
	if got.Status.ArtifactsKey != key || got.Status.Endpoint != "http://mana-vault-default.models.svc:8080/v1" {
		t.Errorf("key/endpoint = %s %s", got.Status.ArtifactsKey, got.Status.Endpoint)
	}

	// 5. stopped: replicas 0, not ready
	got.Spec.State = v1alpha1.StateStopped
	got.Generation = 2
	if err := c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	step(t, r, m.Name)
	if d := get(t, c, &appsv1.Deployment{}, m.Name); *d.Spec.Replicas != 0 {
		t.Errorf("replicas = %d", *d.Spec.Replicas)
	}
	makeAvailable(t, c, m.Name)
	d = get(t, c, &appsv1.Deployment{}, m.Name)
	d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation}
	_ = c.Status().Update(context.Background(), d)
	step(t, r, m.Name)
	if got := get(t, c, &v1alpha1.Model{}, m.Name); got.Status.Phase != v1alpha1.PhaseStopped || got.Status.Ready {
		t.Errorf("status = %+v", got.Status)
	}
}

func TestShiftedTargetKeepsOldServerUntilVerified(t *testing.T) {
	m := newModel()
	r, c := harness(t, m, newHardware(), claim())
	oldKey := workload.TargetsKey(m)
	step(t, r, m.Name)
	completeJob(t, c, workload.FetchName(m, oldKey))
	step(t, r, m.Name)
	makeAvailable(t, c, m.Name)
	step(t, r, m.Name)

	// the target moves to a new revision
	cur := get(t, c, &v1alpha1.Model{}, m.Name)
	cur.Spec.Artifacts[0].Source.HuggingFace.Revision = hex('c', 40)
	cur.Spec.Artifacts[0].SHA256 = hex('d', 64)
	cur.Generation = 2
	if err := c.Update(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
	newKey := workload.TargetsKey(cur)
	if newKey == oldKey {
		t.Fatal("key must change")
	}
	step(t, r, m.Name)

	d := get(t, c, &appsv1.Deployment{}, m.Name)
	if d.Annotations[workload.AnnotationTargetsKey] != oldKey {
		t.Error("the running server must keep its old target set while the new one downloads")
	}
	got := get(t, c, &v1alpha1.Model{}, m.Name)
	if !got.Status.Ready || got.Status.Phase != v1alpha1.PhaseReady {
		t.Errorf("the old server is still serving: %+v", got.Status)
	}
	var retired, current int
	for _, a := range got.Status.Artifacts {
		if a.Retired {
			retired++
		} else {
			current++
		}
	}
	if retired != 1 || current != 1 {
		t.Errorf("artifacts = %+v", got.Status.Artifacts)
	}

	// new file verified: the Deployment moves to the new set; the prune waits until it serves
	completeJob(t, c, workload.FetchName(cur, newKey))
	step(t, r, m.Name)
	if d := get(t, c, &appsv1.Deployment{}, m.Name); d.Annotations[workload.AnnotationTargetsKey] != newKey {
		t.Error("deployment must follow the verified target set")
	}
	startRollout(t, c, m.Name)
	step(t, r, m.Name)
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: workload.PruneName(cur, newKey)}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Error("must not prune while the new pods are still rolling")
	}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: workload.PruneName(cur, newKey)}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Error("must not prune before the server runs on the new files")
	}
	makeAvailable(t, c, m.Name)
	step(t, r, m.Name)
	completeJob(t, c, workload.PruneName(cur, newKey))
	step(t, r, m.Name)
	got = get(t, c, &v1alpha1.Model{}, m.Name)
	for _, a := range got.Status.Artifacts {
		if a.Retired {
			t.Errorf("retired entry should be gone after the prune: %+v", got.Status.Artifacts)
		}
	}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: workload.FetchName(m, oldKey)}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Error("old fetch job should be cleaned up")
	}
}

func TestFailedDownloadIsDegraded(t *testing.T) {
	m := newModel()
	r, c := harness(t, m, newHardware(), claim())
	step(t, r, m.Name)
	j := get(t, c, &batchv1.Job{}, workload.FetchName(m, workload.TargetsKey(m)))
	j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Message: "BackoffLimitExceeded"}}
	_ = c.Status().Update(context.Background(), j)
	step(t, r, m.Name)
	if got := get(t, c, &v1alpha1.Model{}, m.Name); got.Status.Phase != v1alpha1.PhaseDegraded {
		t.Errorf("phase = %s", got.Status.Phase)
	}
}

func TestMissingClaimWaits(t *testing.T) {
	r, c := harness(t, newModel(), newHardware())
	if res := step(t, r, "mana-vault-default"); res.RequeueAfter == 0 {
		t.Error("should retry")
	}
	if got := get(t, c, &v1alpha1.Model{}, "mana-vault-default"); got.Status.Phase != v1alpha1.PhasePending {
		t.Errorf("phase = %s", got.Status.Phase)
	}
}

func TestHardwareStatus(t *testing.T) {
	m := newModel()
	m2 := newModel()
	m2.Name, m2.Spec.Name, m2.Spec.Serving.MaxConcurrentSlots = "mana-vault-classifier", "classifier", 3
	m3 := newModel()
	m3.Name, m3.Spec.Name, m3.Spec.State = "mana-vault-old", "old", v1alpha1.StateStopped
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "mox-pearl"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	s := scheme(t)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(m, m2, m3, newHardware(), node).
		WithStatusSubresource(&v1alpha1.Hardware{}).
		WithIndex(&v1alpha1.Model{}, HardwareIndex, func(o client.Object) []string { return []string{o.(*v1alpha1.Model).Spec.Hardware} }).Build()
	hr := &HardwareReconciler{Client: c, Namespace: ns}
	if _, err := hr.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "mana-vault"}}); err != nil {
		t.Fatal(err)
	}
	hw := get(t, c, &v1alpha1.Hardware{}, "mana-vault")
	if !hw.Status.NodeReady || hw.Status.QueueLimit != 5 { // 2 + 3; the stopped model adds nothing
		t.Errorf("status = %+v", hw.Status)
	}
	if len(hw.Status.Models) != 3 || hw.Status.Models[0] != "mana-vault/classifier" {
		t.Errorf("models = %v", hw.Status.Models)
	}
	// an explicit limit wins
	hw.Spec.Queue = &v1alpha1.QueueSpec{Limit: ptr.To[int32](1)}
	if err := c.Update(context.Background(), hw); err != nil {
		t.Fatal(err)
	}
	if _, err := hr.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "mana-vault"}}); err != nil {
		t.Fatal(err)
	}
	if got := get(t, c, &v1alpha1.Hardware{}, "mana-vault"); got.Status.QueueLimit != 1 {
		t.Errorf("queueLimit = %d", got.Status.QueueLimit)
	}
}

func TestHardwareDeviceConditions(t *testing.T) {
	m1 := newModel()
	m2 := newModel()
	m2.Name, m2.Spec.Name = "mana-vault-classifier", "classifier"
	s := scheme(t)
	hw := newHardware()
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "mox-pearl"}, Status: corev1.NodeStatus{
		Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("1")},
		Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(m1, m2, hw, node).WithStatusSubresource(&v1alpha1.Hardware{}).
		WithIndex(&v1alpha1.Model{}, HardwareIndex, func(o client.Object) []string { return []string{o.(*v1alpha1.Model).Spec.Hardware} }).Build()
	hr := &HardwareReconciler{Client: c, Namespace: ns}
	run := func() *v1alpha1.Hardware {
		if _, err := hr.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "mana-vault"}}); err != nil {
			t.Fatal(err)
		}
		return get(t, c, &v1alpha1.Hardware{}, "mana-vault")
	}
	cond := func(h *v1alpha1.Hardware, typ string) *metav1.Condition {
		for i := range h.Status.Conditions {
			if h.Status.Conditions[i].Type == typ {
				return &h.Status.Conditions[i]
			}
		}
		return nil
	}
	h := run()
	if c := cond(h, "DeviceAvailable"); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("DeviceAvailable = %+v", c)
	}
	if c := cond(h, "Oversubscribed"); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "mana-vault/classifier") {
		t.Errorf("two running models on one GPU must be reported: %+v", c)
	}
	// stop one: it fits
	cur := get(t, c, &v1alpha1.Model{}, m2.Name)
	cur.Spec.State = v1alpha1.StateStopped
	if err := c.Update(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
	if c := cond(run(), "Oversubscribed"); c.Status != metav1.ConditionFalse {
		t.Errorf("after stopping one: %+v", c)
	}
	// the device plugin is gone: the node offers none
	n := get2(t, c, &corev1.Node{}, "mox-pearl")
	n.Status.Allocatable = corev1.ResourceList{"amd.com/gpu": resource.MustParse("0")}
	if err := c.Status().Update(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	if c := cond(run(), "DeviceAvailable"); c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "device plugin") {
		t.Errorf("DeviceAvailable = %+v", c)
	}
}

func get2[T client.Object](t *testing.T, c client.Client, obj T, name string) T {
	t.Helper()
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestStartingModelReportsUnschedulable(t *testing.T) {
	m := newModel()
	r, c := harness(t, m, newHardware(), claim())
	step(t, r, m.Name)
	completeJob(t, c, workload.FetchName(m, workload.TargetsKey(m)))
	step(t, r, m.Name)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: ns, Labels: map[string]string{v1alpha1.ModelLabel: m.Name}},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/2 nodes are available: Insufficient amd.com/gpu."}}}}
	if err := c.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	step(t, r, m.Name)
	got := get(t, c, &v1alpha1.Model{}, m.Name)
	var found bool
	for _, cd := range got.Status.Conditions {
		if cd.Type == v1alpha1.ConditionWorkloadReady && cd.Reason == "Unschedulable" && strings.Contains(cd.Message, "amd.com/gpu") {
			found = true
		}
	}
	if !found {
		t.Errorf("conditions = %+v", got.Status.Conditions)
	}
}

func TestModelWithoutArtifactsStillGetsItsFetchConfigMap(t *testing.T) {
	m := newModel()
	m.Spec.Artifacts = nil
	r, c := harness(t, m, newHardware(), claim())
	step(t, r, m.Name)
	d := get(t, c, &appsv1.Deployment{}, m.Name) // nothing to download: the server starts at once
	// the init container mounts the fetch ConfigMap: without it the pod would sit in ContainerCreating
	cm := d.Spec.Template.Spec.Volumes[0].ConfigMap.Name
	get(t, c, &corev1.ConfigMap{}, cm)
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: cm}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Error("no artifacts, no download job")
	}
}
