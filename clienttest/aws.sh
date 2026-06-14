#!/usr/bin/env bash
# CLI compatibility tests. Drives the aws cli (in a container, virtual
# hosted) through the core object lifecycle against a running harness.
# Assumes bring_up has already run; invoke standalone after `make clienttest-up`
# or let run.sh source it.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

AWSCLI_IMG="docker.io/amazon/aws-cli:latest"
AWSCFG="$TMP/aws"   # generated aws config, mounted read-only into the cli

# aws_setup writes the cli config. Forcing virtual-hosted addressing keeps
# the test honest; "auto" would also pick it for these DNS-safe names.
aws_setup() {
	mkdir -p "$AWSCFG"
	printf '[default]\ns3 =\n    addressing_style = virtual\n' >"$AWSCFG/config"
}

# aws_run invokes the aws cli in a throwaway container on the test network,
# pointed at the server with virtual-hosted addressing.
aws_run() {
	podman run --rm --network "$NET" \
		-e AWS_ACCESS_KEY_ID="$AKID" \
		-e AWS_SECRET_ACCESS_KEY="$SECRET" \
		-e AWS_DEFAULT_REGION=us-east-1 \
		-e AWS_CONFIG_FILE=/aws/config \
		-v "$AWSCFG":/aws:ro \
		-v "$WORK":/work \
		"$AWSCLI_IMG" --endpoint-url "$ENDPOINT" "$@"
}

aws_suite() {
	log "8a aws cli suite"
	aws_setup

	# --- service root: list buckets (no subdomain -> s3.local) ---
	out="$(aws_run s3api list-buckets --query 'Buckets[].Name' --output text)"
	assert_eq "${out:-}" "" "list-buckets is initially empty"

	# --- create + list buckets ---
	aws_run s3 mb "s3://testbucket" >/dev/null
	aws_run s3 mb "s3://copytarget" >/dev/null
	out="$(aws_run s3api list-buckets --query 'Buckets[].Name' --output text)"
	assert_contains "$out" "testbucket" "created bucket appears in list-buckets"
	assert_contains "$out" "copytarget" "second bucket appears in list-buckets"

	# --- put + get a small object, content round-trips ---
	echo "hello threecchi" >"$WORK/hello.txt"
	aws_run s3 cp /work/hello.txt "s3://testbucket/hello.txt" >/dev/null
	aws_run s3 cp "s3://testbucket/hello.txt" /work/hello.out >/dev/null
	assert_eq "$(cat "$WORK/hello.out")" "hello threecchi" "small object round-trips"

	# --- head-object reports size and a quoted md5 etag ---
	out="$(aws_run s3api head-object --bucket testbucket --key hello.txt)"
	assert_contains "$out" '"ContentLength": 16' "head-object reports content length"
	assert_contains "$out" "ETag" "head-object reports an etag"

	# --- list-objects-v2 ---
	out="$(aws_run s3api list-objects-v2 --bucket testbucket --query 'Contents[].Key' --output text)"
	assert_contains "$out" "hello.txt" "list-objects-v2 shows the key"

	# --- prefixes / delimiter (folder semantics) ---
	echo a >"$WORK/a.txt"
	aws_run s3 cp /work/a.txt "s3://testbucket/photos/a.txt" >/dev/null
	out="$(aws_run s3api list-objects-v2 --bucket testbucket --delimiter / \
		--query 'CommonPrefixes[].Prefix' --output text)"
	assert_contains "$out" "photos/" "delimiter yields a common prefix"

	# --- server-side copy across buckets (vhost on both ends) ---
	aws_run s3 cp "s3://testbucket/hello.txt" "s3://copytarget/hello.txt" >/dev/null
	aws_run s3 cp "s3://copytarget/hello.txt" /work/copied.out >/dev/null
	assert_eq "$(cat "$WORK/copied.out")" "hello threecchi" "server-side copy round-trips"

	# --- multipart upload: a >8MiB file trips the aws cli multipart path,
	#     exercising signed streaming chunks + checksum trailers ---
	head -c 20971520 /dev/urandom >"$WORK/big.bin"
	aws_run s3 cp /work/big.bin "s3://testbucket/big.bin" >/dev/null
	aws_run s3 cp "s3://testbucket/big.bin" /work/big.out >/dev/null
	want="$(shasum -a 256 "$WORK/big.bin" | cut -d' ' -f1)"
	got="$(shasum -a 256 "$WORK/big.out" | cut -d' ' -f1)"
	assert_eq "$got" "$want" "multipart object round-trips byte-for-byte"
	out="$(aws_run s3api head-object --bucket testbucket --key big.bin --query ETag --output text)"
	assert_contains "$out" "-" "multipart etag carries the -N part suffix"

	# --- delete object, then it is gone ---
	aws_run s3 rm "s3://testbucket/hello.txt" >/dev/null
	if aws_run s3api head-object --bucket testbucket --key hello.txt >/dev/null 2>&1; then
		die "deleted object still present"
	fi
	ok "deleted object is gone"

	# --- bucket teardown: rb --force empties then removes ---
	aws_run s3 rb "s3://testbucket" --force >/dev/null
	aws_run s3 rb "s3://copytarget" --force >/dev/null
	out="$(aws_run s3api list-buckets --query 'Buckets[].Name' --output text)"
	assert_eq "${out:-}" "" "buckets removed after rb --force"

}

# run when executed directly, not when sourced by run.sh (an if, so the
# false case still returns 0 and does not trip `set -e` in the sourcing script)
if [ "${BASH_SOURCE[0]}" = "${0}" ]; then
	aws_suite
fi
