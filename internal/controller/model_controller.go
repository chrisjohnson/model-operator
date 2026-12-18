// Package controller reconciles Hardware and Model.
package controller

import (
	"context"
	"crypto/sha256"
	hexenc "encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
	"github.com/chrisjohnson/model-operator/internal/engine"
	"github.com/chrisjohnson/model-operator/internal/workload"
)

const fieldOwner = "model-operator"

// ErrHardwareNotFound means spec.hardware names neither a Hardware nor a Node.
var ErrHardwareNotFound = errors.New("hardware not found")

// ModelReconciler makes a Model's volume, downloads, workload and status match its spec.
type ModelReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Options workload.Options
	// Pods reads a fetch Job's log for download progress. Optional: nil (as in unit tests) means no progress.
	Pods kubernetes.Interface
}

// HardwareIndex is the field index of Models by spec.hardware.
const HardwareIndex = "spec.hardware"

// SetupWithManager registers the controller.
func (r *ModelReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.Model{}, HardwareIndex, func(o client.Object) []string {
		return []string{o.(*v1alpha1.Model).Spec.Hardware}
	}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Model{}).
		Owns(&appsv1.Deployment{}).
		Owns(&batchv1.Job{}).
		Watches(&v1alpha1.Hardware{}, handler.EnqueueRequestsFromMapFunc(r.modelsOfHardware)).
		Complete(r)
}

func (r *ModelReconciler) modelsOfHardware(ctx context.Context, o client.Object) []reconcile.Request {
	var list v1alpha1.ModelList
	if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace()), client.MatchingFields{HardwareIndex: o.GetName()}); err != nil {
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for _, m := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: m.Namespace, Name: m.Name}})
	}
	return reqs
}

