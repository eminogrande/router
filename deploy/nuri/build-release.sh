#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

fail() { printf 'build-release: %s\n' "$*" >&2; exit 1; }

sha=${1:-}
[[ $# == 1 && $sha =~ ^[0-9a-f]{40}$ ]] || fail 'expected one full lowercase commit SHA'
[[ $sha == "$(git rev-parse HEAD)" ]] || fail 'SHA does not match HEAD'
python3 scripts/scan_secrets.py --head

image="nuri-router-release:$sha"
archive="router-linux-amd64-$sha.tar.gz"
# The stack files the image carries at /stack, in repository layout, so the host
# updater never reads them from a checkout. The same list is the fingerprint.
paths=(db/init db/migrations db/pubsub config/nuri-models.yaml deploy/nuri/docker-compose.prod.yml
  sidecars/nuri-scorer sidecars/nuri-embedder)
# Every stack path except the model pool. Equal core fingerprints prove a pool-only
# release so the host updater can apply it without --accept-stack.
core_paths=(db/init db/migrations db/pubsub deploy/nuri/docker-compose.prod.yml
  sidecars/nuri-scorer sidecars/nuri-embedder)
[[ " ${paths[*]} " == *" config/nuri-models.yaml "* ]] || fail 'model pool path missing from stack paths'
[[ ${#core_paths[@]} -eq $(( ${#paths[@]} - 1 )) ]] || fail 'core stack paths must be every stack path except the model pool'
for path in "${core_paths[@]}"; do
  [[ " ${paths[*]} " == *" $path "* ]] || fail 'core stack paths must be every stack path except the model pool'
done
stack=$(git ls-tree HEAD "${paths[@]}" | sha256sum | cut -d ' ' -f1)
core=$(git ls-tree HEAD "${core_paths[@]}" | sha256sum | cut -d ' ' -f1)

# Send only the Dockerfile's committed inputs, never the runner's checkout.
git archive HEAD -- Dockerfile .dockerignore go.mod go.sum cmd internal frontend "${paths[@]}" \
  ':(exclude)**/.env*' |
  docker build --load --platform linux/amd64 --target build-release-stage \
    --build-arg "ROUTER_SHA=$sha" --label "org.opencontainers.image.revision=$sha" \
    --label "io.nuri.router.stack=$stack" --label "io.nuri.router.stack.core=$core" \
    --tag "$image" -

identity='{{.Os}}/{{.Architecture}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "io.nuri.router.stack"}} {{index .Config.Labels "io.nuri.router.stack.core"}}'
actual=$(docker image inspect --format "$identity" "$image")
[[ $actual == "linux/amd64 $sha $stack $core" ]] || fail 'image platform or labels do not match'

tmp=$(mktemp -d .router-release.XXXXXXXX)
cleanup() {
  if [[ -s $tmp/cid ]]; then docker rm -f "$(<"$tmp/cid")" >/dev/null || true; fi
  rm -rf "$tmp"
}
trap cleanup EXIT

# Reuse the stopped preflight container to inspect the distroless image.
status=0
docker run --pull=never --network none --cidfile "$tmp/cid" --entrypoint /sponsor-preflight \
  "$image" >"$tmp/preflight.log" 2>&1 || status=$?
[[ $status == 2 ]] || fail "expected sponsor-preflight exit 2, got $status"
grep -Fxq 'sponsor-preflight: invalid or incomplete configuration' "$tmp/preflight.log" || fail 'unexpected preflight error'
# With an existing sponsor but no approved gateway, only free chat must be paused.
paused=$(docker run --rm --pull=never --network none --entrypoint /sponsor-preflight \
  -e DATABASE_URL=postgres://invalid.invalid/test -e ROUTER_FREE_CHAT_KEY=rk_synthetic_sponsor \
  -e ROUTER_INTERNAL_ROUTER_KEY=rk_synthetic_paid "$image" --allow-paused)
[[ $paused == '{"ready":false,"paused":true}' ]] || fail 'image did not confirm paused free chat'
cid=$(<"$tmp/cid")
docker cp "$cid:/server" "$tmp/server"
grep -aFq "$sha" "$tmp/server" || fail 'server revision does not match'
docker cp "$cid:/stack" "$tmp/stack"
mkdir "$tmp/expected"
git archive HEAD -- "${paths[@]}" | tar -x -C "$tmp/expected"
diff -r "$tmp/expected" "$tmp/stack" >&2 || fail 'image stack files differ from the release commit'
# The host updater refuses stack files that are group- or other-writable, so the
# image must not carry them that way.
writable=$(find "$tmp/stack" \( -perm -g+w -o -perm -o+w \) -print)
[[ -z $writable ]] || fail "stack files are group- or other-writable: $writable"
docker cp "$cid:/assets/ui/index.html" "$tmp/index.html"
[[ -s $tmp/index.html ]] || fail 'empty UI index'

docker save "$image" | gzip -n >"$tmp/$archive"
mv "$tmp/$archive" "$archive"
