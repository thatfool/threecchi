# Shared configuration and helpers for the container-based client tests.
# Sourced by up.sh, down.sh, aws.sh, run.sh. No side effects on source.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$ROOT/.tmp"
WORK="$TMP/work"     # bind-mounted into client containers as /work, shared fixtures

# Fixed identifiers. Virtual-hosted addressing needs a real DNS name per
# bucket (no wildcard DNS), so buckets are a closed set, each given a
# <bucket>.<HOSTNAME> network alias on the server container.
NET="threecchi-clienttest"
IMG="threecchi:clienttest"
SERVER="threecchi-server"
VOL="threecchi-clienttest-data"
HOSTNAME_CFG="s3.local"
BUCKETS=(testbucket copytarget)

# Test credentials, provisioned with full scope into the server's database.
AKID="threecchitestkeyid"
SECRET="threecchitestsecretkey0123456789"

# server endpoint on the test network, shared by every client suite
ENDPOINT="http://$HOSTNAME_CFG:9000"
# minimal image for the client-agnostic readiness probe
CURL_IMG="docker.io/curlimages/curl:latest"

log()  { printf '\033[36m=== %s\033[0m\n' "$*" >&2; }
ok()   { printf '\033[32mok  %s\033[0m\n' "$*" >&2; }
die()  { printf '\033[31mFAIL %s\033[0m\n' "$*" >&2; exit 1; }

assert_contains() { # haystack needle msg
	case "$1" in
		*"$2"*) ok "$3" ;;
		*) printf '%s\n' "$1" >&2; die "$3 (missing: $2)" ;;
	esac
}

assert_eq() { # actual expected msg
	[ "$1" = "$2" ] && ok "$3" || die "$3 (got '$1' want '$2')"
}

# preflight aborts early with a useful hint if podman is not reachable
preflight() {
	command -v podman >/dev/null || die "podman not found"
	# podman info can fail on macOS if the VM is not running
	podman info >/dev/null 2>&1 || die "podman not ready (try: podman machine start)"
}

server_aliases() {
	local a=(--network-alias "$HOSTNAME_CFG")
	for b in "${BUCKETS[@]}"; do a+=(--network-alias "$b.$HOSTNAME_CFG"); done
	printf '%s\n' "${a[@]}"
}

bring_up() {
	preflight
	log "building image $IMG"
	podman build -q -t "$IMG" "$ROOT/.." >/dev/null

	podman network exists "$NET" || podman network create "$NET" >/dev/null
	podman volume exists "$VOL" || podman volume create "$VOL" >/dev/null

	log "provisioning hostname and api key"
	podman run --rm -v "$VOL":/data "$IMG" config set hostname "$HOSTNAME_CFG" >/dev/null
	# tolerate a key left over from a previous run
	podman run --rm -v "$VOL":/data "$IMG" key add \
		-id "$AKID" -secret "$SECRET" -read '.*' -write '.*' >/dev/null 2>&1 || true

	mkdir -p "$WORK"

	log "starting server container"
	podman rm -f "$SERVER" >/dev/null 2>&1 || true
	mapfile -t aliases < <(server_aliases)
	podman run -d --name "$SERVER" --network "$NET" "${aliases[@]}" \
		-v "$VOL":/data "$IMG" -listen :9000 >/dev/null

	# client-agnostic readiness probe: any HTTP status (the 403 from this
	# unauthenticated probe included) means the server is accepting requests
	log "waiting for server"
	for _ in $(seq 1 30); do
		code="$(podman run --rm --network "$NET" "$CURL_IMG" \
			-s -o /dev/null -w '%{http_code}' "$ENDPOINT/" 2>/dev/null || true)"
		if [ -n "$code" ] && [ "$code" != "000" ]; then ok "server up (HTTP $code)"; return; fi
		sleep 1
	done
	podman logs "$SERVER" >&2 || true
	die "server did not become ready"
}

tear_down() {
	log "tearing down"
	podman rm -f "$SERVER" >/dev/null 2>&1 || true
	podman volume rm "$VOL" >/dev/null 2>&1 || true
	podman network rm "$NET" >/dev/null 2>&1 || true
}