// Reconcile implements reconcile.Reconciler.
func (r *ModelReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	var m v1alpha1.Model
	if err := r.Get(ctx, req.NamespacedName, &m); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err) // children are garbage-collected through their owner reference
	}
	if !m.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	st := m.Status.DeepCopy()
	st.ObservedGeneration = m.Generation
	st.PublicID = m.PublicID()
	st.ServedModelName = m.ServedName()
	st.Endpoint = workload.Endpoint(&m)

	// 1. where
	pl, err := r.placement(ctx, &m)
	if err != nil {
		setCond(st, v1alpha1.ConditionHardwareResolved, metav1.ConditionFalse, "NotResolved", err.Error(), m.Generation)
		st.Phase, st.Ready = v1alpha1.PhasePending, false
		if uerr := r.updateStatus(ctx, &m, st); uerr != nil {
			return ctrl.Result{}, uerr
		}
		if errors.Is(err, ErrHardwareNotFound) {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil // the Hardware watch also wakes us
		}
		return ctrl.Result{}, err
	}
	setCond(st, v1alpha1.ConditionHardwareResolved, metav1.ConditionTrue, "Resolved", "node "+pl.NodeName, m.Generation)

	// 2. the volume
	if m.Spec.Storage.Class != "" {
		if err := r.createIfMissing(ctx, &m, workload.PVC(&m), false); err != nil {
			return ctrl.Result{}, err
		}
	} else {
		var pvc corev1.PersistentVolumeClaim
		if err := r.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: m.Spec.Storage.ExistingClaim}, &pvc); err != nil {
			if apierrors.IsNotFound(err) {
				setCond(st, v1alpha1.ConditionArtifactsReady, metav1.ConditionFalse, "ClaimMissing", fmt.Sprintf("persistentvolumeclaim %q not found", m.Spec.Storage.ExistingClaim), m.Generation)
				st.Phase, st.Ready = v1alpha1.PhasePending, false
				return ctrl.Result{RequeueAfter: 30 * time.Second}, r.updateStatus(ctx, &m, st)
			}
			return ctrl.Result{}, err
		}
	}

	// 3. downloads
	key := workload.TargetsKey(&m)
	fetchState, fetchMsg, err := r.ensureFetch(ctx, &m, key, pl)
	if err != nil {
		return ctrl.Result{}, err
	}
	artifactsReady := fetchState == v1alpha1.ArtifactReady
	st.Artifacts = mergeArtifacts(&m, st.Artifacts, fetchState, fetchMsg)
	if fetchState == v1alpha1.ArtifactDownloading {
		r.addProgress(ctx, &m, workload.FetchName(&m, key), st.Artifacts)
	}
	switch fetchState {
	case v1alpha1.ArtifactReady:
		setCond(st, v1alpha1.ConditionArtifactsReady, metav1.ConditionTrue, "Verified", "all targets downloaded and verified", m.Generation)
	case v1alpha1.ArtifactFailed:
		setCond(st, v1alpha1.ConditionArtifactsReady, metav1.ConditionFalse, "FetchFailed", fetchMsg, m.Generation)
	default:
		setCond(st, v1alpha1.ConditionArtifactsReady, metav1.ConditionFalse, string(fetchState), fetchMsg, m.Generation)
	}

	// 4. the workload. A changed target set does not touch a running server until the new files are verified.
	replicas := int32(1)
	if m.Spec.State == v1alpha1.StateStopped {
		replicas = 0
	}
	var dep appsv1.Deployment
	rolledOut := false // this pass created or changed the Deployment: its status below is about the previous spec
	depExists := true
	if err := r.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: m.Name}, &dep); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		depExists = false
	}
	if artifactsReady {
		// engine is deprecated: a Model with no engine uses the generic data-driven renderer (runtime.command/args/
		// env/configFiles + servingMap). A Model that still names an engine (radiance, fake) uses the compiled adapter
		// during the staged migration; see DESIGN-generic-engine.md.
		var out engine.Output
		var err error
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
			setCond(st, v1alpha1.ConditionWorkloadReady, metav1.ConditionFalse, "RenderFailed", err.Error(), m.Generation)
			st.Phase, st.Ready = v1alpha1.PhaseDegraded, false
			return ctrl.Result{}, r.updateStatus(ctx, &m, st)
		}
		if len(out.Files) > 0 {
			if err := r.createIfMissing(ctx, &m, workload.EngineConfigMap(&m, out), true); err != nil {
				return ctrl.Result{}, err
			}
		}
		if _, err := r.apply(ctx, &m, workload.Service(&m)); err != nil {
			return ctrl.Result{}, err
		}
		desired := workload.Deployment(&m, out, pl, key, replicas, r.Options)
		if rolledOut, err = r.apply(ctx, &m, desired); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Get(ctx, client.ObjectKeyFromObject(desired), &dep); err != nil {
			return ctrl.Result{}, err
		}
		depExists = true
	}

	// 5. status from what is running
	serving := depExists && deploymentServing(&dep)
	running := depExists && replicas > 0 && serving
	st.Ready = running
	if depExists {
		st.ArtifactsKey = dep.Annotations[workload.AnnotationTargetsKey]
		if running {
			ctxTok, _ := strconv.ParseInt(dep.Annotations[workload.AnnotationContext], 10, 64)
			slots, _ := strconv.ParseInt(dep.Annotations[workload.AnnotationSlots], 10, 32)
			st.Effective = &v1alpha1.Effective{ContextTokens: ctxTok, MaxConcurrentSlots: int32(slots)}
		}
	}
	switch {
	case m.Spec.State == v1alpha1.StateStopped && (!depExists || dep.Status.Replicas == 0):
		st.Phase = v1alpha1.PhaseStopped
		setCond(st, v1alpha1.ConditionWorkloadReady, metav1.ConditionFalse, "Stopped", "spec.state is Stopped", m.Generation)
	case running:
		st.Phase = v1alpha1.PhaseReady
		setCond(st, v1alpha1.ConditionWorkloadReady, metav1.ConditionTrue, "Available", "engine is serving", m.Generation)
	case fetchState == v1alpha1.ArtifactFailed || (depExists && deploymentFailed(&dep)):
		st.Phase = v1alpha1.PhaseDegraded
		setCond(st, v1alpha1.ConditionWorkloadReady, metav1.ConditionFalse, "Failed", failureMessage(fetchState, fetchMsg, &dep, depExists), m.Generation)
	case !artifactsReady:
		st.Phase = v1alpha1.PhaseDownloading
		if len(m.Spec.Artifacts) == 0 || fetchState == v1alpha1.ArtifactPending {
			st.Phase = v1alpha1.PhasePending
		}
		setCond(st, v1alpha1.ConditionWorkloadReady, metav1.ConditionFalse, "WaitingForArtifacts", "downloads are not finished", m.Generation)
	default:
		st.Phase = v1alpha1.PhaseStarting
		reason, msg := "Starting", "engine is starting"
		if why := r.unschedulable(ctx, &m); why != "" {
			reason, msg = "Unschedulable", why // typically the device is held by another pod, or its node lacks it
		}
		setCond(st, v1alpha1.ConditionWorkloadReady, metav1.ConditionFalse, reason, msg, m.Generation)
	}

	// 6. housekeeping once the server runs on this target set: prune old files, drop stale objects
	if running && !rolledOut && st.ArtifactsKey == key {
		done, err := r.prune(ctx, &m, key, pl, st)
		if err != nil {
			return ctrl.Result{}, err
		}
		if done {
			if err := r.cleanup(ctx, &m, key, &dep); err != nil {
				log.Error(err, "cleanup")
			}
		}
	}

	if err := r.updateStatus(ctx, &m, st); err != nil {
		return ctrl.Result{}, err
	}
	if fetchState == v1alpha1.ArtifactDownloading && r.Pods != nil {
		return ctrl.Result{RequeueAfter: time.Minute}, nil // the script prints progress once a minute
	}
	if rolledOut || (!running && replicas > 0) {
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil // pod and Job events wake us; this covers missed ones
	}
	return ctrl.Result{}, nil
}

