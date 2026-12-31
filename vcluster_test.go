package main

import (
	"context"
	"testing"

	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/mappings/generic"
	"github.com/loft-sh/vcluster/pkg/mappings/store"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// These tests run vCluster's own mapping store and recorder in memory.

func newStore(t *testing.T) synccontext.MappingsStore {
	t.Helper()
	// Use context.Background() rather than t.Context(): vCluster's memoryBackend
	// sends watch events from an untracked goroutine in Save and closes the
	// channel on context cancellation, which can otherwise panic at test teardown.
	s, err := store.NewStore(context.Background(), nil, nil, store.NewMemoryBackend())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mapping(o Object, host string) synccontext.NameMapping {
	return synccontext.NameMapping{
		GroupVersionKind: mappings.ConfigMaps(),
		VirtualName:      types.NamespacedName{Namespace: o.Namespace, Name: o.Name},
		HostName:         types.NamespacedName{Namespace: "host", Name: host},
	}
}

func TestStoreRejectsTheSecondObjectToday(t *testing.T) {
	s := newStore(t)
	first, second := mapping(prodInTeam, legacyName(prodInTeam, "suffix")), mapping(inProdTeam, legacyName(inProdTeam, "suffix"))
	if err := s.AddReferenceAndSave(t.Context(), first, first); err != nil {
		t.Fatal(err)
	}
	if err := s.AddReferenceAndSave(t.Context(), second, second); err == nil {
		t.Fatal("the store accepted two virtual objects for one host name")
	}
}

func TestStoreAcceptsThePlanTwice(t *testing.T) {
	inv, err := readInventory([]string{file(t, pairYAML+configMap(digestA, "team")+configMap(digestB, "team"))})
	if err != nil {
		t.Fatal(err)
	}
	p, err := makePlan(inv, nil, "suffix")
	if err != nil {
		t.Fatal(err)
	}
	s := newStore(t)
	for range 2 {
		for o, host := range p.Names {
			m := mapping(o, host)
			if err := s.AddReferenceAndSave(t.Context(), m, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	for o, host := range p.Names {
		if got, _ := s.VirtualToHostName(t.Context(), mapping(o, host).Virtual()); got.Name != host {
			t.Errorf("%s: store has %q, plan has %q", o, got.Name, host)
		}
	}
}

// If the naming function changes, vCluster's recorder still answers with the
// recorded name. This is what lets a new scheme leave synced objects alone.
func TestRecorderKeepsRecordedNamesUnderANewScheme(t *testing.T) {
	s := newStore(t)
	keeper := mapping(prodInTeam, legacyName(prodInTeam, "suffix"))
	if err := s.AddReferenceAndSave(t.Context(), keeper, keeper); err != nil {
		t.Fatal(err)
	}

	mapper := generic.WithRecorder(newSchemeMapper{})
	resolve := func(o Object) string {
		virtual := types.NamespacedName{Namespace: o.Namespace, Name: o.Name}
		ctx := synccontext.WithMapping(context.Background(), synccontext.NameMapping{
			GroupVersionKind: mappings.ConfigMaps(), VirtualName: virtual,
		})
		return mapper.VirtualToHost(&synccontext.SyncContext{Context: ctx, Mappings: mappings.NewMappingsRegistry(s)}, virtual, nil).Name
	}
	for range 2 {
		if got := resolve(prodInTeam); got != keeper.HostName.Name {
			t.Errorf("the synced object was renamed to %q", got)
		}
		if got, want := resolve(inProdTeam), distinctName("redis", "prod-x-team", "suffix"); got != want {
			t.Errorf("the loser got %q, want %q", got, want)
		}
	}
}

// newSchemeMapper stands for a vCluster mapper that uses proposedName. Methods
// of the interface that the test does not reach are left nil.
type newSchemeMapper struct{ synccontext.Mapper }

func (newSchemeMapper) GroupVersionKind() schema.GroupVersionKind { return mappings.ConfigMaps() }

func (newSchemeMapper) VirtualToHost(_ *synccontext.SyncContext, req types.NamespacedName, _ client.Object) types.NamespacedName {
	return types.NamespacedName{Namespace: "host", Name: proposedName(req.Name, req.Namespace, "suffix")}
}
