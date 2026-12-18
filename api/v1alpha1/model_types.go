package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// State is the desired run state.
// +kubebuilder:validation:Enum=Running;Stopped
type State string

const (
	StateRunning State = "Running"
	StateStopped State = "Stopped"
)

// Phase summarises a Model.
// +kubebuilder:validation:Enum=Pending;Downloading;Starting;Ready;Stopped;Degraded
type Phase string

const (
	PhasePending     Phase = "Pending"
	PhaseDownloading Phase = "Downloading"
	PhaseStarting    Phase = "Starting"
	PhaseReady       Phase = "Ready"
	PhaseStopped     Phase = "Stopped"
	PhaseDegraded    Phase = "Degraded"
)

// Condition types.
const (
	ConditionHardwareResolved = "HardwareResolved"
	ConditionArtifactsReady   = "ArtifactsReady"
	ConditionWorkloadReady    = "WorkloadReady"
)

// ModelSpec is the desired state of one served model on one piece of hardware.
type ModelSpec struct {
	// Hardware is a Hardware object's name, or a Node's name for a CPU-only model.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Hardware string `json:"hardware"`

	// Name is this model's name on the hardware ("default" today). The public id is <hardware>/<name>.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// State is Running or Stopped (replicas 0, which frees the device).
	// +kubebuilder:default=Running
	State State `json:"state,omitempty"`

	// Aliases are extra names callers may use for this model (old role names while they migrate).
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Aliases []string `json:"aliases,omitempty"`

	// Info describes the weights for people (shorthand name, parameter count, quantisation). Nothing is derived from it:
	// it only shows in `kubectl get models`.
	// +optional
	Info *ModelInfo `json:"info,omitempty"`

	// Serving is the contract harnesses care about. It is the single source of truth: the engine adapter derives the
	// engine's own settings from it.
	Serving ServingSpec `json:"serving"`

	// Runtime says how the model is served.
	Runtime RuntimeSpec `json:"runtime"`

	// Storage is the volume the artifacts live on.
	Storage StorageSpec `json:"storage"`

	// Artifacts are the download targets (files). Each is tracked on its own in status.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=name
	Artifacts []ArtifactSpec `json:"artifacts,omitempty"`
}

