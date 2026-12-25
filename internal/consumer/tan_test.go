package consumer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

func TestTANPlanKeepsUnmanagedQueues(t *testing.T) {
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense")})
	p := TANPlan(cat, map[string]TANQueue{"strix-apu": {Limit: 3}, "r9700-egpu": {Limit: 2}, "mana-vault": {Limit: 1}}, []string{"strix-apu", "r9700-egpu"}, nil)
	if len(p.Queues) != 3 {
		t.Fatalf("%+v", p.Queues)
	}
	// take-a-number gives a model to the LAST queue listing it: the managed queue goes last so it takes medium-dense over
	last := p.Queues[len(p.Queues)-1]
	if last.ID != "mana-vault" || last.Limit != 2 || len(last.Models) != 2 {
		t.Errorf("managed queue = %+v", last)
	}
	for _, q := range p.Queues[:len(p.Queues)-1] {
		if q.Models != nil {
			t.Errorf("unmanaged queue %s must be limits-only (nil models keeps its mapping): %+v", q.ID, q)
		}
	}
	if d := TANPlan(cat, map[string]TANQueue{"strix-apu": {Limit: 3}}, nil, nil); len(d.Queues) != 1 {
		t.Errorf("no keep list: %+v", d.Queues)
	}
}

// Hardware that runs nothing (sol-ring, a retired r9700-egpu) must not have a queue: only queues named in keep survive.
func TestTANPlanRemovesQueuesNothingServes(t *testing.T) {
	cat := Build([]v1alpha1.Hardware{{ObjectMeta: metav1.ObjectMeta{Name: "sol-ring"}}},
		[]v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true)})
	existing := map[string]TANQueue{"strix-apu": {Limit: 3}, "r9700-egpu": {Limit: 2}, "sol-ring": {Limit: 1}, "mana-vault": {Limit: 2}}
	p := TANPlan(cat, existing, []string{"strix-apu"}, nil)
	var ids []string
	for _, q := range p.Queues {
		ids = append(ids, q.ID)
	}
	if strings.Join(ids, ",") != "strix-apu,mana-vault" {
		t.Errorf("queues sent = %v, want only strix-apu (kept) and mana-vault", ids)
	}
}

func TestSyncTAN(t *testing.T) {
	var posted TANPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			// the shape take-a-number 0.9.2 really returns (seen in the sandbox): "queues", not "providers"
			io.WriteString(w, `{"uptimeMs":1,"version":"0.9.2","totals":{"active":0,"waiting":0},"queues":[{"id":"strix-apu","limit":3,"unlimited":false,"used":0},{"id":"cloud","limit":null,"unlimited":true,"used":0}]}`)
		case "/api/set-limits":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	tan := &TAN{BaseURL: srv.URL}
	if ok, err := SyncTAN(context.Background(), tan, Catalog{}, nil, nil); ok || err != nil {
		t.Fatalf("an empty catalog must change nothing: %v %v", ok, err)
	}
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true)})
	if ok, err := SyncTAN(context.Background(), tan, cat, []string{"strix-apu", "cloud"}, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(posted.Queues) != 3 || posted.Queues[0].ID != "cloud" || !posted.Queues[0].Unlimited || posted.Queues[1].ID != "strix-apu" || posted.Queues[1].Limit != 3 || posted.Queues[2].ID != "mana-vault" {
		t.Errorf("posted = %+v (unlimited and unmanaged queues must be kept: set-limits removes any queue it is not given)", posted)
	}
}

// The routers list: one entry per --router flag, every router routing between the public ids of the running models
// (exactly the set that gets queue entries today: no aliases, no stopped models), and the TTL flag in the policy.
func TestTANRouters(t *testing.T) {
	cat := Build(nil, []v1alpha1.Model{
		mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense"),
		mdl("gilded-lotus", "default", 3, v1alpha1.StateRunning, true),
		mdl("gilded-lotus", "old", 5, v1alpha1.StateStopped, false),
	})
	if r := TANRouters(cat, nil); r != nil {
		t.Errorf("no --router flag must build no routers: %+v", r)
	}
	routers := TANRouters(cat, []RouterSpec{{ID: "smart-router", TTLMinutes: 30}, {ID: "other-router", TTLMinutes: 45}})
	if len(routers) != 2 {
		t.Fatalf("one entry per --router flag: %+v", routers)
	}
	for i, want := range []struct{ id string; ttl int }{{"smart-router", 30}, {"other-router", 45}} {
		r := routers[i]
		if r.ID != want.id {
			t.Errorf("router %d id = %q, want %q", i, r.ID, want.id)
		}
		if got := strings.Join(r.Models, ","); got != "gilded-lotus/default,mana-vault/default" {
			t.Errorf("%s candidates = %s, want the running models' public ids only (no aliases, no stopped)", r.ID, got)
		}
		if r.Policy.Type != "alternate" || r.Policy.TTLMinutes != want.ttl {
			t.Errorf("%s policy = %+v, want {alternate %d}", r.ID, r.Policy, want.ttl)
		}
	}
}

// Fewer than 2 running models: nothing to route between, so no routers key at all.
func TestTANRoutersFewerThanTwoCandidates(t *testing.T) {
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense")})
	if r := TANRouters(cat, []RouterSpec{{ID: "smart-router", TTLMinutes: 30}}); r != nil {
		t.Errorf("one running model must omit the routers key: %+v", r)
	}
}

// End to end: the posted set-limits body carries the routers block when built, and no "routers" key at all when not.
func TestSyncTANRouters(t *testing.T) {
	var body map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			io.WriteString(w, `{"queues":[]}`)
		case "/api/set-limits":
			_ = json.NewDecoder(r.Body).Decode(&body)
			io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	tan := &TAN{BaseURL: srv.URL}
	cat := Build(nil, []v1alpha1.Model{
		mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense"),
		mdl("gilded-lotus", "default", 3, v1alpha1.StateRunning, true),
	})
	if ok, err := SyncTAN(context.Background(), tan, cat, nil, TANRouters(cat, []RouterSpec{{ID: "smart-router", TTLMinutes: 15}})); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, has := body["routers"]; !has {
		t.Fatalf("posted body has no routers key: %s", mustJSON(t, body))
	}
	var posted []TANRouter
	if err := json.Unmarshal(body["routers"], &posted); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 || posted[0].ID != "smart-router" || strings.Join(posted[0].Models, ",") != "gilded-lotus/default,mana-vault/default" || posted[0].Policy.Type != "alternate" || posted[0].Policy.TTLMinutes != 15 {
		t.Errorf("posted routers = %+v", posted)
	}
	// no flag: the body must not carry a routers key at all (the daemon keeps its routers)
	body = nil
	if ok, err := SyncTAN(context.Background(), tan, cat, nil, TANRouters(cat, nil)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, has := body["routers"]; has {
		t.Errorf("no --router flag must post no routers key: %s", mustJSON(t, body))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
