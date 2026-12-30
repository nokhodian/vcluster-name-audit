# vcluster-name-audit

Finds virtual objects that vCluster maps to the same host name, and plans new names for the losers only.

A prototype for [loft-sh/vcluster#4201](https://github.com/loft-sh/vcluster/issues/4201), built with AI coding agents. Not affiliated with vCluster Labs. **No live cluster was used:** everything here was checked against vCluster's source and by running vCluster's own Go code in memory.

## The problem

vCluster names a host object by joining name, namespace and vCluster name with `-x-`. Names may contain `-x-` themselves, so two objects can get one host name:

| Virtual name | Virtual namespace | Host name |
|---|---|---|
| `redis-x-prod` | `team` | `redis-x-prod-x-team-x-suffix` |
| `redis` | `prod-x-team` | `redis-x-prod-x-team-x-suffix` |

The mapping store keeps the first and rejects the second, which then never syncs. vCluster logs an error, but the virtual object shows nothing. The reporter calls the migration "the real question", because a new scheme would rename every synced object.

The version read is **vCluster v0.38.1** (commit `5c36ab05979efd393d87ddfc5216478d79b5a074`), the latest release on 30 December 2026. The problem is still there:

- `pkg/util/translate/single_namespace.go`: `SingleNamespaceHostName` does the join.
- `pkg/util/translate/translate.go`: over 63 characters, `SafeConcatName` adds a digest of the same joined string, so the digest is the same too.
- `pkg/mappings/store/store.go`: `checkNameConflict` rejects the second object.
- `pkg/mappings/generic/recorder.go`: `VirtualToHost` logs that error and returns an empty name.

## Run it

Needs Go 1.26.10 or later, and network access the first time.

```sh
go test ./...
./demo/run.sh
```

The first build took about 90 seconds on a laptop, downloads included, and longer when the machine was busy. The tool imports vCluster's own naming function, which brings about 1,650 packages with it. Later builds use Go's cache.

The demo reads [`demo/virtual.yaml`](demo/virtual.yaml) and [`demo/host.json`](demo/host.json), which are **sample data written for this demo**. Its output is saved in [`demo/output.txt`](demo/output.txt).

On your own data, with `my-vcluster` as the vCluster name:

```sh
go build -o bin/vcluster-name-audit .

# inside the virtual cluster
kubectl get configmaps,services,pods -A -o json > virtual.json
# in the host namespace
kubectl get configmaps,services,pods -o json > host.json

bin/vcluster-name-audit audit --vcluster my-vcluster virtual.json
bin/vcluster-name-audit plan --vcluster my-vcluster --host host.json --names names.json --write virtual.json
```

Only metadata is used. Secrets can be checked too, but `-o json` would write their values to disk, so pipe them in instead: the file name `-` means standard input.

The tool never contacts a cluster. The only file it writes is the one given to `--names`, and only with `--write`. `audit` exits with 1 if it finds a collision, so it can gate a pipeline.

## The naming scheme

For one vCluster name, each object gets the first form that applies:

1. **Today's name**, if it fits in 63 characters and can be read only one way. Most names stay as they are.
2. **Today's name plus both lengths**, such as `redis-x-prod-x-team-x-suffix-n5-11`, if that fits.
3. **A readable prefix plus 26 base32 characters** (130 bits) of a SHA-256 digest. The hash input joins the three parts with `/`, which none of them can contain.

### What is guaranteed

- **Forms 1 and 2 are injective.** The name and namespace can be read back from the host name. The two forms cannot meet either: form 1 ends in `-x-<vCluster>`, and adding a tag that contains no `x` can never produce that ending again.
- **Form 3 is not injective, and no scheme can be.** There are far more valid (name, namespace) pairs than 63-character names. A digest only makes a collision unlikely: among a billion such objects the chance is about 1 in 10²¹, and finding a collision on purpose takes about 2⁶⁵ hashes.
- **Form 3 against form 1** is also a matter of probability, and only if the vCluster name itself ends in a 26-character segment like the digest.
- **The planner checks anyway.** If a name it needs is already taken by an object it knows, it stops with an error.

### Today's digest is short

vCluster keeps 10 hex characters, which is 40 bits. Two long names with the same first 52 characters can therefore collide without any `-x-` in them. Such a pair turned up after hashing 1.8 million candidates, which took about a second. It is in the tests and the demo:

```
payment-reconciliation-worker-settings-for-region-eu-s0lna
payment-reconciliation-worker-settings-for-region-eu-urgdb
```

This needs a shared prefix and is unlikely by accident. The issue does not mention it.

## The migration

- A name that is already recorded never changes. Records come from `--host` (vCluster's own annotations) and `--names`.
- An object without a record keeps today's name, unless another object of its kind holds it. Then it gets form 2 or 3.
- The loser was never synced, so it has no host object to rename or delete. Its new name is a first creation.
- Without a record, the plan assumes the older object is the keeper, then goes by namespace and name, and marks the choice `ASSUMED`. Use `--host` for real decisions.
- Running the plan again with the same `--names` file changes nothing.

This fits how vCluster works. Its recorder looks in the mapping store before it computes a name, so synced objects keep their names even if the function changes. `TestRecorderKeepsRecordedNamesUnderANewScheme` shows this with the real recorder and store.

**One thing to fix first in vCluster:** `pkg/controllers/resources/ingresses/translate.go` calls `translate.Default.HostName` directly for resource backends and AWS load balancer annotations, without asking the store. After a scheme change, those references could point to a new name while the object keeps its old one.

## What the tests cover

| Test | Covers |
|---|---|
| `TestIssue4201Pair` | The issue's exact pair and values |
| `TestAmbiguousPairOver63Characters`, `TestFortyBitDigestCollision` | Names over 63 characters |
| `TestShortNamesAreInjectiveExhaustively` | Every valid short pair over the letters `a`, `x` and `-`, for 7 awkward vCluster names |
| `TestProposedNamesProperty` | 180,000 generated pairs: unique, valid, at most 63 characters |
| `TestAuditAcceptsInputWithoutCollisions` | Input with no collision |
| `TestMalformedInput` | 12 kinds of broken input |
| `TestPlanRenamesOnlyTheLoser`, `TestPlanIsIdempotent` | The plan |
| `TestStoreRejectsTheSecondObjectToday`, `TestStoreAcceptsThePlanTwice` | The same facts in vCluster's real mapping store, in memory |

## Not covered

- **Applying the plan.** The names file stands in for vCluster's mapping store. Nothing here writes to etcd or patches vCluster.
- **Running syncers.** No API server, controller or upgrade was run, so the behaviour of a real migration is untested.
- **Which objects sync.** By default vCluster syncs only the config maps and secrets that are in use. The audit reports every pair that would collide if both were synced.
- **`ResourceClaim` and `ResourceClaimTemplate`.** They use `HostNameShort`, which hashes the same joined string and has the same ambiguity (`TestHostNameShortHasTheSameAmbiguity`). The tool does not audit them.
- **Other names.** Cluster-scoped objects, custom resources, events and objects imported from the host are not checked. Kinds that are skipped are listed in the output.
- **Namespace sync mode** (`sync.toHost.namespaces`), which names objects differently.
- **Several vClusters in one host namespace.** The guarantees hold for one vCluster name.

## Licence

Apache-2.0. vCluster, also Apache-2.0, is used as an unmodified dependency.
