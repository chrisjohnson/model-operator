package consumer

import (
	"regexp"
	"sort"
	"strconv"
)

// PickModel applies the owner's pick rule (2026-12-21): when a harness has to name ONE model from the
// catalog for a default/utility role, the pick is — exactly one available model, use it; more than one,
// use the one with the lowest ACTIVE-parameter count. "Available" is the controller's own verdict: state
// Running and status.ready (the engine is serving now).
//
// The active count is read from spec.info.parameters in the mixture-of-experts notation the catalog
// already uses: "35B A3B" is 35B total with 3B active; a dense count like "27B" has every parameter
// active, so its total is its active count. Ties break on the total count, then on the public id, so the
// pick is deterministic. A model whose info is unset or unparseable cannot compete with one that has a
// count, but a single available model is picked regardless (the rule's first branch needs no count).
//
// ok is false when no model is available, or when several are and none carries a parseable count: the
// caller keeps what it had (a render error, an unchanged setting) rather than guessing.
//
// The same rule is implemented in apps/t3code's settings-sync.mjs (the T3 server is not a Kubernetes
// consumer and reads the catalog itself); the two implementations must not drift.
func PickModel(cat Catalog) (Model, bool) {
	var avail []Model
	for _, cand := range cat.Models {
		if cand.Running && cand.Ready {
			avail = append(avail, cand)
		}
	}
	switch len(avail) {
	case 0:
		return Model{}, false
	case 1:
		return avail[0], true
	}
	type ranked struct {
		m             Model
		active, total float64
		rankable      bool
	}
	var withCounts []ranked
	for _, cand := range avail {
		r := ranked{m: cand}
		if cand.Info != nil {
			r.active, r.total, r.rankable = parseParamCounts(cand.Info.Parameters)
		}
		if r.rankable {
			withCounts = append(withCounts, r)
		}
	}
	if len(withCounts) == 0 {
		return Model{}, false
	}
	sort.Slice(withCounts, func(i, j int) bool {
		a, b := withCounts[i], withCounts[j]
		if a.active != b.active {
			return a.active < b.active
		}
		if a.total != b.total {
			return a.total < b.total
		}
		return a.m.PublicID < b.m.PublicID
	})
	return withCounts[0].m, true
}

var (
	reActiveParams = regexp.MustCompile(`\bA(\d+(?:\.\d+)?)B\b`)
	reTotalParams  = regexp.MustCompile(`\b(\d+(?:\.\d+)?)B\b`)
)

// parseParamCounts reads "35B A3B" (total 35, active 3) or a dense "27B" (total 27, and active 27: every
// parameter of a dense model is active). ok is false when neither number is present.
func parseParamCounts(s string) (active, total float64, ok bool) {
	if m := reActiveParams.FindStringSubmatch(s); m != nil {
		active, _ = strconv.ParseFloat(m[1], 64)
		if t := reTotalParams.FindStringSubmatch(s); t != nil {
			total, _ = strconv.ParseFloat(t[1], 64)
		} else {
			total = active
		}
		return active, total, true
	}
	if m := reTotalParams.FindStringSubmatch(s); m != nil {
		total, _ = strconv.ParseFloat(m[1], 64)
		return total, total, true
	}
	return 0, 0, false
}