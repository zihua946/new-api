#!/usr/bin/env bash
# Package a precompiled Linux binary once for both canary and main.
set -euo pipefail
umask 077

if [[ $# != 3 || ! $1 =~ ^[a-fA-F0-9]{7,40}$ ]]; then
    echo "Usage: $0 COMMIT BINARY IMAGE_TAG" >&2
    exit 2
fi

dir=$(dirname "$(readlink -f "$0")")
repo=$(git -C "$dir" rev-parse --show-toplevel)
revision=$(git -C "$repo" rev-parse --verify "$1^{commit}")
version=${revision:0:9}
tag=$3
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# A release directory can also contain private configuration and backups.
mkdir "$work/image"
git -C "$repo" -c tar.umask=0022 archive "$revision" LICENSE NOTICE THIRD-PARTY-LICENSES.md |
    tar -xp -C "$work/image"
install -m 0755 -- "$2" "$work/image/new-api"
digest=$(sha256sum "$work/image/new-api")

# Read the Dockerfile from stdin so the source build's allowlist is not used.
DOCKER_BUILDKIT=1 docker build --pull=false --target release --iidfile "$work/image-id" \
    --label "org.opencontainers.image.revision=$revision" \
    --label "org.opencontainers.image.version=$version" \
    --label "com.knowyet.build.binary-sha256=${digest%% *}" \
    -f - "$work/image" < "$dir/Dockerfile.cached"

image=$(<"$work/image-id")
actual=$(docker run --rm --network=none "$image" --version)
if [[ $actual != "$version" ]]; then
    echo "Expected binary version $version, got $actual" >&2
    exit 1
fi
docker tag "$image" "$tag"
echo "$image"
