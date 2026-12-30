package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
)

// Collision is a set of objects of one kind that get the same host name today.
type Collision struct {
	HostName string
	Objects  []Object
}

func findCollisions(inv Inventory, vcluster string) []Collision {
	type key struct{ kind, host string }
	groups := map[key][]Object{}
	for _, o := range inv.sorted() {
		k := key{o.kind(), legacyName(o, vcluster)}
		groups[k] = append(groups[k], o)
	}
	var out []Collision
	for k, objects := range groups {
		if len(objects) > 1 {
			out = append(out, Collision{k.host, objects})
		}
	}
	sort.Slice(out, func(i, j int) bool { return less(out[i].Objects[0], out[j].Objects[0]) })
	return out
}

// cause tells the two ways to collide apart.
func (c Collision) cause(vcluster string) string {
	joined := map[string]bool{}
	for _, o := range c.Objects {
		joined[join(o.Name, o.Namespace, vcluster)] = true
	}
	if len(joined) == 1 {
		return "same joined string"
	}
	return "different joined strings, same 40-bit digest"
}

// Move gives the loser of a collision a host name of its own.
type Move struct {
	Object  Object
	Legacy  string
	New     string
	Keeper  Object
	Assumed bool // nothing recorded says that Keeper is the one on the host
}

// Plan is the outcome of makePlan. Names holds every name known afterwards.
type Plan struct {
	Names map[Object]string
	Moves []Move
}

// makePlan keeps every recorded name. An object without one keeps today's name
// unless another object of its kind holds it; then it gets a distinct name.
func makePlan(inv Inventory, recorded map[Object]string, vcluster string) (Plan, error) {
	type key struct{ kind, host string }
	plan := Plan{Names: map[Object]string{}}
	holder := map[key]Object{}
	take := func(o Object, host string) error {
		k := key{o.kind(), host}
		if other, ok := holder[k]; ok {
			return fmt.Errorf("host name %s is needed by both %s and %s", host, other, o)
		}
		holder[k], plan.Names[o] = o, host
		return nil
	}

	for o, host := range recorded {
		if err := take(o, host); err != nil {
			return plan, err
		}
	}

	// Oldest first: vCluster keeps the mapping that was recorded first, and
	// age is the closest hint a manifest has.
	var open []Object
	for _, o := range inv.sorted() {
		if _, ok := recorded[o]; !ok {
			open = append(open, o)
		}
	}
	sort.SliceStable(open, func(i, j int) bool {
		a, b := inv.Created[open[i]], inv.Created[open[j]]
		if a.IsZero() || b.IsZero() {
			return !a.IsZero() && b.IsZero()
		}
		return a.Before(b)
	})

	var losers []Move
	for _, o := range open {
		legacy := legacyName(o, vcluster)
		if keeper, taken := holder[key{o.kind(), legacy}]; taken {
			_, known := recorded[keeper]
			losers = append(losers, Move{Object: o, Legacy: legacy, Keeper: keeper, Assumed: !known})
			continue
		}
		if err := take(o, legacy); err != nil {
			return plan, err
		}
	}
	// Losers go last, so a new name can never push out a name in use.
	for _, m := range losers {
		m.New = distinctName(m.Object.Name, m.Object.Namespace, vcluster)
		if err := take(m.Object, m.New); err != nil {
			return plan, err
		}
		plan.Moves = append(plan.Moves, m)
	}
	sort.Slice(plan.Moves, func(i, j int) bool { return less(plan.Moves[i].Object, plan.Moves[j].Object) })
	return plan, nil
}

// namesFile is the saved result of a plan. It stands in for vCluster's mapping
// store, which this tool does not touch.
type namesFile struct {
	VCluster string      `json:"vcluster"`
	Names    []namesItem `json:"names"`
}

type namesItem struct {
	Object
	HostName string `json:"hostName"`
}

// loadNames returns no names if the file does not exist yet.
func loadNames(path, vcluster string) (map[Object]string, error) {
	names := map[Object]string{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return names, nil
	}
	if err != nil {
		return nil, err
	}
	var file namesFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if file.VCluster != vcluster {
		return nil, fmt.Errorf("%s belongs to vCluster %q, not %q", path, file.VCluster, vcluster)
	}
	for _, item := range file.Names {
		if err := validate(item.Object); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if _, dup := names[item.Object]; dup || item.HostName == "" {
			return nil, fmt.Errorf("%s: %s is listed twice or has no host name", path, item.Object)
		}
		names[item.Object] = item.HostName
	}
	return names, nil
}

func saveNames(path, vcluster string, names map[Object]string) error {
	file := namesFile{VCluster: vcluster}
	for o, host := range names {
		file.Names = append(file.Names, namesItem{o, host})
	}
	sort.Slice(file.Names, func(i, j int) bool { return less(file.Names[i].Object, file.Names[j].Object) })
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// mergeNames joins what the names file and the host list say.
func mergeNames(saved, onHost map[Object]string) (map[Object]string, error) {
	merged := map[Object]string{}
	for o, host := range saved {
		merged[o] = host
	}
	for o, host := range onHost {
		if other, ok := merged[o]; ok && other != host {
			return nil, fmt.Errorf("%s is %s in the names file but %s on the host", o, other, host)
		}
		merged[o] = host
	}
	return merged, nil
}
