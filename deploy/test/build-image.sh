#!/usr/bin/env bash
# Run on the test host. Build a Git snapshot, or package an existing release binary.
set -euo pipefail
umask 077

repo=$(git -C "$(dirname "$(readlink -f "$0")")" rev-parse --show-toplevel)
runtime=new-api-test-runtime:bookworm-v1
pin=/opt/new-api-test/${runtime#*:}.iid
export DOCKER_BUILDKIT=1

if [[ $# == 1 && $1 == --init-runtime ]]; then
    exec 9>"$pin.lock"
    flock -n 9
    if [[ -e $pin ]] || docker image inspect "$runtime" >/dev/null 2>&1; then
        echo "Runtime already provisioned. Use a new version for upgrades." >&2
        exit 1
    fi
    docker build --target runtime --iidfile "$pin" -t "$runtime" - < "$repo/Dockerfile"
    exit 0
fi

if [[ ! -s $pin ]] || [[ $(docker image inspect -f '{{.Id}}' "$runtime") != "$(<"$pin")" ]]; then
    echo "Missing or changed $runtime. Check $pin before building." >&2
    exit 1
fi
runtime_layers=$(docker image inspect -f '{{join .RootFS.Layers " "}}' "$(<"$pin")")

check=false
if [[ ${1:-} == --check ]]; then
    check=true
    shift
fi
if (( $# != 0 && $# != 2 )); then
    echo "Usage: $0 --init-runtime | [--check] [COMMIT BINARY]" >&2
    exit 2
fi

revision=$(git -C "$repo" rev-parse --verify --end-of-options "${1:-HEAD}^{commit}")
version=${revision:0:9}
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
context=$work/image
mkdir "$context"
git -C "$repo" archive "$revision" LICENSE NOTICE THIRD-PARTY-LICENSES.md | tar -x -C "$context"
if (( $# == 2 )); then
    install -m 755 "$2" "$context/new-api"
else
    mkdir "$work/src"
    git -C "$repo" archive "$revision" | tar -x -C "$work/src"
    cd "$work/src"
    ln -s "$repo/web/node_modules" web/node_modules
    (
        cd web
        BUILD_LOW_MEMORY=true RAYON_NUM_THREADS=3 NODE_OPTIONS=--max-old-space-size=4200 \
            DISABLE_ESLINT_PLUGIN=true VITE_REACT_APP_VERSION="$version" ./node_modules/.bin/rsbuild build
    )
    test -s web/dist/index.html
    goversion=$(awk '$1 == "go" {print $2}' go.mod)
    go=/root/go/pkg/mod/golang.org/toolchain@v0.0.1-go${goversion}.linux-amd64/bin/go
    GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GOMAXPROCS=4 GOPROXY=off \
        "$go" build -p 2 -ldflags "-s -w -X github.com/QuantumNous/new-api/common.Version=$version" \
        -o "$context/new-api" .
fi

docker build --pull=false --network=none --iidfile "$work/image.iid" \
    --label "org.opencontainers.image.revision=$revision" -f - "$context" <<EOF
FROM $runtime
WORKDIR /data
COPY LICENSE NOTICE THIRD-PARTY-LICENSES.md /licenses/
COPY new-api /new-api
EXPOSE 3000
ENTRYPOINT ["/new-api"]
EOF

image=$(<"$work/image.iid")
if [[ $(docker image inspect -f '{{join .RootFS.Layers " "}}' "$image") != "$runtime_layers "* ]]; then
    echo "Built image does not use the pinned runtime layers" >&2
    exit 1
fi
if [[ $(docker run --rm --network=none "$image" --version) != "$version" ]]; then
    echo "Binary does not match $revision" >&2
    exit 1
fi
if [[ $check == true ]]; then
    echo "Verified $image for $revision"
else
    docker tag "$image" "new-api-test:$version"
    echo "Built new-api-test:$version ($image)"
fi
