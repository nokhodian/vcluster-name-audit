package main

import (
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"strings"

	"github.com/loft-sh/vcluster/pkg/util/translate"
)

const (
	maxNameLen = 63 // the limit vCluster's SafeConcatName enforces
	digestLen  = 26 // base32 characters, so 130 bits of SHA-256
	separator  = "-x-"
)

var digestEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// legacyName is the name vCluster gives an object today. The work is done by
// vCluster's own function, imported at the release pinned in go.mod.
func legacyName(o Object, vcluster string) string {
	if isAPIServerService(o) {
		return vcluster
	}
	return translate.SingleNamespaceHostName(o.Name, o.Namespace, vcluster)
}

// isAPIServerService matches the special case in vCluster's service, endpoints
// and endpointslice mappers: default/kubernetes is named after the vCluster.
func isAPIServerService(o Object) bool {
	if o.Name != "kubernetes" || o.Namespace != "default" {
		return false
	}
	return o.Kind == "Service" || o.Kind == "Endpoints" || o.Kind == "EndpointSlice"
}

// proposedName is the replacement scheme for one vCluster name. It keeps
// today's name when that name fits and can only be read one way, and calls
// distinctName otherwise.
func proposedName(name, namespace, vcluster string) string {
	joined := join(name, namespace, vcluster)
	if len(joined) <= maxNameLen && countSeparators(name+separator+namespace) == 1 {
		return joined
	}
	return distinctName(name, namespace, vcluster)
}

// distinctName never returns a name of today's form. If it fits, it records
// both lengths, so (name, namespace) can be read back out of it. If not, it
// ends in a digest of an unambiguous encoding of the triple.
func distinctName(name, namespace, vcluster string) string {
	joined := join(name, namespace, vcluster)
	tagged := fmt.Sprintf("%s-n%d-%d", joined, len(name), len(namespace))
	if len(tagged) <= maxNameLen {
		return tagged
	}

	// "/" is not allowed in any of the three parts, so different triples
	// always give different input to the hash.
	sum := sha256.Sum256([]byte(name + "/" + namespace + "/" + vcluster))
	digest := digestEncoding.EncodeToString(sum[:])[:digestLen]
	prefix := joined[:min(len(joined), maxNameLen-1-digestLen)]
	return strings.TrimRight(prefix, "-.") + "-" + digest
}

func join(name, namespace, vcluster string) string {
	return name + separator + namespace + separator + vcluster
}

// countSeparators counts overlapping occurrences: "a-x-x-b" has two.
func countSeparators(s string) int {
	n := 0
	for i := range s {
		if strings.HasPrefix(s[i:], separator) {
			n++
		}
	}
	return n
}
