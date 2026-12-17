package controller

// The operator's permissions, in one place. controller-gen turns these into config/rbac/role.yaml (a Role in the
// models namespace, plus a ClusterRole for the Node reads); the cluster-gitops app copies them.
//
// Hardware and Model objects: read, and write status.
// +kubebuilder:rbac:groups=models.johnsonlab.dev,resources=models;hardware,verbs=get;list;watch,namespace=models
// +kubebuilder:rbac:groups=models.johnsonlab.dev,resources=models/status;hardware/status,verbs=get;update;patch,namespace=models
// +kubebuilder:rbac:groups=models.johnsonlab.dev,resources=models/finalizers,verbs=update,namespace=models
//
// What it creates for a Model: the server, its fetch Jobs, services and config, and (only when asked) the volume.
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete,namespace=models
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete,namespace=models
// +kubebuilder:rbac:groups="",resources=services;configmaps,verbs=get;list;watch;create;update;patch;delete,namespace=models
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;create,namespace=models
//
// Nodes: readiness of a Hardware's node, and resolving a Node name as hardware for CPU-only models.
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
//
// Download progress: the tail of a fetch Job's pod log.
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch,namespace=models
// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get,namespace=models
