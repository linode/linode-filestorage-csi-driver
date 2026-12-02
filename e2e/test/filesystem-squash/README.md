# Test: `filesystem-squash`

Verify the backend squash policy and NFS write and chown behavior for none, root_squash, and all_squash.

## Bindings

| # | Name | Value |
|:-:|---|---|
| 1 | `sourceStorageClass` | "(env('E2E_STORAGE_CLASS'))" |
| 2 | `expectedPolicy` | "({squash_policy: $requestedPolicy, enabled: `true`})" |
| 3 | `firstNonRootOwner` | "12345:23456" |
| 4 | `secondNonRootOwner` | "12346:23457" |

## Steps

| # | Name | Bindings | Try | Catch | Finally | Cleanup |
|:-:|---|:-:|:-:|:-:|:-:|:-:|
| 1 | [provision the filesystem and verify its policy](#step-provision the filesystem and verify its policy) | 3 | 5 | 1 | 0 | 0 |
| 2 | [verify data-plane identity and scrub the fixtures](#step-verify data-plane identity and scrub the fixtures) | 0 | 2 | 2 | 0 | 0 |

### Step: `provision the filesystem and verify its policy`

*No description*

#### Bindings

| # | Name | Value |
|:-:|---|---|
| 1 | `sourceClass` | "(x_k8s_get($client, 'storage.k8s.io/v1', 'StorageClass', '', $sourceStorageClass))" |
| 2 | `storageClass` | "(join('-', ['chainsaw-squash', $namespace]))" |
| 3 | `classParameters` | "(merge($sourceClass.parameters, {\"linodenfs.csi.linode.com/tags\": $namespace, \"linodenfs.csi.linode.com/filesystem-root-squash\": $requestedPolicy}))" |

#### Try

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `script` | 0 | 0 | Validate the API target. |
| 2 | `create` | 0 | 0 | *No description* |
| 3 | `create` | 0 | 0 | *No description* |
| 4 | `wait` | 0 | 0 | *No description* |
| 5 | `script` | 2 | 0 | Check the claim's active inherited policy and empty Linode ACL. |

#### Catch

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `describe` | 0 | 0 | *No description* |

### Step: `verify data-plane identity and scrub the fixtures`

Check root chown and file ownership from root and fixed non-root writers, then scrub the fixtures before PVC teardown.

#### Try

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `create` | 0 | 0 | *No description* |
| 2 | `wait` | 0 | 0 | Require successful write, chown, ownership checks, and fixture cleanup. |

#### Catch

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `describe` | 0 | 0 | *No description* |
| 2 | `pod logs` | 0 | 0 | *No description* |

---