// unschedulable returns the scheduler's message when one of the model's engine pods cannot be placed.
func (r *ModelReconciler) unschedulable(ctx context.Context, m *v1alpha1.Model) string {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(m.Namespace), client.MatchingLabels{v1alpha1.ModelLabel: m.Name}); err != nil {
		return ""
	}
	for _, p := range pods.Items {
		if p.Labels[v1alpha1.RoleLabel] == "downloader" {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
				return c.Message
			}
		}
	}
	return ""
}

// addProgress fills BytesDownloaded/BytesTotal of the artifact being downloaded from the tail of the fetch Job's log. Best effort: a
// log that cannot be read leaves the state as it was.
func (r *ModelReconciler) addProgress(ctx context.Context, m *v1alpha1.Model, job string, arts []v1alpha1.ArtifactStatus) {
	if r.Pods == nil {
		return
	}
	pods, err := r.Pods.CoreV1().Pods(m.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job})
	if err != nil || len(pods.Items) == 0 {
		return
	}
	tail := int64(2000) // the `fetch <path>` line that names the file was printed once, a long time ago in a long download
	stream, err := r.Pods.CoreV1().Pods(m.Namespace).GetLogs(pods.Items[len(pods.Items)-1].Name, &corev1.PodLogOptions{TailLines: &tail}).Stream(ctx)
	if err != nil {
		return
	}
	defer stream.Close()
	buf, _ := io.ReadAll(io.LimitReader(stream, 512<<10))
	p, ok := workload.ParseProgress(string(buf))
	if !ok {
		return
	}
	for i, a := range m.Spec.Artifacts {
		if a.Source.HuggingFace != nil && a.Source.HuggingFace.Path == p.Path {
			for j := range arts {
				if arts[j].Key == workload.ArtifactKey(m.Spec.Artifacts[i]) {
					arts[j].BytesDownloaded, arts[j].BytesTotal = p.BytesDownloaded, p.BytesTotal
					arts[j].Message = fmt.Sprintf("downloading: %d of %d MiB", p.BytesDownloaded>>20, p.BytesTotal>>20)
				}
			}
		}
	}
}

