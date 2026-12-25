package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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

type fakeKeyLiteLLM struct {
	mu      sync.Mutex
	keys    []map[string]any
	updates []map[string]any
	calls   []string
}

func (f *fakeKeyLiteLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer k" {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/key/list":
		if r.URL.Query().Get("return_full_object") != "true" {
			http.Error(w, "the fake only answers full objects", http.StatusBadRequest)
			return
		}
		page := 1
		if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil {
			page = p
		}
		size := 100
		if s, err := strconv.Atoi(r.URL.Query().Get("size")); err == nil && s > 0 {
			size = s
		}
		start := (page - 1) * size
		end := min(start+size, len(f.keys))
		if start > len(f.keys) {
			start = len(f.keys)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys":         f.keys[start:end],
			"total_count":  len(f.keys),
			"current_page": page,
			"total_pages":  (len(f.keys) + size - 1) / size,
		})
	case r.Method == http.MethodPost && r.URL.Path == "/key/update":
		var b map[string]any
		_ = json.Unmarshal(body, &b)
		f.updates = append(f.updates, b)
		// apply the merge patch to the stored key, like the real endpoint
		for _, row := range f.keys {
			if row["token"] == b["key"] {
				if m, ok := b["models"].([]any); ok {
					var models []string
					for _, v := range m {
						s, _ := v.(string)
						models = append(models, s)
					}
					row["models"] = models
				}
			}
		}
		io.WriteString(w, "{}")
	default:
		io.WriteString(w, "{}")
	}
}

func TestPlanKeys(t *testing.T) {
	keys := []Key{
		{Token: "t1", Alias: "dsh", Models: []string{"mana-vault/default", "deepseek-flash"}},
		{Token: "t2", Alias: "open", Models: nil},
		{Token: "t3", Alias: "empty", Models: []string{}},
	}
	if got := PlanKeys(keys, KeyPolicyOff); len(got) != 0 {
		t.Errorf("off must plan nothing: %+v", got)
	}
	got := PlanKeys(keys, KeyPolicyAll)
	if len(got) != 1 || got[0].Alias != "dsh" {
		t.Errorf("only the restricted key needs a write: %+v", got)
	}
}

func TestSyncKeysEndToEnd(t *testing.T) {
	f := &fakeKeyLiteLLM{keys: []map[string]any{
		{"token": "t1", "key_alias": "dsh", "models": []string{"mana-vault/default", "deepseek-flash"}},
		{"token": "t2", "key_alias": "t3code-agent", "models": nil},
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	l := &LiteLLM{BaseURL: srv.URL, Key: "k"}

	// off: not even a read
	f.calls = nil
	if got, err := SyncKeys(context.Background(), l, KeyPolicyOff); err != nil || len(got) != 0 || len(f.calls) != 0 {
		t.Fatalf("off must do nothing, not even read: %v %+v %v", err, got, f.calls)
	}
	// all: the restricted key is cleared, the unrestricted one is left alone
	got, err := SyncKeys(context.Background(), l, KeyPolicyAll)
	if err != nil || len(got) != 1 || got[0].Alias != "dsh" {
		t.Fatalf("%v %+v", err, got)
	}
	if len(f.updates) != 1 || f.updates[0]["key"] != "t1" {
		t.Fatalf("updates = %+v", f.updates)
	}
	if models, ok := f.updates[0]["models"].([]any); !ok || len(models) != 0 {
		t.Fatalf("the update must carry an empty model list: %+v", f.updates[0])
	}
	// idempotent: the cleared key reads back unrestricted, so the next pass writes nothing
	f.calls, f.updates = nil, nil
	if got, err := SyncKeys(context.Background(), l, KeyPolicyAll); err != nil || len(got) != 0 || len(f.updates) != 0 {
		t.Fatalf("not idempotent: %v %+v %+v", err, got, f.updates)
	}
	if len(f.calls) != 1 || f.calls[0] != "GET /key/list" {
		t.Errorf("calls = %v", f.calls)
	}
	// an unknown policy is an error, not silence
	if _, err := SyncKeys(context.Background(), l, "whatever"); err == nil {
		t.Error("expected an error for an unknown policy")
	}
}

func TestListKeysPages(t *testing.T) {
	var keys []map[string]any
	for i := 0; i < 150; i++ {
		keys = append(keys, map[string]any{"token": fmt.Sprintf("t%d", i), "key_alias": fmt.Sprintf("k%d", i)})
	}
	f := &fakeKeyLiteLLM{keys: keys}
	srv := httptest.NewServer(f)
	defer srv.Close()
	got, err := (&LiteLLM{BaseURL: srv.URL, Key: "k"}).ListKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 150 || got[149].Alias != "k149" {
		t.Fatalf("got %d keys, last = %+v", len(got), got[len(got)-1])
	}
}
