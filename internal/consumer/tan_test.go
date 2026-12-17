package consumer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

func TestTANPlanKeepsUnmanagedQueues(t *testing.T) {
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true, "medium-dense")})
	p := TANPlan(cat, map[string]TANQueue{"strix-apu": {Limit: 3}, "r9700-egpu": {Limit: 2}, "mana-vault": {Limit: 1}}, false)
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
	if d := TANPlan(cat, map[string]TANQueue{"strix-apu": {Limit: 3}}, true); len(d.Queues) != 1 {
		t.Errorf("drop: %+v", d.Queues)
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
	if ok, err := SyncTAN(context.Background(), tan, Catalog{}, false); ok || err != nil {
		t.Fatalf("an empty catalog must change nothing: %v %v", ok, err)
	}
	cat := Build(nil, []v1alpha1.Model{mdl("mana-vault", "default", 2, v1alpha1.StateRunning, true)})
	if ok, err := SyncTAN(context.Background(), tan, cat, false); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(posted.Queues) != 3 || posted.Queues[0].ID != "cloud" || !posted.Queues[0].Unlimited || posted.Queues[1].ID != "strix-apu" || posted.Queues[1].Limit != 3 || posted.Queues[2].ID != "mana-vault" {
		t.Errorf("posted = %+v (unlimited and unmanaged queues must be kept: set-limits removes any queue it is not given)", posted)
	}
}
