package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// FromList reads the output of `kubectl get hardware,models -n models -o json` (a List of mixed kinds, or one object).
func FromList(r io.Reader) (Catalog, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return Catalog{}, err
	}
	var top struct {
		Kind  string            `json:"kind"`
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return Catalog{}, err
	}
	items := top.Items
	if top.Kind != "List" && top.Kind != "" && len(items) == 0 {
		items = []json.RawMessage{raw}
	}
	var hw []v1alpha1.Hardware
	var models []v1alpha1.Model
	for _, it := range items {
		var tm struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(it, &tm); err != nil {
			return Catalog{}, err
		}
		switch tm.Kind {
		case "Hardware":
			var h v1alpha1.Hardware
			if err := json.Unmarshal(it, &h); err != nil {
				return Catalog{}, err
			}
			hw = append(hw, h)
		case "Model":
			var m v1alpha1.Model
			if err := json.Unmarshal(it, &m); err != nil {
				return Catalog{}, err
			}
			models = append(models, m)
		default:
			return Catalog{}, fmt.Errorf("unexpected kind %q", tm.Kind)
		}
	}
	return Build(hw, models), nil
}

// FromCluster reads the catalog through a (cached) client.
func FromCluster(ctx context.Context, c client.Reader, namespace string) (Catalog, error) {
	var hw v1alpha1.HardwareList
	if err := c.List(ctx, &hw, client.InNamespace(namespace)); err != nil {
		return Catalog{}, err
	}
	var models v1alpha1.ModelList
	if err := c.List(ctx, &models, client.InNamespace(namespace)); err != nil {
		return Catalog{}, err
	}
	return Build(hw.Items, models.Items), nil
}
