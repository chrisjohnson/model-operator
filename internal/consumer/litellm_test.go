package consumer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

func TestDesiredRowsWaitForReadyButSurviveARestart(t *testing.T) {
	notReady := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, false)})
	if got := DesiredRows(notReady, nil); len(got) != 0 {
		t.Errorf("a model that never served must not be registered: %+v", got)
	}
	existing := []Row{{ID: RowID("mana-vault/default"), Name: "mana-vault/default", Managed: true}}
	if got := DesiredRows(notReady, existing); len(got) != 1 {
		t.Errorf("a registered model must keep its row while it restarts: %+v", got)
	}
	stopped := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateStopped, false)})
	if got := DesiredRows(stopped, existing); len(got) != 0 {
		t.Errorf("a stopped model's row goes: %+v", got)
	}
}

func TestPlan(t *testing.T) {
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense")})
	want := DesiredRows(cat, nil)
	if len(want) != 2 || want[0].Name != "mana-vault/default" || want[1].Name != "medium-dense" {
		t.Fatalf("%+v", want)
	}

	// nothing exists: create both
	if a := Plan(want, nil, nil, nil); len(a.Create) != 2 || len(a.Update)+len(a.Delete) != 0 {
		t.Errorf("%+v", a)
	}
	// the legacy row exists, unowned: a conflict, not touched
	legacy := []Row{{ID: "legacy-id", Name: "medium-dense", Model: "openai/x", APIBase: "http://old"}}
	a := Plan(want, legacy, nil, nil)
	if len(a.Conflicts) != 1 || a.Conflicts[0] != "medium-dense" || len(a.Create) != 1 {
		t.Errorf("%+v", a)
	}
	// adopted: updated in place under its own id
	a = Plan(want, legacy, []string{"medium-dense"}, nil)
	if len(a.Update) != 1 || a.Update[0].ID != "legacy-id" || len(a.Conflicts) != 0 {
		t.Errorf("%+v", a)
	}
	// identical managed rows: no work; a row of a vanished model: deleted; an unowned row: left alone
	same := append([]Row(nil), want...)
	same = append(same, Row{ID: "mo-gone", Name: "gone/default", Managed: true}, Row{ID: "other", Name: "deepseek-flash"})
	a = Plan(want, same, nil, nil)
	if len(a.Create)+len(a.Update) != 0 || len(a.Delete) != 1 || a.Delete[0].Name != "gone/default" {
		t.Errorf("%+v", a)
	}
}

func TestPlanRetire(t *testing.T) {
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true)})
	want := DesiredRows(cat, nil)
	existing := append([]Row(nil), want...)
	existing = append(existing, Row{ID: "old", Name: "big-moe"}, Row{ID: "keep", Name: "small-moe"})
	// only the retired name goes; other unowned rows stay
	a := Plan(want, existing, nil, []string{"big-moe"})
	if len(a.Delete) != 1 || a.Delete[0].ID != "old" {
		t.Errorf("%+v", a)
	}
	// a name some model wants is never retired (it is a conflict or an adoption instead)
	a = Plan(want, existing, nil, []string{"mana-vault/default"})
	if len(a.Delete) != 0 {
		t.Errorf("%+v", a)
	}
	// without --retire nothing unowned is deleted
	if a := Plan(want, existing, nil, nil); len(a.Delete) != 0 {
		t.Errorf("%+v", a)
	}
}

type fakeLiteLLM struct {
	mu    sync.Mutex
	rows  []map[string]any
	calls []string
}

func (f *fakeLiteLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer k" {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/model/info":
		_ = json.NewEncoder(w).Encode(map[string]any{"data": f.rows})
	case r.Method == http.MethodPost && r.URL.Path == "/model/new":
		var b map[string]any
		_ = json.Unmarshal(body, &b)
		f.rows = append(f.rows, b)
		io.WriteString(w, "{}")
	default:
		io.WriteString(w, "{}")
	}
}

func TestSyncLiteLLMEndToEnd(t *testing.T) {
	f := &fakeLiteLLM{rows: []map[string]any{{"model_name": "deepseek-flash", "litellm_params": map[string]any{"model": "deepseek/x"}, "model_info": map[string]any{"id": "ds"}}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	l := &LiteLLM{BaseURL: srv.URL, Key: "k"}
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true)})

	if a, err := SyncLiteLLM(context.Background(), l, Catalog{}, nil, nil); err != nil || len(f.calls) != 0 || len(a.Create) != 0 {
		t.Fatalf("an empty catalog must do nothing, not even read: %v %v", err, f.calls)
	}
	a, err := SyncLiteLLM(context.Background(), l, cat, nil, nil)
	if err != nil || len(a.Create) != 1 {
		t.Fatalf("%v %+v", err, a)
	}
	// second pass: what was created reads back as identical, so no writes
	f.calls = nil
	a, err = SyncLiteLLM(context.Background(), l, cat, nil, nil)
	if err != nil || len(a.Create)+len(a.Update)+len(a.Delete) != 0 {
		t.Fatalf("not idempotent: %v %+v", err, a)
	}
	if strings.Join(f.calls, ",") != "GET /model/info" {
		t.Errorf("calls = %v", f.calls)
	}
	// a wrong key is an error, not silence
	if _, err := SyncLiteLLM(context.Background(), &LiteLLM{BaseURL: srv.URL, Key: "bad"}, cat, nil, nil); err == nil {
		t.Error("expected an auth error")
	}
}
