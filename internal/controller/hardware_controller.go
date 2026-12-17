package controller

import (
	"context"
	"sort"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/equality"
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
	st := v1alpha1.HardwareStatus{ObservedGeneration: hw.Generation, Conditions: hw.Status.Conditions}

	var node corev1.Node
	switch err := r.Get(ctx, types.NamespacedName{Name: hw.Spec.Node}, &node); {
	case err == nil:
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
