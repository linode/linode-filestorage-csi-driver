# 🧪 Testing

## 📜 Table of Contents

1. [Running the tests](#-running-the-tests)
2. [What is covered](#-what-is-covered)
3. [Mocks](#-mocks)
4. [Writing a test](#-writing-a-test)
5. [Manual verification against a real cluster](#-manual-verification-against-a-real-cluster)
6. [Chainsaw storage E2E](#-chainsaw-storage-e2e)
7. [CSI sanity](#-csi-sanity)
8. [What CI runs](#-what-ci-runs)

## ▶ Running the tests

```sh
mise run test
```

That is `go test ./... -cover -coverprofile=coverage.out -outputdir=. -coverpkg=./...`. Note `-coverpkg=./...`, which measures coverage across every package rather than only the package under test, so the number reflects how much of the driver the whole suite exercises.

```sh
# Coverage as HTML
mise run cover

# One package
go test ./internal/driver/...

# One test, verbose
go test ./internal/driver/ -run TestCreateVolume -v

# With the race detector
go test -race ./...
```

The whole suite is hermetic: no network, no cluster, no Linode token. If a test needs any of those, it is in the wrong place.

## 🎯 What is covered

| Test file | Subject |
| --- | --- |
| `internal/driver/controllerserver_test.go` | Every controller RPC, including error paths |
| `internal/driver/controller_helpers_test.go` | Parameter parsing, handle formats, label normalization, idempotency comparisons, error mapping |
| `internal/driver/nodeserver_test.go` | Node RPC validation, locking, stats |
| `internal/driver/nodeserver_helpers_test.go` | Mount option assembly, mount-point setup |
| `internal/driver/metadata_test.go` | Node identity, workload kubeconfig selection, retryable region discovery, and concurrent region-cache reuse |
| `internal/driver/identityserver_test.go` | Plugin info, capabilities, probe readiness |
| `internal/driver/driver_test.go` | Setup, role validation, capability advertisement |
| `pkg/linode-client/client_test.go` | Client construction and configuration |
| `pkg/mount-manager/safe_mounter_test.go` | The mounter wrapper |
| `tests/sanity/sanity_test.go` | `csi-sanity` against the real servers over fakes. See [CSI sanity](#-csi-sanity) |

Focused boundary tests cover composite handles, label truncation, HTTP-to-gRPC error mapping, and region discovery that retries failures but caches successful results across concurrent requests.

## 🎭 Mocks

Three interfaces are mocked with `gomock`, generated into `mocks/`:

| Mock | Generated from |
| --- | --- |
| `mocks/mock_linodeclient.go` | `pkg/linode-client/client.go` |
| `mocks/mock_safe-mounter.go` | `pkg/mount-manager/safe_mounter.go` |
| `mocks/mock_filesystem.go` | `pkg/filesystem/filesystem.go` |

```sh
mise run gen-mock
```

Regenerate whenever you change one of those interfaces, and commit the result. `mise run ci` runs `gen-mock` before `vet`, so stale mocks surface as a compile error in CI rather than as a confusing test failure. Never edit a file in `mocks/` by hand.

`mocks/mock_metadata.go` also exists and is checked in but is not produced by `gen-mock`; leave it alone unless you are changing the metadata interfaces deliberately.

The mock client is what makes the controller tests possible: they assert on the exact sequence of Linode API calls, which is the only way to pin down behavior like "publish makes no API write when the Linode is already in the ACL".

## ✍ Writing a test

The existing tests are table-driven with `gomock` expectations. The shape to follow:

```go
func TestSomething(t *testing.T) {
  t.Parallel()
  
  for _, tt := range []struct {
  name    string
  setup   func(*mocks.MockLinodeClient)
  wantErr codes.Code
  }{
    {
      name: "success",
      setup: func(c *mocks.MockLinodeClient) {
      c.EXPECT().GetNFSSpace(gomock.Any(), 42).Return(&linodego.NFSSpace{ID: 42}, nil)
      },
    },
    {
      name: "space not found",
      setup: func(c *mocks.MockLinodeClient) {
      c.EXPECT().GetNFSSpace(gomock.Any(), 42).Return(nil, &linodego.Error{Code: 404})
      },
      wantErr: codes.NotFound,
    },
  } {
    t.Run(tt.name, func(t *testing.T) {
      t.Parallel()
      // ...
    })
  }
}
```

Two conventions that matter here:

- **Assert on the gRPC code, not the message string.** The codes are the contract with the sidecars; the messages are not.
- **Cover the idempotent path.** Every operation that can be retried has a "second call finds the existing resource" path, and that path is where the real bugs live. A new RPC without such a test is incomplete.

Run `mise run lint` before pushing. `golangci-lint run --fix` will reformat as it goes, so run it before you finalize a diff rather than after.

## 🔬 Manual verification against a real cluster

The unit tests cannot tell you whether a mount works. For that, use the [development cluster](./development-setup.md#-creating-a-development-cluster) and walk the full lifecycle.

```sh
export KUBECONFIG="$(pwd)/nfs-csi-driver-dev-kubeconfig"
```

**1. The driver registered.**

```sh
kubectl -n kube-system get pods -l role=csi-linode
kubectl get csidrivers linodenfs.csi.linode.com
kubectl get csinodes -o 'custom-columns=NODE:.metadata.name,DRIVERS:.spec.drivers[*].name'
```

Every node must list the driver. A node that does not will never mount anything.

**2. Provisioning.**

```sh
kubectl apply -f - <<'EOF'
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: linode-nfs-test
provisioner: linodenfs.csi.linode.com
parameters:
  linodenfs.csi.linode.com/space-id: "42"
reclaimPolicy: Delete
allowVolumeExpansion: true
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: test-pvc
spec:
  accessModes: [ReadWriteMany]
  storageClassName: linode-nfs-test
  resources:
    requests:
      storage: 10Gi
EOF

kubectl wait --for=jsonpath='{.status.phase}'=Bound pvc/test-pvc --timeout=10m
```

The filesystem activation wait uses the `csi-provisioner` RPC deadline. The Helm chart defaults that deadline to five minutes. The driver reads the Space access policy only for its mTLS mode; it does not validate, wait on, or update it. Make sure the policy is enabled, `active`, and admits the test cluster's VPC before this step, or the PVC binds and the mount in the next step fails.

**3. Mounting, and the multi-node case that matters most.**

```sh
kubectl apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: test-writers
spec:
  replicas: 3
  selector:
    matchLabels: {app: test-writers}
  template:
    metadata:
      labels: {app: test-writers}
    spec:
      affinity:
        podAntiAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            - labelSelector:
                matchLabels: {app: test-writers}
              topologyKey: kubernetes.io/hostname
      containers:
        - name: writer
          image: busybox
          command: [/bin/sh, -c, 'echo "$(hostname) $(date)" >> /data/shared.log; sleep 86400']
          volumeMounts: [{name: data, mountPath: /data}]
      volumes:
        - name: data
          persistentVolumeClaim: {claimName: test-pvc}
EOF

kubectl rollout status deploy/test-writers --timeout=5m
kubectl exec deploy/test-writers -- cat /data/shared.log
```

The anti-affinity forces one replica per node, so `shared.log` containing three distinct hostnames proves that `ReadWriteMany` across nodes actually works. That is the single most valuable manual check, because it is exactly what unit tests cannot cover.

**4. Volume stats.**

```sh
kubectl exec deploy/test-writers -- df -h /data
```

**5. Cleanup, in order.**

```sh
kubectl delete deploy test-writers
kubectl delete pvc test-pvc
kubectl delete sc linode-nfs-test
```

Then confirm the backend filesystem is actually gone, since a leak here is invisible from Kubernetes:

```sh
curl -sS -H "Authorization: Bearer ${LINODE_API_TOKEN}" \
  https://api.linode.com/v4beta/nfs/spaces/42/filesystems
```

Things worth deliberately breaking while you are in here, because each one exercises a distinct code path that is easy to regress:

| Scenario | Expected |
| --- | --- |
| A `StorageClass` with neither space parameter | PVC stays `Pending` with `InvalidArgument` in the events |
| A `space-id` that does not exist | `NotFound` |
| `volumeMode: Block` | `InvalidArgument: only mount volume capabilities are supported` |
| A `dataSource` of `kind: PersistentVolumeClaim` | `InvalidArgument: unsupported volume content source` |
| Deleting the PVC while a pod still uses it | The PVC waits on `pvc-protection` until the pod is gone |
| Restarting the node DaemonSet with a pod mounted | The pod keeps working; the mount lives in the host namespace |
| Two pods on the same node sharing the PVC | Both start without serializing; publish locks the path, not the volume |

## 🪚 Chainsaw storage E2E

Run this suite only on an authorized cluster with the driver installed. Use an existing Linode NFS StorageClass that points to an existing NFS Space. The read-write, read-only, expansion, and NFS connection tests need at least three schedulable nodes. The squash-policy and NFS connection tests create temporary StorageClasses using the existing class. Chainsaw creates and deletes a namespace for each test. It leaves the existing StorageClass and Space unchanged.

To run the full suite, set `KUBECONFIG`, `E2E_STORAGE_CLASS`, and the scenario-specific API inputs documented below:

```sh
KUBECONFIG=/path/to/test.kubeconfig E2E_STORAGE_CLASS=<storage-class-name> mise run e2e-test
```

Validate the configuration and all Chainsaw test manifests without a cluster:

```sh
mise run chainsaw-lint
```

### Shared read-write files

The test creates one RWX PVC and six labeled consumers, two pinned to each of three distinct nodes. Every initial consumer writes a per-pod payload and verifies the exact contents from all six. It then tests read/write after deleting one consumer and all consumers from one node, remounts replacements there, and stops and waits for all consumers before six new consumers mount the same PVC and verify persisted data. A test-level `catch` scrubs data on failure; a final named phase scrubs on success. Both paths reuse a running consumer or create a bounded cleanup Pod only when none is running. Cleanup failures propagate before Chainsaw deletes test resources; the PVC has no custom finalizer.

Each phase verifies the same six original records plus that phase's new per-consumer writes. Earlier phase-specific records do not accumulate in the assertions.

Each script emits an `OPERATION:` label to stderr so execution logs identify its action without altering JSON output used by assertions. Cleanup scripts emit labels on both success and failure paths.

### Read-only Pod mounts across three nodes

Run the focused scenario with the same `KUBECONFIG` and `E2E_STORAGE_CLASS` settings:

```sh
mise exec -- chainsaw test --config .chainsaw.yaml e2e/test/rox-shared-file
```

Use `space` access policy mode (`attachRequired: false`). The StorageClass must use `Immediate` binding and the `Delete` reclaim policy. The three nodes need distinct `kubernetes.io/hostname` values and NFS access to the Space. The runner needs permission to manage test namespaces, Pods, and PVCs. It also needs `pods/exec` access. Let Chainsaw create the namespace. Do not use `--namespace` to select an existing namespace.

1. A writer seeds files on one `ReadWriteMany` PVC.
2. Three Pods on separate nodes mount the same PVC with `readOnly: true` on their container mounts. Each Pod reads the files and tries to create, modify, and delete files on separate paths. The permissions allow these operations, but the mount must reject them. The files must stay unchanged.
3. A second writer creates, reads, and deletes a file on one reader's node. That reader repeats its checks while the second writer stays mounted.

Chainsaw tries to delete the readers and the second writer. It then runs a cleanup command in the first writer, even if a Pod deletion fails. The command deletes the test files and checks that the filesystem is empty before PVC deletion. The backend cannot delete a nonempty filesystem.

During a live run, record the filesystem ID from the PV. After PVC deletion, check that the backend no longer lists the filesystem. See [filesystem deletion recovery](./troubleshooting.md#filesystem-still-contains-data-or-directories).

### Online PVC expansion

The `online-expansion` scenario expands a 10 GiB RWX claim to 20 GiB while three consumers stay mounted on distinct nodes. Each consumer runs one bounded write/read loop and verifies the original file. Chainsaw seeds that file, waits for successful I/O before the PVC patch, and records progress immediately after the request. The test waits for the backend root quota, PVC, and PV to report 20 GiB, then waits for each consumer's mounted filesystem to report exactly 21,474,836,480 bytes through `stat -f`. It checks continued I/O, original file contents, and unchanged mount IDs without replacing or remounting consumers. Consumers are stopped only for final cleanup; there is no post-expansion remount phase.

The target is defined once by the `expandedSizeGiB` binding (20 by default). The scenario derives the Kubernetes quantity and byte count from it and reuses them for the PVC patch, quota check, PVC/PV capacity checks, and node-visible filesystem checks.

Each script emits an `OPERATION:` label to stderr so execution logs identify its action without altering JSON output used by assertions. Cleanup scripts emit labels on both success and failure paths.

Pod identity comparisons are sorted by Pod name: API list ordering may change, but Pod UIDs, node assignments, and container IDs must not. Container identity checks prevent a restarted worker from hiding an earlier I/O failure.

Quota verification uses the scenario-local `curl` helper and the repository's pinned `yq` tool. `LINODE_URL` must be the full selected HTTPS API base, including its configured version path, such as `https://api.linode.com/v4beta`; preserve any selected path prefix. The chart stores `linodeURL` and `linodeAPIVersion` separately, so combine those values when setting `LINODE_URL`. The helper appends `/nfs/spaces/{space_id}/filesystems/{filesystem_id}/quotas` unchanged to that base, selects `is_root: true`, and waits for exact `max_capacity_bytes` in bytes. API and parse errors fail immediately; only capacity convergence is polled.

In addition to `KUBECONFIG` and `E2E_STORAGE_CLASS`, export the selected `LINODE_URL` and `LINODE_TOKEN`; the token needs permission to list quotas for the selected Space. `LINODE_CA` is optional for a private CA. The helper supplies the token to curl through stdin configuration, not process arguments, and does not print it. Run the focused scenario with:

```sh
mise exec -- chainsaw test --config .chainsaw.yaml e2e/test/online-expansion
```

The test uses a Chainsaw-owned ephemeral namespace and never changes the StorageClass or Space. A YAML-anchored cleanup operation removes all test files and verifies the filesystem root is empty. The same operation runs on success and from the test-level catch. If the bound claim has no ready cleanup mount, it reapplies the existing cleanup Pod manifest. Cleanup errors propagate; Chainsaw owns namespace and PVC teardown, with no custom finalizer.

### NFS connection count and multipath

`nfs-connections` copies the Space ID or label from `E2E_STORAGE_CLASS` into a temporary `Delete` StorageClass for each serial case. Each case provisions a separate RWX claim and requires three consumers on distinct workers to become Ready with the claim mounted. Both cases request NFSv4.1 over IPv6 with `nconnect=8`. The multipath case also requests `remoteports=dns,pconnect=2`. The test checks mount success only. It does not check effective options, connection counts, endpoint distribution, or cross-node I/O.

Live prerequisites:

- At least three schedulable Linux workers with NFSv4.1/TCP6 clients and a CSI node mount helper that supports the requested options.
- A pre-created Space with a resolvable FQDN mount target that the workers can reach.
- Permission to create temporary StorageClasses, PVCs, and consumer Deployments. The consumers write no data and require no host access.

Run only the connection cases against an explicitly authorized target:

```sh
KUBECONFIG=/path/to/test.kubeconfig E2E_STORAGE_CLASS=<storage-class-name> \
  mise exec -- chainsaw test --config .chainsaw.yaml e2e/test/nfs-connections
```

### Filesystem squash policies

This test uses temporary StorageClasses and RWX PVCs to verify `none`, `root_squash`, and `all_squash`. Use a Space that admits the cluster and a driver configured with `space` access-policy mode. The temporary classes reuse the CSI parameters from `E2E_STORAGE_CLASS` and override only the test tag and squash policy.

The test reads each provisioned filesystem's access policy from the API. Set `KUBECONFIG`, the full `LINODE_URL` including any version path, and a `LINODE_TOKEN` that can read NFS filesystem access policies. `LINODE_CA` is optional for a private CA.

Run the three cases:

```sh
mise exec -- chainsaw test --config .chainsaw.yaml e2e/test/filesystem-squash
```

### StorageClass settings

This test selects the same existing Space by numeric ID and by exact label. Each case checks backend tags, effective NFS mount options, and file I/O.

The test uses the Space from `E2E_STORAGE_CLASS`. Set `LINODE_URL` to the full HTTPS API base. Use a `LINODE_TOKEN` that can read the Space and its filesystems. If the class uses a Space label, the token also needs permission to list Spaces. Set `LINODE_CA` if the API uses a private CA.

```sh
mise exec -- chainsaw test --config .chainsaw.yaml --test-dir e2e/test/storageclass-settings
```

The probe removes its file on exit unless a forced kill or node loss prevents cleanup. The test uses `Delete` for its own StorageClasses and leaves shared resources unchanged.

## 🧷 CSI sanity

[csi-sanity](https://github.com/kubernetes-csi/csi-test) runs against the real driver in `tests/sanity`, with no cluster and no Linode account:

```sh
just sanity
```

That is `go test -race -count=1 -v ./tests/sanity -run '^TestCSISanity$' -timeout 15m`. It is also an ordinary Go test, so `mise run test` and `go test ./...` pick it up, which means CI runs it on every PR as part of `mise run ci`.

How it is wired, in `tests/sanity/sanity_test.go`:

1. Three fakes stand in for everything external: `fake_sanity_linode_client.go` implements the `LinodeClient` interface over in-memory spaces, filesystems, access policies, and snapshots; `fake_sanity_metadata.go` fakes the instance metadata service and the Kubernetes node lookups; `fake_sanity_mounter.go` fakes the mounter so nothing is actually mounted.
2. `driver.NewTestServices` builds the identity, controller, and node servers over those fakes, and the real `NewNonBlockingGRPCServer` serves all three on one Unix socket in a `t.TempDir()`.
3. The test waits for the socket to accept a gRPC connection, then hands the endpoint to `csisanity.Test` with `space-id: "1"` as the volume parameters and a custom `IDGen` that produces `{space}/{filesystem}` handles, since the suite's default identifiers are not valid handles for this driver.

Because the whole thing is in-process and hermetic, a sanity failure is a real protocol-conformance bug rather than an environment problem. Two consequences when you change the driver:

- **Advertising a new capability turns on more sanity tests.** `capabilities.go` is what the suite reads to decide which RPCs to exercise, so adding a capability without implementing it fails here first.
- **A new backend call needs the fake to implement it.** Each fake carries a compile-time interface assertion (`var _ linodeclient.LinodeClient = (*fakeSanityLinodeClient)(nil)` and the equivalents for the metadata and mounter fakes), so adding a method to one of those interfaces without updating the fake breaks the build rather than the test run. What sanity catches is the layer above that: a fake that compiles but returns something the CSI spec does not allow.

## 🤖 What CI runs

| Workflow | Trigger | What it does |
| --- | --- | --- |
| `ci.yml` | Push to `main`, every PR | `mise run ci`: `fmt`, `gen-mock`, `vet`, `lint`, `test`, `build` |
| `helm.yml` | PRs touching `charts/`, `deploy/kubernetes/`, the hack scripts, `justfile`, or `mise.toml`; GitHub release events | Sets chart metadata via `mise run set-chart-version`, lints the chart, verifies Kustomize, and publishes chart packages and the Helm index. |
| `actionlint.yml` | Workflow changes | Lints the workflow files. |
| `image-build-push.yml` | See the workflow | Builds and publishes images. |
| `release.yml` | Tags | Builds the image and attaches release artifacts. |

`mise run ci` locally is the same command CI runs, so a green local run means a green pipeline.

Every workflow runs `step-security/harden-runner`, but policies vary by job. `ci.yml`, the `helm.yml` lint job, and `autoupdate-gh-pages.yml` use `egress-policy: block` with explicit allowlists; the `helm.yml` chart-release job and other workflows use `audit`. For block-mode jobs, downloads from new hosts fail unless added to the allowlist. Check that workflow's `allowed-endpoints` before suspecting the code.

`ci.yml` does **not** run `verify-kustomize`; `helm.yml` does for matching chart-related PRs and published product releases.

## 📚 Related pages

- [Development Setup](./development-setup.md)
- [Contributing](../.github/CONTRIBUTING.md)
