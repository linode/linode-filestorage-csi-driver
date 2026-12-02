# Test: `rox-shared-file`

Verify read-only Pod mounts alongside a writable mount of the same RWX filesystem.

## Bindings

| # | Name | Value |
|:-:|---|---|
| 1 | `storageClass` | "(env('E2E_STORAGE_CLASS'))" |

## Steps

| # | Name | Bindings | Try | Catch | Finally | Cleanup |
|:-:|---|:-:|:-:|:-:|:-:|:-:|
| 1 | [provision one owned writable filesystem](#step-provision one owned writable filesystem) | 0 | 6 | 0 | 0 | 0 |
| 2 | [seed the shared fixture](#step-seed the shared fixture) | 0 | 2 | 4 | 0 | 0 |
| 3 | [verify read-only mounts and a colocated writer](#step-verify read-only mounts and a colocated writer) | 0 | 10 | 4 | 0 | 2 |

### Step: `provision one owned writable filesystem`

Check the existing class and confirm the single RWX claim owns its dynamically provisioned PV.

#### Try

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `assert` | 0 | 0 | *No description* |
| 2 | `assert` | 0 | 0 | *No description* |
| 3 | `create` | 0 | 1 | *No description* |
| 4 | `wait` | 0 | 0 | *No description* |
| 5 | `assert` | 1 | 0 | *No description* |
| 6 | `create` | 0 | 0 | *No description* |

### Step: `seed the shared fixture`

Seed the filesystem through the writable mount and keep it mounted until consumer cleanup.

#### Try

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `create` | 0 | 0 | *No description* |
| 2 | `wait` | 0 | 0 | *No description* |

#### Catch

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `describe` | 0 | 0 | *No description* |
| 2 | `pod logs` | 0 | 0 | *No description* |
| 3 | `delete` | 0 | 0 | *No description* |
| 4 | `wait` | 0 | 0 | *No description* |

### Step: `verify read-only mounts and a colocated writer`

Verify three read-only mounts, exercise a writable mount on one reader node, then recheck that reader while both mounts are active.

#### Try

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `create` | 1 | 0 | *No description* |
| 2 | `create` | 1 | 0 | *No description* |
| 3 | `create` | 1 | 0 | *No description* |
| 4 | `wait` | 0 | 0 | *No description* |
| 5 | `wait` | 0 | 0 | *No description* |
| 6 | `wait` | 0 | 0 | *No description* |
| 7 | `create` | 1 | 0 | *No description* |
| 8 | `wait` | 0 | 0 | *No description* |
| 9 | `command` | 0 | 0 | *No description* |
| 10 | `assert` | 0 | 0 | *No description* |

#### Catch

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `describe` | 0 | 0 | *No description* |
| 2 | `pod logs` | 0 | 0 | *No description* |
| 3 | `describe` | 0 | 0 | *No description* |
| 4 | `pod logs` | 0 | 0 | *No description* |

#### Cleanup

| # | Operation | Bindings | Outputs | Description |
|:-:|---|:-:|:-:|---|
| 1 | `delete` | 0 | 0 | *No description* |
| 2 | `wait` | 0 | 0 | *No description* |

---

