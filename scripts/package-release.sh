#!/usr/bin/env bash
set -euo pipefail

tag=${1:?usage: package-release.sh <tag> <output-directory>}
dist=${2:?usage: package-release.sh <tag> <output-directory>}
if [[ ! $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$ ]]; then
    printf 'Invalid release tag: %s\n' "$tag" >&2
    exit 1
fi

mkdir -p "$dist"
stage=$(mktemp -d)
trap 'rm -f -- "$stage/git-recast" "$stage/README.md" "$stage/LICENSE" "$stage/git-recast.bash" "$stage/git-recast.zsh"; rmdir -- "$stage"' EXIT

cp README.md LICENSE completions/git-recast.{bash,zsh} "$stage/"
archives=()
for os in linux darwin; do
    for arch in amd64 arm64; do
        CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -o "$stage/git-recast" .
        archive="git-recast_${tag}_${os}_${arch}.tar.gz"
        tar -czf "$dist/$archive" -C "$stage" git-recast README.md LICENSE git-recast.bash git-recast.zsh
        archives+=("$archive")
    done
done

(cd "$dist" && sha256sum "${archives[@]}" > SHA256SUMS)