// ModelInfo is descriptive: what the weights are, in the words people use for them.
type ModelInfo struct {
	// Name is the shorthand name, for example qwen4-35b-a3b.
	// +optional
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`
	Name string `json:"name,omitempty"`

	// Parameters is the parameter count, with the active count for a mixture of experts: "27B", "35B A3B".
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+)?[MBT]( A[0-9]+(\.[0-9]+)?[MBT])?$`
	Parameters string `json:"parameters,omitempty"`

	// Quantization is the weight format as the publisher names it: "IQ4R-V4", "Q4_K_M", "bf16".
	// +optional
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9._-]*$`
	Quantization string `json:"quantization,omitempty"`
}

// ServingSpec is what callers can count on.
type ServingSpec struct {
	// ContextTokens is the maximum context length.
	// +kubebuilder:validation:Minimum=1
	ContextTokens int64 `json:"contextTokens"`

	// MaxOutputTokens is the largest completion a harness should ask for.
	// +kubebuilder:validation:Minimum=1
	MaxOutputTokens int64 `json:"maxOutputTokens"`

	// MaxConcurrentSlots is how many requests the server decodes at once.
	// +kubebuilder:validation:Minimum=1
	MaxConcurrentSlots int32 `json:"maxConcurrentSlots"`

	// +optional
	Modalities *Modalities `json:"modalities,omitempty"`

	// +optional
	Capabilities Capabilities `json:"capabilities,omitempty"`
}

// Modalities lists what the model accepts and produces.
type Modalities struct {
	// +kubebuilder:default={text}
	Input []Modality `json:"input,omitempty"`
	// +kubebuilder:default={text}
	Output []Modality `json:"output,omitempty"`
}

// Modality is one kind of content.
// +kubebuilder:validation:Enum=text;image;audio;video;pdf
type Modality string

// Capabilities are boolean features harnesses switch on.
type Capabilities struct {
	// +optional
	Reasoning bool `json:"reasoning,omitempty"`
	// +optional
	ToolCalls bool `json:"toolCalls,omitempty"`
}

// RuntimeSpec describes the serving process. The engine is data, not code: image + command + args + env + config files
// + a servingMap that maps spec.serving onto the engine's own knob names. One generic renderer turns this into the
// container's launch spec; adding or changing an engine is a CR edit, never a Go change. See DESIGN-generic-engine.md.
type RuntimeSpec struct {
	// Engine selects a compiled adapter (radiance, fake). DEPRECATED: prefer the generic fields below (command, args,
	// env, configFiles, servingMap). Kept optional during the staged migration; removed once every Model is generic.
	// +optional
	// +kubebuilder:validation:Enum=radiance;fake
	Engine string `json:"engine,omitempty"`

	// Image is the engine image, pinned by digest.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// ServedModelName is the model id the engine answers to. Defaults to <hardware>-<name>.
	// +optional
	ServedModelName string `json:"servedModelName,omitempty"`

	// ModelArtifact names the artifact that is the model file. Defaults to the first artifact.
	// +optional
	ModelArtifact string `json:"modelArtifact,omitempty"`

	// Config is the engine's own configuration tree (radiance's one YAML file). DEPRECATED in favour of configFiles,
	// which handles any number of files; kept for the staged migration. The adapter/renderer overrides the keys that
	// spec.serving decides (context length, concurrent slots), the model path and the listen address.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	Config *apiextensionsv1.JSON `json:"config,omitempty"`

	// Command is the container's entrypoint. Empty keeps the image's own entrypoint. Placeholders ({{...}}) are resolved
	// against the serving/artifact context (see DESIGN-generic-engine.md).
	// +optional
	Command []string `json:"command,omitempty"`

	// Args are the container's arguments. Placeholders are resolved as in Command.
	// +optional
	Args []string `json:"args,omitempty"`

	// Env is static environment for the engine container. Placeholders are resolved as in Command. The serving-derived
	// variables (context, slots, max output) belong in servingMap.env, not here.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// ConfigFiles are rendered into the ConfigMap mounted at /config, keyed by filename. Each value is a template:
	// {{...}} placeholders (see ServingMap) are resolved by the renderer, so the serving-derived keys (context length,
	// slots, the model path) can be written inline where the engine expects them. Radiance puts its one radiance.yaml
	// here; halogen has none (it is env-driven).
	// +optional
	ConfigFiles map[string]string `json:"configFiles,omitempty"`

	// ServingMap maps spec.serving onto this engine's knobs, so the harness-facing contract stays the single source of
	// truth while each engine spells it its own way. The same {{...}} placeholders are available inline in command,
	// args, env and configFiles; servingMap.env is convenience for engines that take the serving values as flat env
	// vars (halogen: HALOGEN_CTX <- contextTokens) rather than inside a config file. An unknown placeholder field is a
	// reconcile error, not a silent default.
	// +optional
	ServingMap *ServingMap `json:"servingMap,omitempty"`

	// HealthPath serves 200 when the engine can take requests. Defaults to /health.
	// +optional
	HealthPath string `json:"healthPath,omitempty"`

	// MetricsPath serves Prometheus text ("" if the engine has none). Defaults to /metrics.
	// +optional
	MetricsPath string `json:"metricsPath,omitempty"`

	// Resources of the engine container. The hardware's device resource is added to limits for you.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// RuntimeClassName, for example memlock (granted per namespace by the cluster policy).
	// +optional
	RuntimeClassName *string `json:"runtimeClassName,omitempty"`

	// StartupTimeoutSeconds is how long the engine may take to become healthy (loading weights).
	// +optional
	// +kubebuilder:default=900
	// +kubebuilder:validation:Minimum=10
	StartupTimeoutSeconds int32 `json:"startupTimeoutSeconds,omitempty"`
}

// ServingMap maps spec.serving onto an engine's knobs. The values are Go templates over the context:
// .Serving.ContextTokens, .Serving.MaxOutputTokens, .Serving.MaxConcurrentSlots, .Port, .ModelFile, .ServedName.
// The same placeholders work inline in runtime.command, runtime.args, runtime.env and runtime.configFiles; this map
// is the flat-env convenience (halogen sets HALOGEN_CTX etc. here instead of in a config file).
type ServingMap struct {
	// Env maps an environment variable name to a template for its value (halogen: HALOGEN_CTX -> "{{ .Serving.ContextTokens }}").
	// +optional
	Env map[string]string `json:"env,omitempty"`
}

// StorageSpec chooses the volume. Exactly one of existingClaim, or class and size.
// +kubebuilder:validation:XValidation:rule="(has(self.existingClaim) && self.existingClaim != '') != (has(self.class) && self.class != '')",message="set existingClaim, or class and size"
// +kubebuilder:validation:XValidation:rule="!has(self.class) || self.class == '' || has(self.size)",message="size is required with class"
type StorageSpec struct {
	// ExistingClaim is a PersistentVolumeClaim in this namespace that holds the artifacts (adopting a volume).
	// +optional
	ExistingClaim string `json:"existingClaim,omitempty"`

	// Class is the StorageClass of a claim the controller creates and owns.
	// +optional
	Class string `json:"class,omitempty"`

	// Size is the requested size of that claim.
	// +optional
	Size *resource.Quantity `json:"size,omitempty"`
}

// ArtifactSpec is one file to download and verify.
type ArtifactSpec struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	Source ArtifactSource `json:"source"`

	// SHA256 of the file (for Hugging Face, the LFS oid).
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	SHA256 string `json:"sha256"`

	// SizeBytes of the file.
	// +kubebuilder:validation:Minimum=1
	SizeBytes int64 `json:"sizeBytes"`
}

// ArtifactSource says where the bytes come from.
type ArtifactSource struct {
	HuggingFace *HuggingFaceSource `json:"huggingFace"`
}

// HuggingFaceSource is a file of a Hugging Face repository at a full commit.
type HuggingFaceSource struct {
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`
	Repo string `json:"repo"`

	// Revision is a full 40-character commit (never a branch: the file must not change under the checksum).
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{40}$`
	Revision string `json:"revision"`

	// Path of the file in the repository (also its name on the volume). May contain "/" for a file in a subdirectory
	// (the fetch Job mkdir -p's the parent and downloads from the same path), e.g. tokenizer/tokenizer.json. Each
	// segment is [A-Za-z0-9._-]+; no leading/trailing slash, no empty segment, so ".." traversal is not expressible.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`
	Path string `json:"path"`
}

