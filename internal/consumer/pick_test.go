package consumer

import (
	"testing"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

func withParameters(m v1alpha1.Model, parameters string) v1alpha1.Model {
	m.Spec.Info = &v1alpha1.ModelInfo{Parameters: parameters}
	return m
}

func TestPickModel(t *testing.T) {
	if _, ok := PickModel(Build(nil, nil)); ok {
		t.Error("empty catalog: want no pick")
	}

	// nothing available: a Stopped model and a Running one that is not ready
	none := Build(nil, []v1alpha1.Model{
		mdl("mana-vault", "default", 2, v1alpha1.StateStopped, false),
		mdl("brainstorm", "default", 1, v1alpha1.StateRunning, false),
	})
	if _, ok := PickModel(none); ok {
		t.Error("nothing Running and ready: want no pick")
	}

	// exactly one available: that one, even with no parameter info (the rule's first branch needs no count)
	one := Build(nil, []v1alpha1.Model{
		mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true),
		mdl("brainstorm", "default", 1, v1alpha1.StateStopped, false),
	})
	if m, ok := PickModel(one); !ok || m.PublicID != "mana-vault/default" {
		t.Errorf("single available model: got %v (ok=%v)", m.PublicID, ok)
	}

	// several available: the lowest active-param count (the real catalog today: 3B beats 6B)
	two := Build(nil, []v1alpha1.Model{
		withParameters(mdl("brainstorm", "default", 1, v1alpha1.StateRunning, true), "177B A6B"),
		withParameters(mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true), "35B A3B"),
	})
	if m, ok := PickModel(two); !ok || m.PublicID != "mana-vault/default" {
		t.Errorf("lowest active count: got %v (ok=%v)", m.PublicID, ok)
	}

	// a dense count competes as active = total
	dense := Build(nil, []v1alpha1.Model{
		withParameters(mdl("brainstorm", "default", 1, v1alpha1.StateRunning, true), "177B"),
		withParameters(mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true), "35B A3B"),
	})
	if m, ok := PickModel(dense); !ok || m.PublicID != "mana-vault/default" {
		t.Errorf("dense 177B vs 3B active: got %v (ok=%v)", m.PublicID, ok)
	}

	// a model with no count does not compete with one that has one
	mixed := Build(nil, []v1alpha1.Model{
		mdl("brainstorm", "default", 1, v1alpha1.StateRunning, true),
		withParameters(mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true), "35B A3B"),
	})
	if m, ok := PickModel(mixed); !ok || m.PublicID != "mana-vault/default" {
		t.Errorf("counted model wins over uncounted: got %v (ok=%v)", m.PublicID, ok)
	}

	// several available and none counted: no pick rather than a guess
	uncounted := Build(nil, []v1alpha1.Model{
		mdl("brainstorm", "default", 1, v1alpha1.StateRunning, true),
		mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true),
	})
	if _, ok := PickModel(uncounted); ok {
		t.Error("several available, none counted: want no pick")
	}

	// ties: the total count decides, then the public id
	tie := Build(nil, []v1alpha1.Model{
		withParameters(mdl("zeta", "default", 1, v1alpha1.StateRunning, true), "40B A3B"),
		withParameters(mdl("alpha", "default", 1, v1alpha1.StateRunning, true), "35B A3B"),
	})
	if m, ok := PickModel(tie); !ok || m.PublicID != "alpha/default" {
		t.Errorf("tie on active: total decides, got %v (ok=%v)", m.PublicID, ok)
	}
	sameTie := Build(nil, []v1alpha1.Model{
		withParameters(mdl("zeta", "default", 1, v1alpha1.StateRunning, true), "35B A3B"),
		withParameters(mdl("alpha", "default", 1, v1alpha1.StateRunning, true), "35B A3B"),
	})
	if m, ok := PickModel(sameTie); !ok || m.PublicID != "alpha/default" {
		t.Errorf("full tie: public id decides, got %v (ok=%v)", m.PublicID, ok)
	}
}

func TestParseParamCounts(t *testing.T) {
	type want struct{ active, total float64; ok bool }
	for in, w := range map[string]want{
		"35B A3B":           {3, 35, true},
		"177B A6B":          {6, 177, true},
		"27B":               {27, 27, true}, // dense: every parameter is active
		"A6B":               {6, 6, true},   // active without a total
		"":                  {0, 0, false},
		"halogen-native-v2": {0, 0, false},
	} {
		active, total, ok := parseParamCounts(in)
		if ok != w.ok || active != w.active || total != w.total {
			t.Errorf("parseParamCounts(%q) = (%v, %v, %v), want (%v, %v, %v)", in, active, total, ok, w.active, w.total, w.ok)
		}
	}
}