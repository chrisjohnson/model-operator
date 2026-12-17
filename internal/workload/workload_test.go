package workload

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
	"github.com/chrisjohnson/model-operator/internal/engine"
)

func art(name, path string) v1alpha1.ArtifactSpec {
	return v1alpha1.ArtifactSpec{
		Name: name, SHA256: strings.Repeat("a", 64), SizeBytes: 10,
		Source: v1alpha1.ArtifactSource{HuggingFace: &v1alpha1.HuggingFaceSource{Repo: "o/r", Revision: strings.Repeat("b", 40), Path: path}},
	}
}

func model() *v1alpha1.Model {
	return &v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "mana-vault-default", Namespace: "models"},
		Spec: v1alpha1.ModelSpec{
			Hardware: "mana-vault", Name: "default",
			Serving: v1alpha1.ServingSpec{ContextTokens: 1000, MaxOutputTokens: 100, MaxConcurrentSlots: 2},
			Runtime: v1alpha1.RuntimeSpec{
				Engine: "fake", Image: "img@sha256:1",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
					Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
				},
				RuntimeClassName: func() *string { s := "memlock"; return &s }(),
			},
			Storage:   v1alpha1.StorageSpec{ExistingClaim: "weights"},
			Artifacts: []v1alpha1.ArtifactSpec{art("a", "a.rad"), art("b", "b.rad")},
		},
	}
}

var pl = Placement{NodeName: "mox-pearl", DeviceResource: "amd.com/gpu", DeviceCount: 1}

func TestTargetsKeyIgnoresOrderButNotContent(t *testing.T) {
	m := model()
	k1 := TargetsKey(m)
	m.Spec.Artifacts[0], m.Spec.Artifacts[1] = m.Spec.Artifacts[1], m.Spec.Artifacts[0]
	if TargetsKey(m) != k1 {
		t.Error("order changed the key")
	}
	m.Spec.Artifacts[0].Source.HuggingFace.Revision = strings.Repeat("c", 40)
	if TargetsKey(m) == k1 {
		t.Error("a shifted revision must change the key")
	}
}

func TestWeightsList(t *testing.T) {
	got := WeightsList(model())
	want := "o/r " + strings.Repeat("b", 40) + " a.rad " + strings.Repeat("a", 64) + " 10\n"
	if !strings.Contains(got, want) {
		t.Errorf("list missing line %q:\n%s", want, got)
	}
}

func TestDeployment(t *testing.T) {
	m := model()
	out, _ := engine.Fake{}.Render(m)
	d := Deployment(m, out, pl, TargetsKey(m), 1, Options{DownloaderImage: "dl"})
	ps := d.Spec.Template.Spec
	if ps.NodeSelector["kubernetes.io/hostname"] != "mox-pearl" {
		t.Errorf("nodeSelector = %v", ps.NodeSelector)
	}
	if q := ps.Containers[0].Resources.Limits["amd.com/gpu"]; q.Value() != 1 {
		t.Errorf("gpu limit = %v", q.String())
	}
	if *ps.RuntimeClassName != "memlock" || *ps.AutomountServiceAccountToken {
		t.Error("runtimeClass or automount wrong")
	}
	if *ps.Containers[0].SecurityContext.ReadOnlyRootFilesystem != true || *ps.SecurityContext.RunAsNonRoot != true {
		t.Error("hardening missing")
	}
	if d.Spec.Strategy.Type != "Recreate" {
		t.Error("must be Recreate")
	}
	if d.Labels["models.johnsonlab.dev/managed"] != "true" {
		t.Error("managed label missing")
	}
	// the init container must read the list of THIS target set
	if v := ps.Volumes[0].ConfigMap.Name; v != FetchName(m, TargetsKey(m)) {
		t.Errorf("fetch volume = %s", v)
	}
	if ps.Containers[0].StartupProbe.FailureThreshold != 90 {
		t.Errorf("startup failures = %d, want 90 (900s default / 10s)", ps.Containers[0].StartupProbe.FailureThreshold)
	}
}

func TestCPUModelHasNoDeviceLimit(t *testing.T) {
	m := model()
	out, _ := engine.Fake{}.Render(m)
	d := Deployment(m, out, Placement{NodeName: "mox-pearl"}, TargetsKey(m), 1, Options{})
	if _, ok := d.Spec.Template.Spec.Containers[0].Resources.Limits["amd.com/gpu"]; ok {
		t.Error("CPU model got a device limit")
	}
}