// placement resolves spec.hardware: a Hardware object, or else a Node's name (a CPU-only model).
func (r *ModelReconciler) placement(ctx context.Context, m *v1alpha1.Model) (workload.Placement, error) {
	var hw v1alpha1.Hardware
	err := r.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: m.Spec.Hardware}, &hw)
	if err == nil {
		pl := workload.Placement{NodeName: hw.Spec.Node, Tolerations: hw.Spec.Tolerations}
		if hw.Spec.Device != nil {
			pl.DeviceResource, pl.DeviceCount = hw.Spec.Device.Resource, hw.Spec.Device.Count
			if pl.DeviceCount == 0 {
				pl.DeviceCount = 1
			}
		}
		return pl, nil
	}
	if !apierrors.IsNotFound(err) {
		return workload.Placement{}, err
	}
	var node corev1.Node
	if err := r.Get(ctx, types.NamespacedName{Name: m.Spec.Hardware}, &node); err != nil {
		if apierrors.IsNotFound(err) {
			return workload.Placement{}, fmt.Errorf("%w: %q is neither a Hardware in %s nor a Node", ErrHardwareNotFound, m.Spec.Hardware, m.Namespace)
		}
		return workload.Placement{}, err
	}
	return workload.Placement{NodeName: node.Name}, nil
}

// ensureFetch makes the fetch ConfigMap and Job for the current target set exist and reports how far they are.
func (r *ModelReconciler) ensureFetch(ctx context.Context, m *v1alpha1.Model, key string, pl workload.Placement) (v1alpha1.ArtifactState, string, error) {
	// The ConfigMap is needed even with nothing to download: the server's init container mounts it.
	if err := r.createIfMissing(ctx, m, workload.FetchConfigMap(m, key), true); err != nil {
		return "", "", err
	}
	if len(m.Spec.Artifacts) == 0 {
		return v1alpha1.ArtifactReady, "no artifacts", nil
	}
	job := workload.FetchJob(m, key, pl, r.Options)
	if err := r.createIfMissing(ctx, m, job, true); err != nil {
		return "", "", err
	}
	var cur batchv1.Job
	if err := r.Get(ctx, client.ObjectKeyFromObject(job), &cur); err != nil {
		return "", "", err
	}
	return jobState(&cur)
}

func jobState(j *batchv1.Job) (v1alpha1.ArtifactState, string, error) {
	for _, c := range j.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return v1alpha1.ArtifactReady, "", nil
		case batchv1.JobFailed:
			return v1alpha1.ArtifactFailed, fmt.Sprintf("job %s failed: %s (see its pod logs)", j.Name, c.Message), nil
		}
	}
	if j.Status.Active > 0 || j.Status.Ready != nil && *j.Status.Ready > 0 {
		return v1alpha1.ArtifactDownloading, "job " + j.Name + " is running", nil
	}
	return v1alpha1.ArtifactPending, "job " + j.Name + " has not started", nil
}

// mergeArtifacts keeps one entry per current target (state taken from the Job) and marks targets that left the spec as
// retired: their files stay on the volume until a prune Job has run after the switch.
func mergeArtifacts(m *v1alpha1.Model, prev []v1alpha1.ArtifactStatus, state v1alpha1.ArtifactState, msg string) []v1alpha1.ArtifactStatus {
	now := metav1.Now()
	old := map[string]v1alpha1.ArtifactStatus{}
	for _, p := range prev {
		old[p.Key] = p
	}
	var out []v1alpha1.ArtifactStatus
	current := map[string]bool{}
	for _, a := range m.Spec.Artifacts {
		k := workload.ArtifactKey(a)
		current[k] = true
		e := v1alpha1.ArtifactStatus{Name: a.Name, Key: k, State: state, Message: msg, LastTransitionTime: &now}
		if p, ok := old[k]; ok && p.State == state && !p.Retired {
			e.LastTransitionTime = p.LastTransitionTime
		}
		out = append(out, e)
	}
	for _, p := range prev {
		if !current[p.Key] {
			p.Retired = true
			out = append(out, p)
		}
	}
	return out
}

