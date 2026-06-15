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
# Every addressable bucket needs a DNS alias (no wildcard DNS). "nobucket" is
# aliased but never created, so it is reachable and returns NoSuchBucket —
# the only way to test that response under virtual-hosted addressing.
BUCKETS=(testbucket copytarget nobucket)

# Test credentials, provisioned with full scope into the server's database.
AKID="threecchitestkeyid"
SECRET="threecchitestsecretkey0123456789"

# server endpoint on the test network, shared by every client suite
ENDPOINT="http://$HOSTNAME_CFG:9000"
# minimal image for the client-agnostic readiness probe
CURL_IMG="docker.io/curlimages/curl:latest"
# alpine for small chores in the data volume (creating a bucket dir, staging a
# lock file); arch-native, no emulation
ALPINE_IMG="docker.io/library/alpine:3"

# Result counters. Assertions are soft: a failure is shown and counted but
# the run continues, so one pass reports every failure. die() stays fatal and
# is reserved for infrastructure that makes further testing pointless.
PASS=0 FAIL=0 DIVERGE=0 XFAIL=0 XPASS=0

log()  { printf '\033[36m=== %s\033[0m\n' "$*" >&2; }
ok()   { PASS=$((PASS + 1)); printf '\033[32mok    %s\033[0m\n' "$*" >&2; }
fail() { FAIL=$((FAIL + 1)); printf '\033[31mFAIL  %s\033[0m\n' "$*" >&2; }
die()  { printf '\033[31mFATAL %s\033[0m\n' "$*" >&2; exit 1; }

# diverge records behavior we ship that intentionally differs from S3 — by
# design, not a bug. Loud magenta marker, counted on its own, never fails the
# run. The point is visibility: if the plan revisits a divergence, these lines
# are the inventory, never buried under a green ok.
diverge() { DIVERGE=$((DIVERGE + 1)); printf '\033[1;35mDIVERGE %s\033[0m\n' "$*" >&2; }

# helpers return 0 so a failure never trips `set -e`; the tally carries the result
assert_contains() { # haystack needle msg
	case "$1" in
		*"$2"*) ok "$3" ;;
		*) fail "$3 (missing: $2)"; printf '  in: %s\n' "$1" >&2 ;;
	esac
}

assert_eq() { # actual expected msg
	if [ "$1" = "$2" ]; then ok "$3"; else fail "$3 (got '$1' want '$2')"; fi
}

# xfail is for a divergence we consider a gap to fix (unlike diverge, which we
# defend): it asserts the S3 behavior, so a failure is the expected XFAIL and
# an unexpected pass (XPASS) flags that the gap was closed and the xfail can go.
xfail_contains() { # haystack needle msg
	case "$1" in
		*"$2"*) XPASS=$((XPASS + 1)); printf '\033[33mXPASS %s (now passes — retire the xfail?)\033[0m\n' "$3" >&2 ;;
		*) XFAIL=$((XFAIL + 1)); printf '\033[33mXFAIL %s (known divergence)\033[0m\n' "$3" >&2 ;;
	esac
}

xfail_eq() { # actual expected msg
	case "$1" in
		"$2") XPASS=$((XPASS + 1)); printf '\033[33mXPASS %s (now passes — retire the xfail?)\033[0m\n' "$3" >&2 ;;
		*) XFAIL=$((XFAIL + 1)); printf '\033[33mXFAIL %s (known divergence)\033[0m\n' "$3" >&2 ;;
	esac
}


# summary prints the tally and returns nonzero only on unexpected (hard)
# failures; known divergences never fail the run.
summary() {
	printf '\033[36m=== %d passed, %d failed, %d by-design divergence, %d xfail ===\033[0m\n' \
		"$PASS" "$FAIL" "$DIVERGE" "$XFAIL" >&2
	[ "$DIVERGE" -gt 0 ] && printf '\033[1;35m%d intentional divergence(s)\033[0m\n' "$DIVERGE" >&2
	[ "$XPASS" -gt 0 ] && printf '\033[33m%d xfail(s) unexpectedly passed — retire them\033[0m\n' "$XPASS" >&2
	[ "$FAIL" -eq 0 ]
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

# provision_key adds an api key (id secret read write) to the server database.
# Tolerates a key left from a previous run. The server reads keys fresh per
# request, so this works before or after the server starts.
provision_key() {
	podman run --rm -v "$VOL":/data "$IMG" key add \
		-id "$1" -secret "$2" -read "$3" -write "$4" >/dev/null 2>&1 || true
}

# platform_flag echoes "--platform linux/<arch>" for an already-pulled image,
# so reusing a cached cross-arch image (e.g. alpine, pulled amd64 by the tofu
# wrapper build) does not trip podman's platform-mismatch warning. Empty when
# the image is not pulled yet, letting podman pick the host-native arch.
platform_flag() {
	local arch
	arch=$(podman image inspect "$1" --format '{{.Architecture}}' 2>/dev/null) || return 0
	[ -n "$arch" ] && printf -- '--platform linux/%s' "$arch"
}

# make_bucket creates a bucket the way CreateBucket does — as a directory in
# the data volume — for clients (e.g. opentofu's backend) that require the
# state bucket to already exist before they will talk to it.
make_bucket() {
	podman run $(platform_flag "$ALPINE_IMG") --pull=never --rm -v "$VOL":/data "$ALPINE_IMG" mkdir -p "/data/$1"
}

# sha256 prints the hex SHA-256 of a file, for byte-for-byte round-trip checks.
# Host-side: shasum exists on macOS and most Linux; sha256sum is the fallback.
sha256() {
	if command -v shasum >/dev/null; then
		shasum -a 256 "$1" | cut -d' ' -f1
	else
		sha256sum "$1" | cut -d' ' -f1
	fi
}

# curl_code / curl_body issue a raw HTTP GET from a container on the test
# network — used to follow presigned URLs and probe status codes directly.
curl_code() { podman run --rm --network "$NET" "$CURL_IMG" -s -o /dev/null -w '%{http_code}' "$1"; }
curl_body() { podman run --rm --network "$NET" "$CURL_IMG" -s "$1"; }

bring_up() {
	preflight
	log "building image $IMG"
	podman build -q -t "$IMG" "$ROOT/.." >/dev/null

	podman network exists "$NET" || podman network create "$NET" >/dev/null
	podman volume exists "$VOL" || podman volume create "$VOL" >/dev/null

	log "provisioning hostname and api key"
	podman run --rm -v "$VOL":/data "$IMG" config set hostname "$HOSTNAME_CFG" >/dev/null
	provision_key "$AKID" "$SECRET" '.*' '.*'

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
