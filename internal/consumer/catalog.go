// Package consumer holds what the pull watchers share: a catalog built from the Hardware and Model objects, and the
// three renderings of it (take-a-number queues, LiteLLM rows, an OpenCode config file). Consumers read the CRs from
// the Kubernetes API; nothing here talks to the controller.
package consumer

import (
	"sort"
	"strings"

	v1alpha1 "github.com/chrisjohnson/model-operator/api/v1alpha1"
)

// Model is one served model as consumers see it.
type Model struct {
	PublicID   string
	Hardware   string
	Name       string
	ServedName string
	Endpoint   string
	Aliases    []string
	Serving    v1alpha1.ServingSpec
	// Info is the descriptive spec.info (shorthand name, parameter counts, quantisation); nil when unset.
	// PickModel ranks models on its parameter counts.
	Info *v1alpha1.ModelInfo
	// Ready is the controller's verdict: the engine is serving right now.
	Ready bool
	// Running is false for a Stopped model.
	Running bool
}

// Names are every name callers may use: the public id and the aliases.
func (m Model) Names() []string { return append([]string{m.PublicID}, m.Aliases...) }

// Queue is one hardware's admission queue.
type Queue struct {
	ID string
	// Title is the display name: "<hardware> - <instance names> [<device>]", for example "mana-vault - default [R9700]".
	Title  string
	Limit  int32
	Models []string // every name of every running model on the hardware

	instances []string // the Model names (spec.name) on the hardware
}

// Catalog is everything consumers need.
type Catalog struct {
	Models []Model
	Queues []Queue
}

// Build derives the catalog. hw may be empty or incomplete: a model whose hardware has no Hardware object is a CPU-only
// model on that node and gets a queue of its own all the same.
func Build(hw []v1alpha1.Hardware, models []v1alpha1.Model) Catalog {
	explicit := map[string]int32{}
	device := map[string]string{}
	for _, h := range hw {
		if h.Spec.Device != nil && h.Spec.Device.Model != "" {
			device[h.Name] = h.Spec.Device.Model
		}
		if h.Spec.Queue != nil && h.Spec.Queue.Limit != nil {
			explicit[h.Name] = *h.Spec.Queue.Limit
		}
	}
	var cat Catalog
	queues := map[string]*Queue{}
	for _, m := range models {
		cm := Model{
			PublicID: m.PublicID(), Hardware: m.Spec.Hardware, Name: m.Spec.Name, ServedName: m.ServedName(),
			Endpoint: workloadEndpoint(&m), Aliases: append([]string(nil), m.Spec.Aliases...), Serving: m.Spec.Serving,
			Info: m.Spec.Info, Ready: m.Status.Ready, Running: m.Spec.State != v1alpha1.StateStopped,
		}
		if m.Status.Endpoint != "" {
			cm.Endpoint = m.Status.Endpoint
		}
		cat.Models = append(cat.Models, cm)
		if !cm.Running {
			continue
		}
		q := queues[cm.Hardware]
		if q == nil {
			q = &Queue{ID: cm.Hardware}
			queues[cm.Hardware] = q
		}
		q.Limit += cm.Serving.MaxConcurrentSlots
		q.Models = append(q.Models, cm.Names()...)
		q.instances = append(q.instances, cm.Name)
	}
	for id, q := range queues {
		if l, ok := explicit[id]; ok {
			q.Limit = l
		}
		sort.Strings(q.Models)
		sort.Strings(q.instances)
		q.Title = id + " - " + strings.Join(q.instances, ", ")
		if d := device[id]; d != "" {
			q.Title += " [" + d + "]"
		}
		cat.Queues = append(cat.Queues, *q)
	}
	sort.Slice(cat.Queues, func(i, j int) bool { return cat.Queues[i].ID < cat.Queues[j].ID })
	sort.Slice(cat.Models, func(i, j int) bool { return cat.Models[i].PublicID < cat.Models[j].PublicID })
	return cat
}

func workloadEndpoint(m *v1alpha1.Model) string {
	return "http://" + m.Name + "." + m.Namespace + ".svc:8080/v1"
}
