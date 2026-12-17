package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// HardwareSpec describes a place models run: one accelerator on one node. CPU-only models need no Hardware object;
// their spec.hardware is just the node name.
type HardwareSpec struct {
	// Node is the Kubernetes node the hardware is in (the kubernetes.io/hostname label value).
	// +kubebuilder:validation:MinLength=1
	Node string `json:"node"`

	// Device is the extended resource that hands the accelerator to a pod (for example amd.com/gpu).
	// +optional
	Device *DeviceSpec `json:"device,omitempty"`

	// Tolerations are added to every pod placed here. Nothing is tainted today, so this is normally empty.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// Queue configures this hardware's take-a-number queue.
	// +optional
	Queue *QueueSpec `json:"queue,omitempty"`
}

// DeviceSpec is the extended resource of an accelerator.
type DeviceSpec struct {
	// Resource is the resource name, for example amd.com/gpu.
	// +kubebuilder:validation:MinLength=1
	Resource string `json:"resource"`

	// Model is the short name of the accelerator, as people say it: "R9700", "8060S". Shown next to the hardware name
	// (take-a-number's queue title, `kubectl get hw`). Not a marketing string: no vendor, no board maker.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Model string `json:"model,omitempty"`

	// Arch is the GPU architecture the engines target, for example gfx1201 (R9700) or gfx1151 (Strix Halo's 8060S).
	// Informational.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Arch string `json:"arch,omitempty"`

	// VRAMGiB is the memory on the accelerator itself (VRAM; for an APU, the share of system memory the GPU can address).
	// Informational. It is NOT the host RAM an engine also needs (pinned tables, caches): that is spec.resources on the Model.
	// +optional
	// +kubebuilder:validation:Minimum=0
	VRAMGiB int32 `json:"vramGiB,omitempty"`

	// Count is how many devices a model on this hardware requests.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	Count int32 `json:"count,omitempty"`
}

// QueueSpec tunes the hardware's queue.
type QueueSpec struct {
	// Limit overrides the number of concurrent requests the hardware admits. Unset means the sum of
	// spec.serving.maxConcurrentSlots of the running models on it.
	// +optional
	// +kubebuilder:validation:Minimum=1
	Limit *int32 `json:"limit,omitempty"`
}

// HardwareStatus is what the controller observed.
type HardwareStatus struct {
	// NodeReady is true while the node exists and is Ready.
	NodeReady bool `json:"nodeReady"`

	// QueueLimit is the computed concurrent-request limit for this hardware's queue.
	// +optional
	QueueLimit int32 `json:"queueLimit,omitempty"`

	// Models lists the public ids of the models placed here.
	// +optional
	Models []string `json:"models,omitempty"`

	// ObservedGeneration is the spec generation this status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Hardware is an accelerator on a node that models are placed on.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=hardware,singular=hardware,shortName=hw
// +kubebuilder:printcolumn:name="Device",type=string,JSONPath=`.spec.device.model`
// +kubebuilder:printcolumn:name="VRAM",type=integer,JSONPath=`.spec.device.vramGiB`
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=`.spec.node`
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.nodeReady`
// +kubebuilder:printcolumn:name="Queue",type=integer,JSONPath=`.status.queueLimit`
type Hardware struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   HardwareSpec   `json:"spec"`
	Status HardwareStatus `json:"status,omitempty"`
}

// HardwareList is a list of Hardware.
// +kubebuilder:object:root=true
type HardwareList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Hardware `json:"items"`
}

func init() { SchemeBuilder.Register(&Hardware{}, &HardwareList{}) }
