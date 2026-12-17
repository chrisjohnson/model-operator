package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// HardwareReconciler fills in a Hardware's status: node readiness, the models placed on it and its queue limit.
type HardwareReconciler struct {
	client.Client
	Namespace string
}

// NodeIndex is the field index of Hardware by spec.node.
const NodeIndex = "spec.node"

// SetupWithManager registers the controller.
func (r *HardwareReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.Hardware{}, NodeIndex, func(o client.Object) []string {
		return []string{o.(*v1alpha1.Hardware).Spec.Node}
	}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Hardware{}).
		Watches(&corev1.Node{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
			var list v1alpha1.HardwareList
			if err := r.List(ctx, &list, client.InNamespace(r.Namespace), client.MatchingFields{NodeIndex: o.GetName()}); err != nil {
				return nil
			}
			return requests(list.Items)
		})).
		Watches(&v1alpha1.Model{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
			return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace(), Name: o.(*v1alpha1.Model).Spec.Hardware}}}
		})).
		Complete(r)
}

func requests(hw []v1alpha1.Hardware) []reconcile.Request {
	out := make([]reconcile.Request, 0, len(hw))
	for _, h := range hw {
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: h.Namespace, Name: h.Name}})
	}
	return out
}

// Reconcile implements reconcile.Reconciler.
func (r *HardwareReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var hw v1alpha1.Hardware
	if err := r.Get(ctx, req.NamespacedName, &hw); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// copy the conditions: SetStatusCondition edits in place, and sharing the slice made the "did anything change" check below compare a thing with itself
	st := v1alpha1.HardwareStatus{ObservedGeneration: hw.Generation, Conditions: append([]metav1.Condition(nil), hw.Status.Conditions...)}

	var node corev1.Node
	nodeFound := false
	switch err := r.Get(ctx, types.NamespacedName{Name: hw.Spec.Node}, &node); {
	case err == nil:
		nodeFound = true
		for _, c := range node.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				st.NodeReady = true
			}
		}
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, err
	}

	var models v1alpha1.ModelList
	if err := r.List(ctx, &models, client.InNamespace(hw.Namespace), client.MatchingFields{HardwareIndex: hw.Name}); err != nil {
		return ctrl.Result{}, err
	}
	var slots int32
	for _, m := range models.Items {
		st.Models = append(st.Models, m.PublicID())
		if m.Spec.State != v1alpha1.StateStopped {
			slots += m.Spec.Serving.MaxConcurrentSlots
		}
	}
	sort.Strings(st.Models)

	// The device: is it on the node, and do the running models ask for more than the node has?
	if hw.Spec.Device != nil {
		want := hw.Spec.Device.Count
		if want == 0 {
			want = 1
		}
		have := int64(0)
		if q, ok := node.Status.Allocatable[corev1.ResourceName(hw.Spec.Device.Resource)]; ok && nodeFound {
			have = q.Value()
		}
		running := int64(0)
		var names []string
		for _, m := range models.Items {
			if m.Spec.State != v1alpha1.StateStopped {
				running++
				names = append(names, m.PublicID())
			}
		}
		sort.Strings(names)
		cond := metav1.Condition{Type: "DeviceAvailable", ObservedGeneration: hw.Generation}
		if have >= int64(want) {
			cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, "Allocatable", fmt.Sprintf("node %s offers %d %s", hw.Spec.Node, have, hw.Spec.Device.Resource)
		} else {
			cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "NotOffered", fmt.Sprintf("node %s offers %d %s, a model needs %d (is the device plugin running?)", hw.Spec.Node, have, hw.Spec.Device.Resource, want)
		}
		meta.SetStatusCondition(&st.Conditions, cond)
		over := metav1.Condition{Type: "Oversubscribed", ObservedGeneration: hw.Generation}
		if have > 0 && running*int64(want) > have {
			over.Status, over.Reason, over.Message = metav1.ConditionTrue, "TooManyRunning", fmt.Sprintf("%d running models (%s) each need %d %s, the node offers %d: only some can start; stop the others (spec.state: Stopped)", running, strings.Join(names, ", "), want, hw.Spec.Device.Resource, have)
		} else {
			over.Status, over.Reason, over.Message = metav1.ConditionFalse, "Fits", "running models fit the device"
		}
		meta.SetStatusCondition(&st.Conditions, over)
	}
	st.QueueLimit = slots
	if hw.Spec.Queue != nil && hw.Spec.Queue.Limit != nil {
		st.QueueLimit = *hw.Spec.Queue.Limit
	}

	if equality.Semantic.DeepEqual(hw.Status, st) {
		return ctrl.Result{}, nil
	}
	hw.Status = st
	return ctrl.Result{}, r.Status().Update(ctx, &hw)
}