// ArtifactState is the progress of one artifact.
// +kubebuilder:validation:Enum=Pending;Downloading;Ready;Failed
type ArtifactState string

const (
	ArtifactPending     ArtifactState = "Pending"
	ArtifactDownloading ArtifactState = "Downloading"
	ArtifactReady       ArtifactState = "Ready"
	ArtifactFailed      ArtifactState = "Failed"
)

// ArtifactStatus tracks one download target. Targets are keyed by their identity (repo, revision, path, sha256), so a
// shifted target is a new entry and the old one stays, marked retired, until it is pruned.
type ArtifactStatus struct {
	Name string `json:"name"`

	// Key identifies the target: a hash of repo, revision, path and sha256.
	Key string `json:"key"`

	State ArtifactState `json:"state"`

	// Retired is true for a target that is no longer in the spec but whose file may still be on the volume.
	// +optional
	Retired bool `json:"retired,omitempty"`

	// +optional
	Message string `json:"message,omitempty"`

	// BytesDownloaded and BytesTotal are the download's progress while it runs (read from the fetch Job's log, about once a minute).
	// +optional
	BytesDownloaded int64 `json:"bytesDownloaded,omitempty"`
	// +optional
	BytesTotal int64 `json:"bytesTotal,omitempty"`

	// +optional
	LastTransitionTime *metav1.Time `json:"lastTransitionTime,omitempty"`
}

