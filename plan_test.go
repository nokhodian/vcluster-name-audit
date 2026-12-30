package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const pairYAML = `# the pair from issue 4201
apiVersion: v1
kind: ConfigMap
metadata: {name: redis-x-prod, namespace: team}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: redis, namespace: prod-x-team}
`

var (
	prodInTeam = Object{Kind: "ConfigMap", Namespace: "team", Name: "redis-x-prod"}
	inProdTeam = Object{Kind: "ConfigMap", Namespace: "prod-x-team", Name: "redis"}
)

func TestAuditFindsTheIssuePair(t *testing.T) {
	asList := `{"apiVersion":"v1","kind":"ConfigMapList","items":[
		{"metadata":{"name":"redis-x-prod","namespace":"team"}},
		{"metadata":{"name":"redis","namespace":"prod-x-team"}}]}`
	for name, content := range map[string]string{"yaml": pairYAML, "kubectl list": asList} {
		t.Run(name, func(t *testing.T) {
			code, out, _ := cli("audit", "--vcluster", "suffix", file(t, content))
			if code != 1 {
				t.Fatalf("exit status %d, want 1", code)
			}
			for _, want := range []string{"2 objects checked, 1 collisions", "redis-x-prod-x-team-x-suffix",
				"same joined string", prodInTeam.String(), inProdTeam.String()} {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestAuditReportsAGroupOfThree(t *testing.T) {
	inv, err := readInventory([]string{file(t,
		configMap("a", "b-x-c-x-d")+configMap("a-x-b", "c-x-d")+configMap("a-x-b-x-c", "d"))})
	if err != nil {
		t.Fatal(err)
	}
	got := findCollisions(inv, "suffix")
	if len(got) != 1 || len(got[0].Objects) != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestAuditAcceptsInputWithoutCollisions(t *testing.T) {
	// The same colliding names in two kinds are fine: mappings are per kind.
	input := configMap("redis-x-prod", "team") + configMap("redis", "team") + configMap("redis", "team") + `---
apiVersion: v1
kind: Service
metadata: {name: redis, namespace: prod-x-team}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: redis}
`
	code, out, stderr := cli("audit", "--vcluster", "suffix", file(t, input))
	if code != 0 || !strings.Contains(out, "3 objects checked, 0 collisions") || !strings.Contains(out, "Deployment.apps (1)") {
		t.Fatalf("exit status %d\n%s%s", code, out, stderr)
	}
}

func TestMalformedInput(t *testing.T) {
	for name, content := range map[string]string{
		"broken yaml":         "kind: [",
		"broken json":         `{"kind": "ConfigMap",`,
		"not an object":       "just text",
		"a sequence":          "- a\n- b",
		"no kind":             "apiVersion: v1\nmetadata: {name: a}",
		"no name":             "apiVersion: v1\nkind: ConfigMap\nmetadata: {namespace: team}",
		"invalid name":        "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: Not_Valid}",
		"invalid namespace":   "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: a.b}",
		"list item, no kind":  `{"apiVersion":"v1","kind":"List","items":[{"metadata":{"name":"a"}}]}`,
		"second document bad": pairYAML + "---\nkind: [",
		"empty":               "",
		"only comments":       "# nothing\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, command := range []string{"audit", "plan"} {
				code, out, stderr := cli(command, "--vcluster", "suffix", file(t, content))
				if code != 2 || !strings.HasPrefix(stderr, "error: ") || out != "" {
					t.Errorf("%s: exit status %d, stdout %q, stderr %q", command, code, out, stderr)
				}
			}
		})
	}
}

func TestPlanRenamesOnlyTheLoser(t *testing.T) {
	input := pairYAML + configMap("untouched", "team")
	inv, err := readInventory([]string{file(t, input)})
	if err != nil {
		t.Fatal(err)
	}
	const legacy = "redis-x-prod-x-team-x-suffix"

	// Whoever is recorded keeps the name, in either direction.
	for keeper, loser := range map[Object]Object{prodInTeam: inProdTeam, inProdTeam: prodInTeam} {
		p, err := makePlan(inv, map[Object]string{keeper: legacy}, "suffix")
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Moves) != 1 || p.Moves[0].Object != loser || p.Moves[0].Keeper != keeper || p.Moves[0].Assumed {
			t.Fatalf("moves: %+v", p.Moves)
		}
		if p.Names[keeper] != legacy || p.Names[loser] == legacy {
			t.Fatalf("names: %v", p.Names)
		}
	}

	p, err := makePlan(inv, nil, "suffix")
	if err != nil || len(p.Moves) != 1 || !p.Moves[0].Assumed {
		t.Fatalf("without a record the keeper must be marked as assumed: %+v, %v", p.Moves, err)
	}
}

func TestPlanPrefersTheOlderObject(t *testing.T) {
	older := strings.Replace(configMap("redis-x-prod", "team"), "name:", "creationTimestamp: 2025-01-01T00:00:00Z, name:", 1)
	newer := strings.Replace(configMap("redis", "prod-x-team"), "name:", "creationTimestamp: 2026-01-01T00:00:00Z, name:", 1)
	inv, err := readInventory([]string{file(t, newer+older)})
	if err != nil {
		t.Fatal(err)
	}
	p, err := makePlan(inv, nil, "suffix")
	if err != nil || len(p.Moves) != 1 || p.Moves[0].Object != inProdTeam {
		t.Fatalf("moves: %+v, %v", p.Moves, err)
	}
}

func TestPlanIsIdempotent(t *testing.T) {
	input := file(t, pairYAML+configMap(digestA, "team")+configMap(digestB, "team")+configMap("untouched", "team"))
	names := filepath.Join(t.TempDir(), "names.json")
	args := []string{"plan", "--vcluster", "suffix", "--names", names, "--write", input}

	code, out, stderr := cli(args...)
	if code != 0 || !strings.Contains(out, "3 keep their name, 2 get a new one") || !strings.Contains(out, "5 names added") {
		t.Fatalf("first run: %d\n%s%s", code, out, stderr)
	}
	first := read(t, names)

	code, out, _ = cli(args...)
	if code != 0 || !strings.Contains(out, "5 keep their name, 0 get a new one") || !strings.Contains(out, "0 names added") {
		t.Fatalf("second run: %d\n%s", code, out)
	}
	if !bytes.Equal(first, read(t, names)) {
		t.Fatal("the second run changed the names file")
	}

	// A new object that collides with a recorded one moves; nobody else does.
	before, _ := loadNames(names, "suffix")
	cli("plan", "--vcluster", "suffix", "--names", names, "--write", input, file(t, configMap("un", "touched")+configMap("untouched-x-team", "a")+configMap("untouched", "team-x-a")))
	after, _ := loadNames(names, "suffix")
	if len(after) != len(before)+3 {
		t.Fatalf("%d names, want %d", len(after), len(before)+3)
	}
	for o, host := range before {
		if after[o] != host {
			t.Errorf("%s changed from %s to %s", o, host, after[o])
		}
	}
}

func TestHostListDecidesTheKeeper(t *testing.T) {
	item := func(host, manager, name, namespace string) string {
		return `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"` + host + `","namespace":"host",
			"labels":{"vcluster.loft.sh/managed-by":"` + manager + `"},
			"annotations":{"vcluster.loft.sh/object-name":"` + name + `","vcluster.loft.sh/object-namespace":"` + namespace + `"}}}`
	}
	list := func(items ...string) string {
		return file(t, `{"apiVersion":"v1","kind":"List","items":[`+strings.Join(items, ",")+`]}`)
	}
	const legacy = "redis-x-prod-x-team-x-suffix"

	got, err := readHostNames(list(item(legacy, "suffix", "redis-x-prod", "team"), item("other", "someone-else", "redis", "team")), "suffix")
	if err != nil || !reflect.DeepEqual(got, map[Object]string{prodInTeam: legacy}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := readHostNames(list(item("one", "suffix", "redis", "team"), item("two", "suffix", "redis", "team")), "suffix"); err == nil {
		t.Fatal("two host objects for one virtual object must be an error")
	}
	if _, err := mergeNames(map[Object]string{prodInTeam: "x"}, got); err == nil {
		t.Fatal("a names file that contradicts the host must be an error")
	}
}

func TestNamesFileIsChecked(t *testing.T) {
	for name, content := range map[string]string{
		"not json":       "{",
		"other vcluster": `{"vcluster":"other","names":[]}`,
		"no host name":   `{"vcluster":"suffix","names":[{"kind":"ConfigMap","namespace":"a","name":"b"}]}`,
	} {
		if _, err := loadNames(file(t, content), "suffix"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestAPIServerServiceIsNamedAfterTheVCluster(t *testing.T) {
	if got := legacyName(Object{Kind: "Service", Namespace: "default", Name: "kubernetes"}, "suffix"); got != "suffix" {
		t.Fatalf("got %q", got)
	}
}

func configMap(name, namespace string) string {
	return "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + ", namespace: " + namespace + "}\n"
}

func file(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func cli(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}