// prune runs the prune Job when a retired target exists and reports whether nothing is left to prune.
func (r *ModelReconciler) prune(ctx context.Context, m *v1alpha1.Model, key string, pl workload.Placement, st *v1alpha1.ModelStatus) (bool, error) {
	retired := false
	for _, a := range st.Artifacts {
		retired = retired || a.Retired
	}
	if !retired {
		return true, nil
	}
	job := workload.PruneJob(m, key, pl, r.Options)
	if err := r.createIfMissing(ctx, m, job, true); err != nil {
		return false, err
	}
	var cur batchv1.Job
	if err := r.Get(ctx, client.ObjectKeyFromObject(job), &cur); err != nil {
		return false, err
	}
	state, _, _ := jobState(&cur)
	if state != v1alpha1.ArtifactReady {
		return false, nil
	}
	kept := st.Artifacts[:0]
	for _, a := range st.Artifacts {
		if !a.Retired {
			kept = append(kept, a)
		}
	}
	st.Artifacts = kept
	return true, nil
}

// cleanup deletes ConfigMaps and Jobs of earlier target sets and configs that nothing references any more.
func (r *ModelReconciler) cleanup(ctx context.Context, m *v1alpha1.Model, key string, dep *appsv1.Deployment) error {
	keep := map[string]bool{workload.FetchName(m, key): true, workload.PruneName(m, key): true}
	for _, v := range dep.Spec.Template.Spec.Volumes {
		if v.ConfigMap != nil {
			keep[v.ConfigMap.Name] = true
		}
	}
	sel := client.MatchingLabels{v1alpha1.ModelLabel: m.Name}
	var cms corev1.ConfigMapList
	if err := r.List(ctx, &cms, client.InNamespace(m.Namespace), sel); err != nil {
		return err
	}
	for i := range cms.Items {
		if !keep[cms.Items[i].Name] {
			if err := r.Delete(ctx, &cms.Items[i]); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
	}
	var jobs batchv1.JobList
	if err := r.List(ctx, &jobs, client.InNamespace(m.Namespace), sel); err != nil {
		return err
	}
	for i := range jobs.Items {
		if !keep[jobs.Items[i].Name] {
			if err := r.Delete(ctx, &jobs.Items[i], client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
	}
	return nil
}

// createIfMissing creates obj (owned by m when own is true) and leaves an existing one alone: Jobs are immutable, claims
// are never resized, and content-addressed ConfigMaps never change.
func (r *ModelReconciler) createIfMissing(ctx context.Context, m *v1alpha1.Model, obj client.Object, own bool) error {
	if own {
		if err := controllerutil.SetControllerReference(m, obj, r.Scheme); err != nil {
			return err
		}
	}
	err := r.Create(ctx, obj, client.FieldOwner(fieldOwner))
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// specHashAnnotation records a hash of what this controller last asked for. Comparing the live object with the desired one
// field by field never settled (the API server defaults and other controllers add fields), and an Update that drops what
// others added makes them add it back: the Deployment controller's revision annotation, in a loop that bumped the
// generation ten times a second (seen in the cluster, 2026-12-17). A hash of our own desired spec has no such trouble.
const specHashAnnotation = "models.johnsonlab.dev/spec-hash"

func specHash(spec any) (string, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hexenc.EncodeToString(sum[:8]), nil
}

// apply creates obj or, when what it last asked for differs from what it wants now, updates the fields it owns. It reports
// whether it wrote. Labels and annotations are merged into the live object: anything other controllers added stays.
func (r *ModelReconciler) apply(ctx context.Context, m *v1alpha1.Model, desired client.Object) (bool, error) {
	if err := controllerutil.SetControllerReference(m, desired, r.Scheme); err != nil {
		return false, err
	}
	switch want := desired.(type) {
	case *appsv1.Deployment:
		h, err := specHash(want.Spec)
		if err != nil {
			return false, err
		}
		if want.Annotations == nil {
			want.Annotations = map[string]string{}
		}
		want.Annotations[specHashAnnotation] = h
		var cur appsv1.Deployment
		err = r.Get(ctx, client.ObjectKeyFromObject(want), &cur)
		if apierrors.IsNotFound(err) {
			return true, r.Create(ctx, want, client.FieldOwner(fieldOwner))
		}
		if err != nil {
			return false, err
		}
		if cur.Annotations[specHashAnnotation] == h && mapsEqual(want.Labels, cur.Labels) {
			return false, nil
		}
		cur.Labels, cur.Annotations = mergeMaps(cur.Labels, want.Labels), mergeMaps(cur.Annotations, want.Annotations)
		cur.Spec.Replicas, cur.Spec.Strategy, cur.Spec.Selector = want.Spec.Replicas, want.Spec.Strategy, want.Spec.Selector
		cur.Spec.ProgressDeadlineSeconds, cur.Spec.Template = want.Spec.ProgressDeadlineSeconds, want.Spec.Template
		return true, r.Update(ctx, &cur, client.FieldOwner(fieldOwner))
	case *corev1.Service:
		h, err := specHash(want.Spec)
		if err != nil {
			return false, err
		}
		if want.Annotations == nil {
			want.Annotations = map[string]string{}
		}
		want.Annotations[specHashAnnotation] = h
		var cur corev1.Service
		err = r.Get(ctx, client.ObjectKeyFromObject(want), &cur)
		if apierrors.IsNotFound(err) {
			return true, r.Create(ctx, want, client.FieldOwner(fieldOwner))
		}
		if err != nil {
			return false, err
		}
		if cur.Annotations[specHashAnnotation] == h && mapsEqual(want.Labels, cur.Labels) {
			return false, nil
		}
		cur.Labels, cur.Annotations = mergeMaps(cur.Labels, want.Labels), mergeMaps(cur.Annotations, want.Annotations)
		cur.Spec.Selector, cur.Spec.Ports = want.Spec.Selector, want.Spec.Ports
		return true, r.Update(ctx, &cur, client.FieldOwner(fieldOwner))
	}
	return false, fmt.Errorf("apply: unsupported type %T", desired)
}

func mergeMaps(cur, want map[string]string) map[string]string {
	out := make(map[string]string, len(cur)+len(want))
	for k, v := range cur {
		out[k] = v
	}
	for k, v := range want {
		out[k] = v
	}
	return out
}

func mapsEqual(want, cur map[string]string) bool {
	for k, v := range want {
		if cur[k] != v {
			return false
		}
	}
	return true
}

func (r *ModelReconciler) updateStatus(ctx context.Context, m *v1alpha1.Model, st *v1alpha1.ModelStatus) error {
	if equality.Semantic.DeepEqual(m.Status, *st) {
		return nil
	}
	m.Status = *st
	return r.Status().Update(ctx, m)
}

// deploymentServing is true when every replica of the current template is up and available.
func deploymentServing(d *appsv1.Deployment) bool {
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	return d.Status.ObservedGeneration >= d.Generation && want > 0 &&
		d.Status.UpdatedReplicas >= want && d.Status.AvailableReplicas >= want && d.Status.Replicas == d.Status.UpdatedReplicas
}

func deploymentFailed(d *appsv1.Deployment) bool {
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			return true
		}
	}
	return false
}

func failureMessage(fs v1alpha1.ArtifactState, fm string, d *appsv1.Deployment, exists bool) string {
	if fs == v1alpha1.ArtifactFailed {
		return fm
	}
	if exists {
		for _, c := range d.Status.Conditions {
			if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse {
				return c.Message
			}
		}
	}
	return "workload failed"
}

func setCond(st *v1alpha1.ModelStatus, typ string, status metav1.ConditionStatus, reason, msg string, gen int64) {
	meta.SetStatusCondition(&st.Conditions, metav1.Condition{Type: typ, Status: status, Reason: reason, Message: msg, ObservedGeneration: gen})
}
