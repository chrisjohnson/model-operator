package consumer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// TANQueue is one entry of take-a-number's set-limits payload. Models nil means "limits only: keep what it serves".
type TANQueue struct {
	ID        string   `json:"id"`
	Title     string   `json:"title,omitempty"`
	Limit     int32    `json:"limit"`
	Unlimited bool     `json:"unlimited,omitempty"`
	Models    []string `json:"models,omitempty"`
}

// TANRouterPolicy is a router's selection policy; today the daemon understands "alternate" (rotate between the
// candidate models, re-resolving every TTLMinutes).
type TANRouterPolicy struct {
	Type       string `json:"type"`
	TTLMinutes int    `json:"ttlMinutes"`
}

// TANRouter is one entry of a set-limits payload's optional "routers" list: a router alias the daemon resolves to
// one of Models at admission time. A set-limits body without "routers" keeps the daemon's existing routers (same
// semantics as a queues entry omitting models).
type TANRouter struct {
	ID     string          `json:"id"`
	Models []string        `json:"models"`
	Policy TANRouterPolicy `json:"policy"`
}

// RouterSpec is one --router flag: a router alias and the policy TTL, in minutes.
type RouterSpec struct {
	ID         string
	TTLMinutes int
}

// TANPayload is the body of POST /api/set-limits.
type TANPayload struct {
	Queues []TANQueue `json:"queues"`
	// Routers is omitted entirely when no --router flag is given: the daemon keeps whatever routers it had.
	Routers []TANRouter `json:"routers,omitempty"`
}

// TANRouters builds the routers list for a catalog. Every router gets the same candidates: the public ids of every
// running model — exactly the set that gets queue entries today, public ids only, no aliases. Fewer than 2 candidates
// means there is nothing to route between, so no routers key at all.
func TANRouters(cat Catalog, specs []RouterSpec) []TANRouter {
	var cands []string
	for _, m := range cat.Models { // cat.Models is sorted by public id
		if m.Running {
			cands = append(cands, m.PublicID)
		}
	}
	if len(cands) < 2 {
		return nil
	}
	var out []TANRouter
	for _, s := range specs {
		if s.ID == "" {
			continue
		}
		out = append(out, TANRouter{ID: s.ID, Models: cands, Policy: TANRouterPolicy{Type: "alternate", TTLMinutes: s.TTLMinutes}})
	}
	return out
}

// TANPlan builds the payload. The catalog is the authority: a queue take-a-number has that no running model maps to
// (hardware that serves nothing now, or a retired one) is left out, and set-limits REMOVES any queue it is not given.
// Only the queues named in keep (hardware not on the operator yet, such as strix-apu) are sent back unchanged, as
// limits-only entries.
func TANPlan(cat Catalog, existing map[string]TANQueue, keep []string, routers []TANRouter) TANPayload {
	var p TANPayload
	p.Routers = routers
	managed := map[string]bool{}
	for _, q := range cat.Queues {
		managed[q.ID] = true
	}
	// take-a-number gives a model to the LAST queue that lists it. Queues it already had and the catalog does not manage are
	// sent first (limits only: they keep what they serve), so a managed queue that now serves a name (medium-dense moving from
	// r9700-egpu to mana-vault) takes it over.
	kept := append([]string(nil), keep...)
	sort.Strings(kept)
	for _, id := range kept {
		if e, ok := existing[id]; ok && !managed[id] {
			p.Queues = append(p.Queues, TANQueue{ID: id, Limit: e.Limit, Unlimited: e.Unlimited})
		}
	}
	for _, q := range cat.Queues {
		p.Queues = append(p.Queues, TANQueue{ID: q.ID, Title: q.Title, Limit: q.Limit, Models: q.Models})
	}
	return p
}

type tanStatusQueue struct {
	ID        string `json:"id"`
	Limit     *int32 `json:"limit"`
	Unlimited bool   `json:"unlimited"`
}

// TAN talks to a take-a-number daemon's HTTP API.
type TAN struct {
	BaseURL string
	HTTP    *http.Client
}

// drainAndClose reads what is left of a response before closing. Closing a TCP connection with unread data makes the
// kernel send a reset (RST) instead of a normal close, and take-a-number's daemon dies on a reset (its HTTP sockets have no
// 'error' handler: an unhandled ECONNRESET). set-limits answers with a 30 KB snapshot that this client never needs.
func drainAndClose(b io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(b, 8<<20))
	_ = b.Close()
}

// client never keeps a connection open between passes. take-a-number's TCP listener has no 'error' handler on its HTTP
// sockets, so a connection reset (a syncer pod killed while a keep-alive connection is idle or in flight) is an unhandled
// ECONNRESET that crashes the daemon, and with it every queued lease. Found in the sandbox on 2026-12-17; a one-line fix
// belongs in take-a-number itself, but this client must not depend on it.
func (t *TAN) client() *http.Client {
	if t.HTTP != nil {
		return t.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
}

// Existing returns every queue the daemon has, with its limit (limits-only entries keep each queue's model mapping).
func (t *TAN) Existing(ctx context.Context) (map[string]TANQueue, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(t.BaseURL, "/")+"/api/status", nil)
	req.Close = true
	resp, err := t.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("take-a-number status: %s", resp.Status)
	}
	// take-a-number 0.9.2 answers {"queues":[{id,limit,unlimited,...}]}; the same list is called "providers" in its
	// internal snapshot and in older builds. Read either, so a rename can never make this look like "no queues".
	var body struct {
		Queues    []tanStatusQueue `json:"queues"`
		Providers []tanStatusQueue `json:"providers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	list := body.Queues
	if len(list) == 0 {
		list = body.Providers
	}
	out := map[string]TANQueue{}
	for _, p := range list {
		q := TANQueue{ID: p.ID, Unlimited: p.Unlimited}
		if p.Limit != nil {
			q.Limit = *p.Limit
		}
		out[p.ID] = q
	}
	return out, nil
}

// Apply posts the payload.
func (t *TAN) Apply(ctx context.Context, p TANPayload) error {
	raw, _ := json.Marshal(p)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+"/api/set-limits", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Close = true
	resp, err := t.client().Do(req)
	if err != nil {
		return err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("take-a-number set-limits: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

// SyncTAN applies the catalog. An empty catalog changes nothing (the watcher's safety rule: never act on "nothing").
func SyncTAN(ctx context.Context, t *TAN, cat Catalog, keep []string, routers []TANRouter) (bool, error) {
	if len(cat.Queues) == 0 {
		return false, nil
	}
	existing, err := t.Existing(ctx)
	if err != nil {
		return false, err
	}
	return true, t.Apply(ctx, TANPlan(cat, existing, keep, routers))
}
