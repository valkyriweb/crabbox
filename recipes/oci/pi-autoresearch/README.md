# Opt-in Pi Autoresearch Linux image

This Linux amd64 recipe packages Pi 1.7.0 with pi-autoresearch 2.0.0 and
exposes an explicit `pi-autoresearch` launcher. Nothing auto-starts. Ordinary
Crabbox images and donors are unchanged. Docker's platform flag is required
on arm64 hosts.

```sh
recipe=recipes/oci/pi-autoresearch
docker build --platform linux/amd64 -t crabbox-pi-autoresearch:2.0.0 "$recipe"
docker run --rm -i --network none --user 10001:10001 \
  crabbox-pi-autoresearch:2.0.0 sh -s < "$recipe/smoke.sh"
```

Use the image on a dedicated host with Docker or configure a separate opted-in
Serve donor. Existing live donors need no change for CrabHelm's separate
per-run appliance path.

From an isolated source checkout, test the synced lease path without a model
request or experiment:

```sh
crabbox run --provider local-container \
  --local-container-image crabbox-pi-autoresearch:2.0.0 -- \
  pi-autoresearch --version
```

On a pre-approved, separate Serve donor use
`CRABBOX_LOCAL_CONTAINER_IMAGE=<published-image@sha256:digest> crabbox serve ...`
with its own existing credentials/configuration. Do not replace a shared
donor's image while it has active leases. In a configured lease with a working
Git repository, run the launcher for Pi with the pinned extension available;
supply the model configuration through the normal scoped mechanism, not image
build arguments or layers.

The **Pi Autoresearch OCI image** workflow exports the exact image after the
offline smoke passes. Download the `crabbox-pi-autoresearch-linux-amd64`
artifact from a verified run on the expected source revision. Then run:

```sh
sha256sum -c checksums.txt
docker load -i image.tar.gz
test "$(docker image inspect --format '{{.Id}}' "$(cat IMAGE-TAG)")" = "$(cat IMAGE-ID)"
```

The artifact includes both runtime versions in its Docker tag and expires
after seven days. It is not pushed to a registry or promoted to a shared donor.

## Keeping Pi current

Dependabot checks this recipe's exact upstream Pi pin daily and opens a
version-and-lockfile PR when it finds a new release. The same offline
registration smoke tests the proposed Pi against the pinned autoresearch
extension. This path is excluded from the repository's general Dependabot
auto-merge job. Review a green update, then merge it to build a fresh
artifact automatically. Promotion to a shared donor is separate; use the
qualified artifact's digest rather than a floating `latest` tag.
