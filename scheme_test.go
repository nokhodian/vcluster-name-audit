package main

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/loft-sh/vcluster/pkg/util/translate"
	"k8s.io/apimachinery/pkg/util/validation"
)

// The table in https://github.com/loft-sh/vcluster/issues/4201.
func TestIssue4201Pair(t *testing.T) {
	const want = "redis-x-prod-x-team-x-suffix"
	a := translate.SingleNamespaceHostName("redis-x-prod", "team", "suffix")
	b := translate.SingleNamespaceHostName("redis", "prod-x-team", "suffix")
	if a != want || b != want {
		t.Fatalf("got %q and %q, want both %q", a, b, want)
	}

	a, b = proposedName("redis-x-prod", "team", "suffix"), proposedName("redis", "prod-x-team", "suffix")
	if a != want+"-n12-4" || b != want+"-n5-11" {
		t.Fatalf("proposed names: %q and %q", a, b)
	}
}

// Over 63 characters the pair still collides: the digest covers the same string.
func TestAmbiguousPairOver63Characters(t *testing.T) {
	long := strings.Repeat("a", 60)
	a := translate.SingleNamespaceHostName(long+"-x-prod", "team", "suffix")
	b := translate.SingleNamespaceHostName(long, "prod-x-team", "suffix")
	if a != b || len(a) != 63 {
		t.Fatalf("got %q and %q", a, b)
	}
	checkPair(t, [2]string{long + "-x-prod", "team"}, [2]string{long, "prod-x-team"})
}

// These two names have no "-x-" in them. They collide because vCluster keeps
// 40 bits of the digest. Found by hashing 1.8 million candidate names.
func TestFortyBitDigestCollision(t *testing.T) {
	a := translate.SingleNamespaceHostName(digestA, "team", "suffix")
	b := translate.SingleNamespaceHostName(digestB, "team", "suffix")
	if a != b {
		t.Fatalf("got %q and %q", a, b)
	}
	checkPair(t, [2]string{digestA, "team"}, [2]string{digestB, "team"})
}

const (
	digestA = "payment-reconciliation-worker-settings-for-region-eu-s0lna"
	digestB = "payment-reconciliation-worker-settings-for-region-eu-urgdb"
)

func checkPair(t *testing.T, a, b [2]string) {
	t.Helper()
	pa, pb := proposedName(a[0], a[1], "suffix"), proposedName(b[0], b[1], "suffix")
	if pa == pb || len(pa) > 63 || len(pb) > 63 {
		t.Fatalf("proposed names: %q and %q", pa, pb)
	}
}

// HostNameShort (ResourceClaim, ResourceClaimTemplate) hashes the same joined
// string, so the issue's pair collides there as well.
func TestHostNameShortHasTheSameAmbiguity(t *testing.T) {
	short := translate.NewSingleNamespaceTranslator("host")
	a, b := short.HostNameShort(nil, "redis-x-prod", "team"), short.HostNameShort(nil, "redis", "prod-x-team")
	if a != b {
		t.Fatalf("got %s and %s", a, b)
	}
}

func TestUnambiguousNamesStayTheSame(t *testing.T) {
	for _, c := range [][2]string{{"redis", "team"}, {"kube-root-ca.crt", "default"}, {"x", "x"}, {"max-xy", "a-x1"}} {
		legacy := translate.SingleNamespaceHostName(c[0], c[1], "suffix")
		if got := proposedName(c[0], c[1], "suffix"); got != legacy {
			t.Errorf("%v: got %q, want today's name %q", c, got, legacy)
		}
	}
}

// vCluster names that could be mistaken for a tag or for part of the join.
var trickySuffixes = []string{"suffix", "x", "n1-1", "x-n1-1", "n1-1-n1-1", "a-x-a", "x-x"}

// Every valid (name, namespace) pair over the alphabet {a, x, -}, names up to
// 7 characters and namespaces up to 5. All fit in 63 characters, so here the
// scheme must be exactly injective, with no digest involved.
func TestShortNamesAreInjectiveExhaustively(t *testing.T) {
	names, namespaces := words("ax-", 7), words("ax-", 5)
	for _, suffix := range trickySuffixes {
		proposed, distinct := map[string][2]string{}, map[string][2]string{}
		legacyCollisions, legacy := 0, map[string]bool{}
		for _, name := range names {
			for _, namespace := range namespaces {
				pair := [2]string{name, namespace}
				insert(t, proposed, proposedName(name, namespace, suffix), pair)
				insert(t, distinct, distinctName(name, namespace, suffix), pair)
				old := translate.SingleNamespaceHostName(name, namespace, suffix)
				if legacy[old] {
					legacyCollisions++
				}
				legacy[old] = true
			}
		}
		// A distinct name is also never a name of today's scheme.
		for name := range distinct {
			if legacy[name] {
				t.Fatalf("%s is also a name of today's scheme", name)
			}
		}
		if legacyCollisions == 0 {
			t.Fatal("today's scheme did not collide: the test input is too tame")
		}
	}
}

// Random names built from parts that provoke collisions, across all lengths.
func TestProposedNamesProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(4201))
	for _, suffix := range append(trickySuffixes, strings.Repeat("s", 40), strings.Repeat("s", 63)) {
		seen, legacy := map[string][2]string{}, map[string][2]string{}
		legacyCollisions := 0
		for range 20000 {
			pair := [2]string{randomName(rng, 253, true), randomName(rng, 63, false)}
			got := proposedName(pair[0], pair[1], suffix)
			insert(t, seen, got, pair)
			if len(got) > 63 {
				t.Fatalf("%v: %q has %d characters", pair, got, len(got))
			}
			if msgs := validation.IsDNS1123Subdomain(got); len(msgs) > 0 {
				t.Fatalf("%v: %q: %s", pair, got, msgs[0])
			}
			if got != proposedName(pair[0], pair[1], suffix) {
				t.Fatalf("%v: not deterministic", pair)
			}
			old := translate.SingleNamespaceHostName(pair[0], pair[1], suffix)
			if other, ok := legacy[old]; ok && other != pair {
				legacyCollisions++
			}
			legacy[old] = pair
		}
		if legacyCollisions == 0 {
			t.Fatal("today's scheme did not collide: the test input is too tame")
		}
	}
}

func insert(t *testing.T, seen map[string][2]string, host string, pair [2]string) {
	t.Helper()
	if other, ok := seen[host]; ok && other != pair {
		t.Fatalf("%v and %v both map to %q", other, pair, host)
	}
	seen[host] = pair
}

// words returns every valid DNS label over the alphabet, up to max characters.
func words(alphabet string, max int) []string {
	var out []string
	var grow func(string)
	grow = func(word string) {
		if len(validation.IsDNS1123Label(word)) == 0 {
			out = append(out, word)
		}
		if len(word) < max {
			for _, r := range alphabet {
				grow(word + string(r))
			}
		}
	}
	grow("")
	return out
}

// randomName joins a few parts. Short ones are common, so that pairs meet.
func randomName(rng *rand.Rand, max int, dots bool) string {
	parts := []string{"a", "b", "x", "redis", "prod", "n1", "7", strings.Repeat("long", 12)}
	name := parts[rng.Intn(len(parts))]
	for range rng.Intn(5) {
		sep := "-"
		if dots && rng.Intn(8) == 0 {
			sep = "."
		}
		next := name + sep + parts[rng.Intn(len(parts))]
		if len(next) > max {
			break
		}
		name = next
	}
	return name
}
