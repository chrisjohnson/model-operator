package consumer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"
)

// ManagedBy marks the LiteLLM rows this operator owns, in model_info. Rows without it are never touched (unless adopted).
const ManagedBy = "model-operator"

// Row is one LiteLLM model-list entry, as far as the operator cares.
type Row struct {
	ID        string // model_info.id
	Name      string // model_name: what callers send
	Model     string // litellm_params.model
	APIBase   string
	Info      map[string]any // model_info, without id
	Managed   bool
	UnownedOK bool // set by Plan when an existing row was adopted
}

// RowID is stable per name, so every pass finds the row it made.
func RowID(name string) string {
	h := sha256.Sum256([]byte("model-operator/" + name))
	return "mo-" + hex.EncodeToString(h[:])[:16]
}

// DesiredRows renders the catalog. A model is added once it is ready; a row that exists keeps its place through a
// restart (not-ready) and goes only when the model is Stopped or deleted: a restarting server should answer "upstream
// error", not "model not found".
func DesiredRows(cat Catalog, existing []Row) []Row {
	have := map[string]bool{}
	for _, r := range existing {
		if r.Managed {
			have[r.Name] = true
		}
	}
	var out []Row
	for _, m := range cat.Models {
		if !m.Running {
			continue
		}
		for _, name := range m.Names() {
			if !m.Ready && !have[name] {
				continue
			}
			info := map[string]any{
				"managed_by":        ManagedBy,
				"public_id":         m.PublicID,
				"max_tokens":        m.Serving.MaxOutputTokens,
				"max_input_tokens":  m.Serving.ContextTokens,
				"max_output_tokens": m.Serving.MaxOutputTokens,
			}
			if m.Serving.Capabilities.ToolCalls {
				info["supports_function_calling"] = true
			}
			if m.Serving.Capabilities.Reasoning {
				info["supports_reasoning"] = true
			}
			for _, in := range inputs(m) {
				if in == "image" {
					info["supports_vision"] = true
				}
			}
			out = append(out, Row{ID: RowID(name), Name: name, Model: "openai/" + m.ServedName, APIBase: m.Endpoint, Info: info, Managed: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func inputs(m Model) []string {
	if m.Serving.Modalities == nil {
		return []string{"text"}
	}
	var s []string
	for _, x := range m.Serving.Modalities.Input {
		s = append(s, string(x))
	}
	return s
}

// Actions is what a pass does.
type Actions struct {
	Create []Row
	Update []Row
	Delete []Row
	// Conflicts are desired names that exist as rows the operator does not own; they are left alone.
	Conflicts []string
}

// Plan diffs desired against existing. adopt lists names of unowned rows that may be taken over (updated in place, tagged).
// retire lists names of unowned rows to delete when no model wants the name (a role that is being retired, such as one that was served by hardware
// that has left the cluster); a name that some model wants is never deleted by it.
func Plan(desired, existing []Row, adopt, retire []string) Actions {
	var a Actions
	byName := map[string]Row{}
	for _, r := range existing {
		byName[r.Name] = r
	}
	adoptOK := map[string]bool{}
	for _, n := range adopt {
		adoptOK[n] = true
	}
	retireOK := map[string]bool{}
	for _, n := range retire {
		retireOK[n] = true
	}
	want := map[string]bool{}
	for _, d := range desired {
		want[d.Name] = true
		cur, ok := byName[d.Name]
		switch {
		case !ok:
			a.Create = append(a.Create, d)
		case !cur.Managed && !adoptOK[d.Name]:
			a.Conflicts = append(a.Conflicts, d.Name)
		default:
			d.ID = cur.ID // an adopted row keeps its id
			if cur.Managed && cur.Model == d.Model && cur.APIBase == d.APIBase && sameInfo(cur.Info, d.Info) {
				continue
			}
			a.Update = append(a.Update, d)
		}
	}
	for _, r := range existing {
		if !want[r.Name] && (r.Managed || retireOK[r.Name]) {
			a.Delete = append(a.Delete, r)
		}
	}
	return a
}

// sameInfo compares the keys the operator writes. LiteLLM adds keys of its own to model_info (nulls and defaults from its
// cost map), so extra keys on the existing row are ignored, except a supports_* flag that is on but no longer wanted.
func sameInfo(cur, want map[string]any) bool {
	c, w := normalize(cur), normalize(want)
	for k, v := range w {
		if !reflect.DeepEqual(c[k], v) {
			return false
		}
	}
	for k, v := range c {
		if _, wanted := w[k]; !wanted && strings.HasPrefix(k, "supports_") && v == true {
			return false
		}
	}
	return true
}

// normalize makes numbers comparable after a JSON round trip.
func normalize(m map[string]any) map[string]any {
	raw, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

// LiteLLM is a client of the proxy's model management API (admin key).
type LiteLLM struct {
	BaseURL string
	Key     string
	HTTP    *http.Client
}

func (l *LiteLLM) do(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(l.BaseURL, "/")+path, rdr)
	req.Header.Set("Authorization", "Bearer "+l.Key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := l.HTTP
	if c == nil {
		c = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("litellm %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(b[:min(len(b), 300)])))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// List returns every row LiteLLM knows (GET /model/info), marking those this operator owns.
func (l *LiteLLM) List(ctx context.Context) ([]Row, error) {
	var resp struct {
		Data []struct {
			ModelName     string         `json:"model_name"`
			LiteLLMParams map[string]any `json:"litellm_params"`
			ModelInfo     map[string]any `json:"model_info"`
		} `json:"data"`
	}
	if err := l.do(ctx, http.MethodGet, "/model/info", nil, &resp); err != nil {
		return nil, err
	}
	var rows []Row
	for _, d := range resp.Data {
		r := Row{Name: d.ModelName, Info: map[string]any{}}
		r.Model, _ = d.LiteLLMParams["model"].(string)
		r.APIBase, _ = d.LiteLLMParams["api_base"].(string)
		for k, v := range d.ModelInfo {
			switch k {
			case "id":
				r.ID, _ = v.(string)
			default:
				// only keys the operator writes take part in the comparison
				if strings.HasPrefix(k, "max_") || strings.HasPrefix(k, "supports_") || k == "managed_by" || k == "public_id" {
					if v != nil {
						r.Info[k] = v
					}
				}
			}
		}
		r.Managed = r.Info["managed_by"] == ManagedBy
		rows = append(rows, r)
	}
	return rows, nil
}

func (l *LiteLLM) params(r Row) map[string]any {
	return map[string]any{"model": r.Model, "api_base": r.APIBase, "api_key": "none"}
}

// Create adds a row (POST /model/new).
func (l *LiteLLM) Create(ctx context.Context, r Row) error {
	info := map[string]any{"id": r.ID}
	for k, v := range r.Info {
		info[k] = v
	}
	return l.do(ctx, http.MethodPost, "/model/new", map[string]any{"model_name": r.Name, "litellm_params": l.params(r), "model_info": info}, nil)
}

// Update changes a row in place (PATCH /model/{id}/update: the call this cluster already used to repoint medium-dense).
func (l *LiteLLM) Update(ctx context.Context, r Row) error {
	return l.do(ctx, http.MethodPatch, "/model/"+r.ID+"/update", map[string]any{"model_name": r.Name, "litellm_params": l.params(r), "model_info": r.Info}, nil)
}

// Delete removes a row (POST /model/delete).
func (l *LiteLLM) Delete(ctx context.Context, r Row) error {
	return l.do(ctx, http.MethodPost, "/model/delete", map[string]any{"id": r.ID}, nil)
}

// SyncLiteLLM applies the catalog. It changes nothing when the catalog has no models at all (a failed read must not
// empty the gateway) and never touches rows it does not own, except the names it was told to adopt or retire.
func SyncLiteLLM(ctx context.Context, l *LiteLLM, cat Catalog, adopt, retire []string) (Actions, error) {
	if len(cat.Models) == 0 {
		return Actions{}, nil
	}
	existing, err := l.List(ctx)
	if err != nil {
		return Actions{}, err
	}
	a := Plan(DesiredRows(cat, existing), existing, adopt, retire)
	for _, r := range a.Create {
		if err := l.Create(ctx, r); err != nil {
			return a, err
		}
	}
	for _, r := range a.Update {
		if err := l.Update(ctx, r); err != nil {
			return a, err
		}
	}
	for _, r := range a.Delete {
		if err := l.Delete(ctx, r); err != nil {
			return a, err
		}
	}
	return a, nil
}
