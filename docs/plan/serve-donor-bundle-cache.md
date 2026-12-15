# Serve donor-local setup bundle cache

Status: design for review. No runtime behavior, donor configuration, or lease policy changes in this draft.

## Decision

Serve can skip the network transfer of a large setup archive when the assigned donor already has the exact bytes. The donor reads one operator-seeded object and stages a private copy inside the assigned guest. The setup client verifies the copy before using it. On a cache miss, the client sends the original archive through the existing lease-scoped relay and uses the same verifier. Cache support is opt-in; requests without a descriptor behave as they do today.

Do not mount the cache in the guest. [Serve isolation](../providers/serve.md) excludes arbitrary host bind mounts, and its named package cache volumes are writable. A private copy preserves that boundary. The copy costs local I/O but does not require a registry, a new service, or a new network endpoint. Do not reuse a prepared image as a bundle cache: it would tie every bundle update to an image rebuild and make it harder to distinguish a cache miss from an image mismatch.

## Ownership and interfaces

| Owner | Contract |
| --- | --- |
| Setup client | Supplies the trusted archive descriptor (SHA-256 of the exact compressed bytes and their byte length). It verifies the staged bytes against its original descriptor, and owns extraction and the existing relay fallback. An authenticated donor report is not an integrity check. |
| [Serve coordinator](../../worker/src/serve.ts) | Carries the optional descriptor on the authenticated create/assignment path. It binds the descriptor to the existing lease owner, organization, lease ID, and assigned machine. Include it in create-retry identity; a changed digest or size is not the same request. Old agents and unsupported runtimes are misses. Scheduling does not change. |
| [Serve agent](../../internal/providers/serve/agent.go) | Reads a descriptor only from its active assignment. Matches it against a local operator allowlist and the exact container ID and ownership labels. It owns cache lookup and reports a bounded hit/miss reason. It does not download or populate the cache. |
| [Served container runtime](../../internal/providers/localcontainer/served.go) | Copies a stream into a fixed, private setup location in that container. It accepts no caller-supplied host path, guest path, shell text, or URL. It returns only staging status. |

Start with operator-managed Linux Serve donors using a local container daemon. Exclude remote daemons and unsupported runtimes until they can prove equivalent isolation. Use only archives suitable for every lease owner admitted by that donor's cache policy. An operator allowlist must bind an approved owner scope to a digest; knowing a digest is not authorization. If the assignment does not carry authenticated owner scope, do not enable caching until that binding exists. Do not put enrollment secrets or tenant-specific data in the cache.

## Handoff

1. The operator seeds a regular file under a dedicated, operator-owned directory outside writable package caches. The object name is the canonical 64-character lowercase hex digest. Seed a temporary file, verify SHA-256 and size, set read-only permissions, then publish atomically. The Serve agent needs read access only. No guest sees the directory. Rotate by installing the new digest, not replacing the bytes under an existing digest.
2. The agent checks the optional descriptor and existing assignment fence before staging. It opens relative to the trusted cache directory, refuses symlinks and non-regular files, and does not reopen the object by name. Require exact size, limit bytes read to the declared size plus one, and hash the bytes as they stream. Treat missing, inaccessible, mismatched, or unsupported objects as misses. Do not emit a cache inventory or log host paths.
3. The runtime writes to an exclusive temporary file in a root-owned setup directory inaccessible to the workload user during staging. Verify the current assignment and exact container again before publication. Publish by atomic rename only after the stream is complete and the digest matches. Expose a read-only file to the setup user. The guest sees only its private copy; even a guest with elevated privileges cannot modify the donor's source. On cancel, failure, owner change, or release, remove the private partial file or let the existing container teardown remove it. Never remove or repair the donor object from a lease operation.
4. Through its existing authenticated SSH target, the setup client checks the staged file's owner, mode, type, byte count and full SHA-256 inside the guest. Verify and consume the same opened file, not a re-resolved path. On missing or invalid bytes, stage through the existing relay into a separate private temporary file and check the same descriptor. If relay verification fails, fail setup without extraction. Do not use the cache path to bypass lease admission, gateway pairing, or guest network policy.

Keep the cache attempt inside the existing setup deadline. A miss must not become a provisioning failure by itself. Log only the route, stage durations, byte counts, and bounded miss reasons. The existing authenticated route determines access; a cache hit is a performance hint, not proof of successful installation.

## Required tests

These are acceptance tests for the implementation, not tests run by this design draft. Use synthetic archives and a fake runtime for unit tests. The container integration test can use the existing local served-Docker fixture, without a coordinator, donor, or Crabbox lease.

| Test | Expected result |
| --- | --- |
| Descriptor absent, malformed, oversized, or changed on create retry | Absent preserves old behavior. Invalid input or a different retry descriptor is rejected. A compatible client with an old agent still uses the relay. |
| Valid cache hit | Only the selected digest is opened; the correct size and SHA-256 reach the assigned container. The guest verifies and consumes the file; relay bundle bytes are zero. |
| Cache missing, bad size, bad hash, symlink, non-regular file, or publication race | No cache bytes are made available as verified. The cold path transfers and verifies the original archive. A replacement cannot change the file being read. |
| Mismatched owner or organization, wrong container labels, stale assignment, or expired lease | No staged bytes publish for that assignment. Another guest cannot see the copy or enumerate cache objects. |
| Interrupted staging, concurrent assignments, and release | Partial files are never published; two allowed guests get independent copies; cleanup cannot delete the cache object or another guest's data. |
| Attempt to write from the workload user | The runtime denies changes to the read-only handoff; guest changes cannot modify the donor object. |
| Tampered guest file or invalid relay bytes | The common verifier rejects the file before extraction. Only a valid fallback can complete setup. |

## Measure setup time before rollout

Use the same 356,262,437-byte synthetic or approved fixture, image, donor class and installer for both paths. First compare an explicitly empty cache against a present cache on an isolated local container fixture. That isolates staging and verification costs; it cannot prove relay performance. Under separate approval, alternate verified cold relay and verified hot donor runs against the same controlled donor and network. Record cache route and relay payload bytes so an accidental fallback cannot count as a hit. Record OS page-cache conditions, trial count, failures, median and spread; report tail percentiles only if sample size supports them.

Measure the interval from setup start to successful install, and split it into assignment/readiness, staging or relay transfer, guest verification, and extraction. Pairing and first reply are separate measurements, not evidence of transfer speed. Expect the hot path to remove approximately 356 MB of relay payload but still pay local copy and hash costs. As an illustrative calculation only, a measured 10 MB/s relay would take about 36 seconds for the payload, while a measured 100 MB/s local staging stream would take about 3.6 seconds before guest verification. Neither rate is measured or a release gate. Compare observed totals and confirm that misses still complete through the unchanged relay route.

Disable the opt-in to return to relay-only behavior. The draft does not authorize any donor, relay configuration, lease, or production change.
