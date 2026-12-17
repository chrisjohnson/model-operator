// Package v1alpha1 holds the Hardware and Model APIs of the model operator.
// +kubebuilder:object:generate=true
// +groupName=models.johnsonlab.dev
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is the group and version of these types.
	GroupVersion = schema.GroupVersion{Group: "models.johnsonlab.dev", Version: "v1alpha1"}

	// SchemeBuilder registers the types.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

const (
	// ManagedLabel is on everything the controller creates; static network policy selects on it.
	ManagedLabel = "models.johnsonlab.dev/managed"
	// ModelLabel names the Model an object belongs to.
	ModelLabel = "models.johnsonlab.dev/model"
	// RoleLabel is "downloader" on fetch Job pods.
	RoleLabel = "models.johnsonlab.dev/role"
)
