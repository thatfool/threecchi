#!/usr/bin/env bash
# Build and push a multi-arch threecchi container image.
#
# Overridable via the environment:
#   REGISTRY   registry host           (default codeberg.org)
#   REPO       owner/name              (default snokatt/threecchi)
#   PLATFORMS  comma-separated targets (default linux/amd64,linux/arm64)
#   VERSION    image version tag       (default: the Version const)
#   PUSH       set to 0 to build only, skipping the push
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

REGISTRY="${REGISTRY:-codeberg.org}"
REPO="${REPO:-snokatt/threecchi}"
PLATFORMS="${PLATFORMS:-linux/amd64,linux/arm64}"
PUSH="${PUSH:-0}"

# the Version const is the single source of truth for the tag
VERSION="${VERSION:-$(sed -n 's/.*Version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' \
	"$ROOT/internal/version/version.go")}"
[ -n "$VERSION" ] || { echo "could not read Version from internal/version/version.go" >&2; exit 1; }

IMAGE="$REGISTRY/$REPO"
TAG_VERSION="$IMAGE:$VERSION"
TAG_LATEST="$IMAGE:latest"

# fail before the long build if a push is wanted but we are not logged in
if [ "$PUSH" = 1 ] && ! podman login --get-login "$REGISTRY" >/dev/null 2>&1; then
	echo "not logged in to $REGISTRY; run: podman login $REGISTRY" >&2
	exit 1
fi

echo ">> building $TAG_VERSION for $PLATFORMS"
podman manifest rm "$TAG_VERSION" 2>/dev/null || true   # idempotent re-run
podman build --platform "$PLATFORMS" --manifest "$TAG_VERSION" "$ROOT"

if [ "$PUSH" != 1 ]; then
	echo ">> built $TAG_VERSION (PUSH=0, not pushing)"
	exit 0
fi

echo ">> pushing $TAG_VERSION and $TAG_LATEST"
podman manifest push --all "$TAG_VERSION" "docker://$TAG_VERSION"
podman manifest push --all "$TAG_VERSION" "docker://$TAG_LATEST"
echo ">> done"
