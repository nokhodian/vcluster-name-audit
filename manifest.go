package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/loft-sh/vcluster/pkg/util/translate"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// Object identifies one namespaced object. Two objects can only collide if
// group and kind match, because vCluster's mapping store is keyed by both.
type Object struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (o Object) kind() string {
	if o.Group == "" {
		return o.Kind
	}
	return o.Kind + "." + o.Group
}

func (o Object) String() string { return o.kind() + " " + o.Namespace + "/" + o.Name }

func less(a, b Object) bool {
	if a.kind() != b.kind() {
		return a.kind() < b.kind()
	}
	if a.Namespace != b.Namespace {
		return a.Namespace < b.Namespace
	}
	return a.Name < b.Name
}

// longNameKinds lists the kinds whose mapper calls translate.Default.HostName
// in vCluster v0.38.1 (pkg/mappings/resources and
// pkg/controllers/resources/poddisruptionbudgets).
var longNameKinds = map[string]bool{
	"ConfigMap": true, "Endpoints": true, "PersistentVolumeClaim": true,
	"Pod": true, "Secret": true, "Service": true, "ServiceAccount": true,
	"EndpointSlice.discovery.k8s.io":             true,
	"Ingress.networking.k8s.io":                  true,
	"NetworkPolicy.networking.k8s.io":            true,
	"PodDisruptionBudget.policy":                 true,
	"BackendTLSPolicy.gateway.networking.k8s.io": true,
	"Gateway.gateway.networking.k8s.io":          true,
	"HTTPRoute.gateway.networking.k8s.io":        true,
	"ReferenceGrant.gateway.networking.k8s.io":   true,
	"TLSRoute.gateway.networking.k8s.io":         true,
	"VolumeSnapshot.snapshot.storage.k8s.io":     true,
}

type rawObject struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   metav1.ObjectMeta `json:"metadata"`
	Items      []rawObject       `json:"items"`
}

func (r rawObject) object() Object {
	group, _, found := strings.Cut(r.APIVersion, "/")
	if !found {
		group = ""
	}
	return Object{Group: group, Kind: r.Kind, Namespace: r.Metadata.Namespace, Name: r.Metadata.Name}
}

// Inventory is what was read from the virtual cluster's manifests.
type Inventory struct {
	Created map[Object]time.Time // zero time if the manifest has no creationTimestamp
	Skipped map[string]int       // kinds this tool does not name
}

func (inv Inventory) sorted() []Object {
	objects := make([]Object, 0, len(inv.Created))
	for o := range inv.Created {
		objects = append(objects, o)
	}
	sort.Slice(objects, func(i, j int) bool { return less(objects[i], objects[j]) })
	return objects
}

func readInventory(paths []string) (Inventory, error) {
	inv := Inventory{Created: map[Object]time.Time{}, Skipped: map[string]int{}}
	for _, path := range paths {
		raws, err := readFile(path)
		if err != nil {
			return inv, err
		}
		for _, raw := range raws {
			o := raw.object()
			if !longNameKinds[o.kind()] {
				inv.Skipped[o.kind()]++
				continue
			}
			if o.Namespace == "" {
				o.Namespace = "default" // as kubectl apply does
			}
			if err := validate(o); err != nil {
				return inv, fmt.Errorf("%s: %w", path, err)
			}
			inv.Created[o] = raw.Metadata.CreationTimestamp.Time
		}
	}
	if len(inv.Created) == 0 {
		return inv, errors.New("no objects of a supported kind in the input")
	}
	return inv, nil
}

func validate(o Object) error {
	if o.Name == "" {
		return fmt.Errorf("%s in namespace %q has no metadata.name", o.kind(), o.Namespace)
	}
	if msgs := validation.IsDNS1123Subdomain(o.Name); len(msgs) > 0 {
		return fmt.Errorf("invalid name %q: %s", o.Name, msgs[0])
	}
	if msgs := validation.IsDNS1123Label(o.Namespace); len(msgs) > 0 {
		return fmt.Errorf("invalid namespace %q: %s", o.Namespace, msgs[0])
	}
	return nil
}

// readHostNames reads a kubectl list taken from the host namespace and returns
// the name each synced object really has there, using vCluster's annotations.
// Objects that another vCluster or nobody manages are ignored.
func readHostNames(path, vcluster string) (map[Object]string, error) {
	raws, err := readFile(path)
	if err != nil {
		return nil, err
	}
	names := map[Object]string{}
	for _, raw := range raws {
		o, meta := raw.object(), raw.Metadata
		recorded, hasRecorded := meta.Annotations[translate.HostNameAnnotation]
		if !longNameKinds[o.kind()] || meta.Labels[translate.MarkerLabel] != vcluster ||
			meta.Annotations[translate.NameAnnotation] == "" || hasRecorded && recorded != meta.Name {
			continue
		}
		o.Name = meta.Annotations[translate.NameAnnotation]
		o.Namespace = meta.Annotations[translate.NamespaceAnnotation]
		if err := validate(o); err != nil {
			return nil, fmt.Errorf("%s: host object %q: %w", path, meta.Name, err)
		}
		if other, ok := names[o]; ok && other != meta.Name {
			return nil, fmt.Errorf("%s: %s has two host objects, %s and %s", path, o, other, meta.Name)
		}
		names[o] = meta.Name
	}
	return names, nil
}

// readFile reads JSON or YAML, one or many documents, and flattens lists.
// The path "-" is standard input.
func readFile(path string) ([]rawObject, error) {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}

	var objects []rawObject
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	for n := 1; ; n++ {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return objects, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: document %d: %w", path, n, err)
		}
		asJSON, err := yaml.YAMLToJSON(doc)
		if err != nil {
			return nil, fmt.Errorf("%s: document %d: %w", path, n, err)
		}
		if string(asJSON) == "null" { // empty, or only comments
			continue
		}
		var raw rawObject
		if err := json.Unmarshal(asJSON, &raw); err != nil {
			return nil, fmt.Errorf("%s: document %d is not a Kubernetes object: %w", path, n, err)
		}
		flat, err := flatten(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: document %d: %w", path, n, err)
		}
		objects = append(objects, flat...)
	}
}

func flatten(raw rawObject) ([]rawObject, error) {
	if raw.Kind == "" || raw.APIVersion == "" {
		return nil, errors.New("object has no kind or no apiVersion")
	}
	itemKind, isList := strings.CutSuffix(raw.Kind, "List")
	if !isList {
		return []rawObject{raw}, nil
	}
	var objects []rawObject
	for i, item := range raw.Items {
		// Items of a typed list such as ConfigMapList may leave these out.
		if item.Kind == "" && itemKind != "" {
			item.Kind, item.APIVersion = itemKind, raw.APIVersion
		}
		flat, err := flatten(item)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
		objects = append(objects, flat...)
	}
	return objects, nil
}