func TestConfigHashRollsOnChange(t *testing.T) {
	m := model()
	out, _ := engine.Radiance{}.Render(func() *v1alpha1.Model { c := m.DeepCopy(); c.Spec.Runtime.Engine = "radiance"; return c }())
	a := Deployment(m, out, pl, TargetsKey(m), 1, Options{}).Spec.Template.Annotations[configHashAnnotation]
	out.Files["radiance.yaml"] += "# changed\n"
	b := Deployment(m, out, pl, TargetsKey(m), 1, Options{}).Spec.Template.Annotations[configHashAnnotation]
	if a == b {
		t.Error("engine config change must roll the pod")
	}
}

func TestStoppedHasZeroReplicas(t *testing.T) {
	m := model()
	out, _ := engine.Fake{}.Render(m)
	if r := *Deployment(m, out, pl, TargetsKey(m), 0, Options{}).Spec.Replicas; r != 0 {
		t.Errorf("replicas = %d", r)
	}
}

func TestFetchJob(t *testing.T) {
	m := model()
	j := FetchJob(m, TargetsKey(m), pl, Options{DownloaderImage: "dl"})
	if j.Spec.Template.Labels["models.johnsonlab.dev/role"] != "downloader" {
		t.Error("downloader label missing (the network policy selects on it)")
	}
	env := j.Spec.Template.Spec.Containers[0].Env
	if len(env) != 2 || env[1].Name != "PRUNE" || env[1].Value != "0" {
		t.Errorf("env = %v", env)
	}
	if p := PruneJob(m, TargetsKey(m), pl, Options{}); p.Spec.Template.Spec.Containers[0].Env[1].Value != "1" || p.Name == j.Name || p.Spec.Template.Spec.Volumes[0].ConfigMap.Name != j.Name {
		t.Error("prune job must prune, have its own name and read the same list")
	}
	if j.Spec.Template.Spec.Volumes[1].PersistentVolumeClaim.ClaimName != "weights" {
		t.Error("claim")
	}
	cm := FetchConfigMap(m, TargetsKey(m))
	if cm.Name != j.Name || !strings.Contains(cm.Data["fetch-weights.sh"], "flock") {
		t.Error("fetch configmap does not match the job")
	}
}

func TestClaimNameAndPVC(t *testing.T) {
	m := model()
	if ClaimName(m) != "weights" {
		t.Error("existing claim")
	}
	m.Spec.Storage = v1alpha1.StorageSpec{Class: "local-path-retain", Size: func() *resource.Quantity { q := resource.MustParse("60Gi"); return &q }()}
	if ClaimName(m) != "mana-vault-default-weights" {
		t.Error("owned claim name")
	}
	if *PVC(m).Spec.StorageClassName != "local-path-retain" {
		t.Error("class")
	}
}

func TestEndpoint(t *testing.T) {
	if got := Endpoint(model()); got != "http://mana-vault-default.models.svc:8080/v1" {
		t.Error(got)
	}
}

func TestDeploymentRecordsWhatItWasBuiltFrom(t *testing.T) {
	m := model()
	out, _ := engine.Fake{}.Render(m)
	d := Deployment(m, out, pl, TargetsKey(m), 1, Options{})
	if d.Annotations[AnnotationTargetsKey] != TargetsKey(m) || d.Annotations[AnnotationContext] != "1000" || d.Annotations[AnnotationSlots] != "2" {
		t.Errorf("annotations = %v", d.Annotations)
	}
	if *d.Spec.ProgressDeadlineSeconds != 1200 {
		t.Errorf("progress deadline = %d", *d.Spec.ProgressDeadlineSeconds)
	}
}

func TestEngineConfigNameIsContentAddressed(t *testing.T) {
	m := model()
	a := engine.Output{Files: map[string]string{"x": "1"}}
	b := engine.Output{Files: map[string]string{"x": "2"}}
	if EngineConfigName(m, a) == EngineConfigName(m, b) || EngineConfigName(m, a) != EngineConfigName(m, a) {
		t.Error("config name must follow content")
	}
}
