package consumer

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

func mdl(hw, name string, slots int32, state v1alpha1.State, ready bool, aliases ...string) v1alpha1.Model {
	return v1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: hw + "-" + name, Namespace: "models"},
		Spec: v1alpha1.ModelSpec{Hardware: hw, Name: name, State: state, Aliases: aliases,
			Serving: v1alpha1.ServingSpec{ContextTokens: 1000, MaxOutputTokens: 100, MaxConcurrentSlots: slots}},
		Status: v1alpha1.ModelStatus{Ready: ready},
	}
}

func TestQueuePerHardware(t *testing.T) {
	cat := Build(nil, []v1alpha1.Model{
		mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense"),
		mdl("gilded-lotus", "default", 3, v1alpha1.StateRunning, true),
		mdl("gilded-lotus", "classifier", 1, v1alpha1.StateRunning, false),
		mdl("gilded-lotus", "old", 5, v1alpha1.StateStopped, false),
		mdl("mox-pearl", "default", 1, v1alpha1.StateRunning, true), // a CPU model: hardware is a node name, no Hardware object
	})
	if len(cat.Queues) != 3 {
		t.Fatalf("queues = %+v", cat.Queues)
	}
	byID := map[string]Queue{}
	for _, q := range cat.Queues {
		byID[q.ID] = q
	}
	if q := byID["gilded-lotus"]; q.Limit != 4 { // 3 + 1; the stopped model adds nothing
		t.Errorf("gilded-lotus limit = %d", q.Limit)
	}
	if q := byID["mana-vault"]; len(q.Models) != 2 || q.Models[0] != "mana-vault/default" || q.Models[1] != "medium-dense" {
		t.Errorf("aliases must route to the same queue: %v", q.Models)
	}
	if cat.Queues[0].ID != "gilded-lotus" || cat.Models[0].PublicID != "gilded-lotus/classifier" {
		t.Error("output must be sorted")
	}
}

func TestExplicitLimitWins(t *testing.T) {
	hw := []v1alpha1.Hardware{{ObjectMeta: metav1.ObjectMeta{Name: "mana-vault"}, Spec: v1alpha1.HardwareSpec{Queue: &v1alpha1.QueueSpec{Limit: ptr.To[int32](7)}}}}
	cat := Build(hw, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true)})
	if cat.Queues[0].Limit != 7 {
		t.Errorf("limit = %d", cat.Queues[0].Limit)
	}
}

func TestQueueTitleNamesHardwareInstancesAndDevice(t *testing.T) {
	hw := []v1alpha1.Hardware{{
		ObjectMeta: metav1.ObjectMeta{Name: "mana-vault"},
		Spec:       v1alpha1.HardwareSpec{Node: "mox-pearl", Device: &v1alpha1.DeviceSpec{Resource: "amd.com/gpu", Model: "R9700", Arch: "gfx1201"}},
	}}
	cat := Build(hw, []v1alpha1.Model{
		mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true),
		mdl("mana-vault", "old", 1, v1alpha1.StateStopped, false),
		mdl("mox-pearl", "classifier", 1, v1alpha1.StateRunning, true), // CPU model: no Hardware, no device tag
	})
	got := map[string]string{}
	for _, q := range cat.Queues {
		got[q.ID] = q.Title
	}
	if got["mana-vault"] != "mana-vault - default [R9700]" || got["mox-pearl"] != "mox-pearl - classifier" {
		t.Errorf("titles = %v", got)
	}
}
