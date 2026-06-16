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

# Several servers run side by side, each on its own data volume and hostname,
# so a suite can target the scenario it needs. The default server (HTTP,
# region-agnostic) runs the bulk of the suites; the others are focused.
DEFAULT_HOST="s3.local"
ENFORCED_HOST="enforced.local"   # rejects a mismatched SigV4 scope region
TLS_HOST="tls.local"             # serves HTTPS with a self-signed CA
ENFORCED_REGION="us-east-1"      # the region the enforcing server requires

# The default server keeps the historical names so the existing suites and
# helpers (which reference $SERVER/$VOL/$HOSTNAME_CFG) need no changes.
SERVER="threecchi-default"
VOL="threecchi-clienttest-default"
HOSTNAME_CFG="$DEFAULT_HOST"

# Canonical set of servers bring_up starts. tear_down derives each container
# (threecchi-<name>) and volume (threecchi-clienttest-<name>) from this, so a
# standalone down.sh removes every server even without run.sh's state.
SERVERS=(default enforced tls)

# Every addressable bucket needs a DNS alias (no wildcard DNS). "nobucket" is
# aliased but never created, so it is reachable and returns NoSuchBucket —
# the only way to test that response under virtual-hosted addressing.
BUCKETS=(testbucket copytarget nobucket)

# Test credentials, provisioned with full scope into the server's database.
AKID="threecchitestkeyid"
SECRET="threecchitestsecretkey0123456789"

# server endpoints on the test network. ENDPOINT is the default server every
# existing suite targets; the scenario suites use the others.
ENDPOINT="http://$DEFAULT_HOST:9000"
ENFORCED_ENDPOINT="http://$ENFORCED_HOST:9000"
TLS_ENDPOINT="https://$TLS_HOST:9000"
# CA certificate extracted from the TLS server, mounted into clients so they
# trust its self-signed leaf instead of skipping verification.
CA_CERT="$TMP/ca.crt"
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

# server_aliases <host> echoes the --network-alias flags for a server: the host
# itself plus a <bucket>.<host> alias for every bucket (virtual-hosted style).
server_aliases() {
	local host="$1"
	local a=(--network-alias "$host")
	for b in "${BUCKETS[@]}"; do a+=(--network-alias "$b.$host"); done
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

# start_server <name> <host> <region|-> [extra server args...]
# Brings up one threecchi server on its own data volume and hostname, with
# network aliases for the host and every bucket. region "-" leaves it
# region-agnostic; a value is enforced. Extra args go to the binary (e.g.
# -tls). <name> must be in SERVERS so tear_down removes it.
start_server() {
	local name="$1" host="$2" region="$3"; shift 3
	local cname="threecchi-$name" vol="threecchi-clienttest-$name"
	podman rm -f "$cname" >/dev/null 2>&1 || true
	podman volume exists "$vol" || podman volume create "$vol" >/dev/null
	podman run --rm -v "$vol":/data "$IMG" config set hostname "$host" >/dev/null
	[ "$region" != "-" ] && podman run --rm -v "$vol":/data "$IMG" config set region "$region" >/dev/null
	podman run --rm -v "$vol":/data "$IMG" key add \
		-id "$AKID" -secret "$SECRET" -read '.*' -write '.*' >/dev/null 2>&1 || true
	mapfile -t aliases < <(server_aliases "$host")
	podman run -d --name "$cname" --network "$NET" "${aliases[@]}" \
		-v "$vol":/data "$IMG" -listen :9000 "$@" >/dev/null
}

# wait_for <endpoint> blocks until the server answers any HTTP status (a 403
# from this unauthenticated probe counts). https endpoints are probed with -k:
# readiness only needs the port live, not a trusted cert.
wait_for() {
	local ep="$1" k=""
	case "$ep" in https://*) k="-k" ;; esac
	for _ in $(seq 1 30); do
		code="$(podman run --rm --network "$NET" "$CURL_IMG" \
			$k -s -o /dev/null -w '%{http_code}' "$ep/" 2>/dev/null || true)"
		if [ -n "$code" ] && [ "$code" != "000" ]; then ok "server up at $ep (HTTP $code)"; return; fi
		sleep 1
	done
	die "server at $ep did not become ready"
}

bring_up() {
	preflight
	log "building image $IMG"
	podman build -q -t "$IMG" "$ROOT/.." >/dev/null

	podman network exists "$NET" || podman network create "$NET" >/dev/null
	mkdir -p "$WORK"

	log "starting servers"
	start_server default  "$DEFAULT_HOST"  -                     # HTTP, region-agnostic
	start_server enforced "$ENFORCED_HOST" "$ENFORCED_REGION"    # rejects mismatched region
	start_server tls      "$TLS_HOST"      -            -tls     # HTTPS, self-signed CA

	log "waiting for servers"
	wait_for "$ENDPOINT"
	wait_for "$ENFORCED_ENDPOINT"
	wait_for "$TLS_ENDPOINT"

	# the TLS server generates its CA on first boot; pull it out (scratch image
	# has no shell, so read the volume through alpine) for clients to trust
	log "extracting TLS CA certificate"
	podman run $(platform_flag "$ALPINE_IMG") --rm -v "threecchi-clienttest-tls":/data "$ALPINE_IMG" \
		cat /data/.threecchi/tls/ca.crt > "$CA_CERT"
	[ -s "$CA_CERT" ] || die "failed to extract TLS CA certificate"
}

tear_down() {
	log "tearing down"
	for n in "${SERVERS[@]}"; do
		podman rm -f "threecchi-$n" >/dev/null 2>&1 || true
		podman volume rm "threecchi-clienttest-$n" >/dev/null 2>&1 || true
	done
	podman network rm "$NET" >/dev/null 2>&1 || true
}