// Effective is what the running pod was started with.
type Effective struct {
	ContextTokens      int64 `json:"contextTokens,omitempty"`
	MaxConcurrentSlots int32 `json:"maxConcurrentSlots,omitempty"`
}

// ModelStatus is what the controller observed. Consumers (LiteLLM, take-a-number, harness sync) read it.
type ModelStatus struct {
	Phase Phase `json:"phase,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// PublicID is <hardware>/<name>: what consumers register.
	// +optional
	PublicID string `json:"publicId,omitempty"`

	// ServedModelName is the model id to send to the engine.
	// +optional
	ServedModelName string `json:"servedModelName,omitempty"`

	// Endpoint is the OpenAI-compatible base URL inside the cluster.
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// Ready is true while the engine is serving: consumers register a model only then.
	Ready bool `json:"ready"`

	// +optional
	Artifacts []ArtifactStatus `json:"artifacts,omitempty"`

	// ArtifactsKey is the hash of the target set the running workload was started with.
	// +optional
	ArtifactsKey string `json:"artifactsKey,omitempty"`

	// +optional
	Effective *Effective `json:"effective,omitempty"`

	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Model is one model served on one piece of hardware.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=mdl
// +kubebuilder:printcolumn:name="Public",type=string,JSONPath=`.status.publicId`
// +kubebuilder:printcolumn:name="Model",type=string,JSONPath=`.spec.info.name`
// +kubebuilder:printcolumn:name="Params",type=string,JSONPath=`.spec.info.parameters`
// +kubebuilder:printcolumn:name="Quant",type=string,JSONPath=`.spec.info.quantization`
// +kubebuilder:printcolumn:name="Context",type=integer,JSONPath=`.spec.serving.contextTokens`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.ready`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:printcolumn:name="State",type=string,priority=1,JSONPath=`.spec.state`
// +kubebuilder:printcolumn:name="Running Ctx",type=integer,priority=1,JSONPath=`.status.effective.contextTokens`
// +kubebuilder:printcolumn:name="Slots",type=integer,priority=1,JSONPath=`.spec.serving.maxConcurrentSlots`
// +kubebuilder:printcolumn:name="Max Out",type=integer,priority=1,JSONPath=`.spec.serving.maxOutputTokens`
// +kubebuilder:printcolumn:name="Input",type=string,priority=1,JSONPath=`.spec.serving.modalities.input`
// +kubebuilder:printcolumn:name="Weights",type=string,priority=1,JSONPath=`.spec.artifacts[0].source.huggingFace.repo`
// +kubebuilder:printcolumn:name="Engine",type=string,priority=1,JSONPath=`.spec.runtime.engine`
// +kubebuilder:validation:XValidation:rule="self.metadata.name == self.spec.hardware + '-' + self.spec.name",message="metadata.name must be <spec.hardware>-<spec.name>"
type Model struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelSpec   `json:"spec"`
	Status ModelStatus `json:"status,omitempty"`
}

// ModelList is a list of Model.
// +kubebuilder:object:root=true
type ModelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Model `json:"items"`
}

func init() { SchemeBuilder.Register(&Model{}, &ModelList{}) }

// PublicID is <hardware>/<name>.
func (m *Model) PublicID() string { return m.Spec.Hardware + "/" + m.Spec.Name }

// ServedName is the engine-side model id.
func (m *Model) ServedName() string {
	if m.Spec.Runtime.ServedModelName != "" {
		return m.Spec.Runtime.ServedModelName
	}
	return m.Spec.Hardware + "-" + m.Spec.Name
}
