#!/usr/bin/env bash
# rclone tests. rclone is an independent S3 implementation, so it is strict
# about the things SDK-based clients paper over: it verifies remote ETags
# against local MD5s (`check`) and skips unchanged files by trusting our
# ETag/mtime (`copy`).
# Assumes bring_up has already run; invoke standalone or let run.sh source it.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

RCLONE_IMG="docker.io/rclone/rclone:latest"
RCBUCKET="rclonebucket"
SRC="$WORK/rclone-src"   # local fixture tree, read-only to the container

# rclone_run configures the remote "s3t" entirely through env vars (no config
# file) and points it at threecchi with path-style addressing. RCLONE_ENDPOINT
# targets a non-default server; an https endpoint mounts the CA and trusts it.
rclone_run() {
	local ep="${RCLONE_ENDPOINT:-$ENDPOINT}" extra=()
	case "$ep" in
		https://*) extra+=(-e RCLONE_CA_CERT=/ca/ca.crt -v "$CA_CERT":/ca/ca.crt:ro) ;;
	esac
	podman run --rm --network "$NET" \
		-e RCLONE_CONFIG_S3T_TYPE=s3 \
		-e RCLONE_CONFIG_S3T_PROVIDER=Other \
		-e RCLONE_CONFIG_S3T_ACCESS_KEY_ID="$AKID" \
		-e RCLONE_CONFIG_S3T_SECRET_ACCESS_KEY="$SECRET" \
		-e RCLONE_CONFIG_S3T_ENDPOINT="$ep" \
		-e RCLONE_CONFIG_S3T_REGION=us-east-1 \
		-e RCLONE_CONFIG_S3T_FORCE_PATH_STYLE=true \
		-v "$WORK":/work \
		${extra[@]+"${extra[@]}"} \
		"$RCLONE_IMG" "$@"
}

rclone_setup() {
	rm -rf "$SRC"
	mkdir -p "$SRC/sub"
	echo alpha >"$SRC/a.txt"
	echo beta  >"$SRC/b.txt"
	echo gamma >"$SRC/sub/c.txt"
	rclone_run mkdir "s3t:$RCBUCKET" >/dev/null 2>&1 || true
}

rclone_suite() {
	log "rclone"
	rclone_setup

	# the bucket shows up in the service-level listing (ListBuckets)
	out="$(rclone_run lsd s3t: 2>/dev/null)"
	assert_contains "$out" "$RCBUCKET" "rclone mkdir created the bucket"

	# upload a small tree, then list it back recursively
	rclone_run copy /work/rclone-src "s3t:$RCBUCKET" >/dev/null 2>&1
	out="$(rclone_run lsf -R "s3t:$RCBUCKET" 2>/dev/null)"
	assert_contains "$out" "a.txt" "rclone copy uploaded files"
	assert_contains "$out" "sub/c.txt" "rclone copy preserved the subdirectory"

	# rclone re-derives md5 from each ETag and compares it to
	# the local file
	err="$(rclone_run check /work/rclone-src "s3t:$RCBUCKET" 2>&1)"
	assert_contains "$err" "0 differences found" "rclone check: ETags match local MD5s"

	# content round-trips
	assert_eq "$(rclone_run cat "s3t:$RCBUCKET/a.txt" 2>/dev/null)" "alpha" "rclone cat round-trips content"

	# idempotency: a second copy transfers nothing - rclone trusts the stored
	# size/mtime (and thus our x-amz-meta-mtime round-trip) and skips
	err="$(rclone_run copy -v /work/rclone-src "s3t:$RCBUCKET" 2>&1)"
	assert_contains "$err" "There was nothing to transfer" "second copy skips unchanged files"

	rclone_run purge "s3t:$RCBUCKET" >/dev/null 2>&1 || true
}

# rclone is a Go HTTP client, a distinct TLS stack from botocore, so it is
# worth proving the HTTPS path through it too (its own bucket, isolated state).
rclone_tls_suite() {
	log "rclone over HTTPS"
	echo delta >"$WORK/rclone-tls.txt"
	RCLONE_ENDPOINT="$TLS_ENDPOINT" rclone_run mkdir "s3t:$RCBUCKET" >/dev/null 2>&1 || true
	if RCLONE_ENDPOINT="$TLS_ENDPOINT" rclone_run copyto /work/rclone-tls.txt "s3t:$RCBUCKET/d.txt" >/dev/null 2>&1; then
		ok "rclone uploads over CA-trusted HTTPS"
	else
		fail "rclone HTTPS upload failed (CA trust or cert SAN?)"
	fi
	assert_eq "$(RCLONE_ENDPOINT="$TLS_ENDPOINT" rclone_run cat "s3t:$RCBUCKET/d.txt" 2>/dev/null)" \
		"delta" "rclone round-trips content over HTTPS"
	RCLONE_ENDPOINT="$TLS_ENDPOINT" rclone_run purge "s3t:$RCBUCKET" >/dev/null 2>&1 || true
}

if [ "${BASH_SOURCE[0]}" = "${0}" ]; then
	rclone_suite
	rclone_tls_suite
	summary
fi
