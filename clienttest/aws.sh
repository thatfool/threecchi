#!/usr/bin/env bash
# CLI compatibility tests. Drives the aws cli (in a container, virtual
# hosted) across the object lifecycle and edges it can reach.
# Assumes bring_up has already run; invoke standalone after `make clienttest-up`
# or let run.sh source it.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

AWSCLI_IMG="public.ecr.aws/aws-cli/aws-cli:latest"
AWSCFG="$TMP/aws"   # generated aws config, mounted read-only into the cli

# a read-only key (write scope matches nothing) for scope-enforcement tests
RO_AKID="threecchireadonly"
RO_SECRET="threecchireadonlysecretkey012345"

# aws_setup writes the cli config and provisions the read-only key. Forcing
# virtual-hosted addressing keeps the test honest; "auto" would also pick it
# for these DNS-safe names.
aws_setup() {
	mkdir -p "$AWSCFG"
	printf '[default]\ns3 =\n    addressing_style = virtual\n' >"$AWSCFG/config"
	provision_key "$RO_AKID" "$RO_SECRET" '.*' 'denied/.*'
}

# aws_run invokes the aws cli in a throwaway container on the test network.
# AWS_AKID/AWS_SECRET/AWS_REGION may be overridden per call (scope and region
# tests); they default to the full-scope key and us-east-1. AWS_ENDPOINT
# targets a non-default server; an https endpoint mounts the CA and trusts it.
aws_run() {
	local ep="${AWS_ENDPOINT:-$ENDPOINT}" extra=()
	case "$ep" in
		https://*) extra+=(-e AWS_CA_BUNDLE=/ca/ca.crt -v "$CA_CERT":/ca/ca.crt:ro) ;;
	esac
	podman run --rm --network "$NET" \
		-e AWS_ACCESS_KEY_ID="${AWS_AKID:-$AKID}" \
		-e AWS_SECRET_ACCESS_KEY="${AWS_SECRET:-$SECRET}" \
		-e AWS_DEFAULT_REGION="${AWS_REGION:-us-east-1}" \
		-e AWS_CONFIG_FILE=/aws/config \
		-v "$AWSCFG":/aws:ro \
		-v "$WORK":/work \
		${extra[@]+"${extra[@]}"} \
		"$AWSCLI_IMG" --endpoint-url "$ep" "$@"
}

# --- buckets: create/list ---
aws_buckets() {
	log "buckets"
	out="$(aws_run s3api list-buckets --query 'Buckets[].Name' --output text)"
	assert_eq "${out:-}" "" "list-buckets is initially empty"

	aws_run s3 mb "s3://testbucket" >/dev/null
	aws_run s3 mb "s3://copytarget" >/dev/null
	out="$(aws_run s3api list-buckets --query 'Buckets[].Name' --output text)"
	assert_contains "$out" "testbucket" "created bucket appears in list-buckets"
	assert_contains "$out" "copytarget" "second bucket appears in list-buckets"

	# quirk we're emulating:
	# us-east-1 is reported as an empty LocationConstraint -> aws prints "None"
	out="$(aws_run s3api get-bucket-location --bucket testbucket --output text)"
	assert_eq "$out" "None" "get-bucket-location is empty for us-east-1"
}

# --- objects: round-trip, empty object, special key, range, content-type +
#     user metadata  ---
aws_objects() {
	log "objects"
	echo "hello threecchi" >"$WORK/hello.txt"
	aws_run s3 cp /work/hello.txt "s3://testbucket/hello.txt" >/dev/null
	aws_run s3 cp "s3://testbucket/hello.txt" /work/hello.out >/dev/null
	assert_eq "$(cat "$WORK/hello.out")" "hello threecchi" "small object round-trips"

	out="$(aws_run s3api head-object --bucket testbucket --key hello.txt)"
	assert_contains "$out" '"ContentLength": 16' "head-object reports content length"
	assert_contains "$out" "ETag" "head-object reports an etag"

	# zero-byte object: empty-md5 etag
	aws_run s3api put-object --bucket testbucket --key empty >/dev/null
	out="$(aws_run s3api head-object --bucket testbucket --key empty --query ETag --output text)"
	assert_eq "$out" '"d41d8cd98f00b204e9800998ecf8427e"' "empty object has the empty-md5 etag"

	# key with a space exercises path encoding on the wire
	echo spaced >"$WORK/spaced.txt"
	aws_run s3 cp /work/spaced.txt "s3://testbucket/with space.txt" >/dev/null
	aws_run s3 cp "s3://testbucket/with space.txt" /work/spaced.out >/dev/null
	assert_eq "$(cat "$WORK/spaced.out")" "spaced" "key with a space round-trips"

	# ranged GET: bytes 0-4 of "hello threecchi" is "hello"
	aws_run s3api get-object --bucket testbucket --key hello.txt \
		--range bytes=0-4 /work/range.out >/dev/null
	assert_eq "$(cat "$WORK/range.out")" "hello" "ranged GET returns the requested slice"

	# response-* overrides rewrite response headers (presigned-download use case);
	# the param rides the signed query string, so this also proves signing tolerates it
	out="$(aws_run s3api get-object --bucket testbucket --key hello.txt \
		--response-content-type application/json --query ContentType --output text /work/ovr.out)"
	assert_eq "$out" "application/json" "response-content-type override rewrites the content type"

	# explicit content-type and user metadata survive a round-trip
	echo '{}' >"$WORK/meta.json"
	aws_run s3api put-object --bucket testbucket --key meta.json --body /work/meta.json \
		--content-type application/json --metadata color=blue >/dev/null
	out="$(aws_run s3api head-object --bucket testbucket --key meta.json)"
	assert_contains "$out" '"ContentType": "application/json"' "content-type is stored"
	assert_contains "$out" '"blue"' "user metadata value round-trips"
	# we emit lowercase metadata keys like S3 (not Go-canonicalized "Color")
	assert_contains "$out" '"color": "blue"' "user metadata key is lowercased"

	# overwriting a key replaces its content and changes the etag (exercises
	# the mtime/size staleness rule on its own dedicated key)
	echo one >"$WORK/ov.txt"
	aws_run s3 cp /work/ov.txt "s3://testbucket/overwrite.txt" >/dev/null
	etag1="$(aws_run s3api head-object --bucket testbucket --key overwrite.txt --query ETag --output text)"
	echo "two two" >"$WORK/ov.txt"
	aws_run s3 cp /work/ov.txt "s3://testbucket/overwrite.txt" >/dev/null
	etag2="$(aws_run s3api head-object --bucket testbucket --key overwrite.txt --query ETag --output text)"
	aws_run s3 cp "s3://testbucket/overwrite.txt" /work/ov.out >/dev/null
	assert_eq "$(cat "$WORK/ov.out")" "two two" "overwrite replaces object content"
	if [ "$etag1" != "$etag2" ]; then ok "overwrite changes the etag"; else fail "overwrite did not change the etag ($etag1)"; fi

	# directory marker: a key ending in "/" with an empty body, listed as a
	# folder and served with the conventional content type
	aws_run s3api put-object --bucket testbucket --key "folder/" >/dev/null
	out="$(aws_run s3api list-objects-v2 --bucket testbucket --prefix folder/ \
		--query 'Contents[].Key' --output text)"
	assert_contains "$out" "folder/" "directory marker is listed"
	out="$(aws_run s3api head-object --bucket testbucket --key "folder/" --query ContentType --output text)"
	assert_eq "$out" "application/x-directory" "directory marker reports the x-directory content-type"
}

# --- listing: v1 + v2, delimiter, automatic pagination ---
aws_listing() {
	log "listing"
	for n in 1 2 3; do
		echo "$n" >"$WORK/p$n"
		aws_run s3 cp "/work/p$n" "s3://testbucket/page/$n.txt" >/dev/null
	done

	out="$(aws_run s3api list-objects --bucket testbucket --prefix page/ \
		--query 'Contents[].Key' --output text)"           # v1
	assert_contains "$out" "page/1.txt" "list-objects v1 returns keys"

	# --page-size 1 forces the cli to follow continuation tokens
	out="$(aws_run s3api list-objects-v2 --bucket testbucket --prefix page/ \
		--page-size 1 --query 'Contents[].Key' --output text)"
	for n in 1 2 3; do assert_contains "$out" "page/$n.txt" "paginated v2 yields page/$n.txt"; done

	out="$(aws_run s3api list-objects-v2 --bucket testbucket --delimiter / \
		--query 'CommonPrefixes[].Prefix' --output text)"
	assert_contains "$out" "page/" "delimiter yields a common prefix"
}

# --- copy: cross-bucket, and metadata-directive REPLACE ---
aws_copy() {
	log "copy"
	aws_run s3 cp "s3://testbucket/hello.txt" "s3://copytarget/hello.txt" >/dev/null
	aws_run s3 cp "s3://copytarget/hello.txt" /work/copied.out >/dev/null
	assert_eq "$(cat "$WORK/copied.out")" "hello threecchi" "server-side copy round-trips"

	# REPLACE swaps the content-type in place (copy-to-self requires it)
	aws_run s3api copy-object --bucket testbucket --key meta.json \
		--copy-source testbucket/meta.json --metadata-directive REPLACE \
		--content-type text/plain >/dev/null
	out="$(aws_run s3api head-object --bucket testbucket --key meta.json --query ContentType --output text)"
	assert_eq "$out" "text/plain" "metadata-directive REPLACE rewrites content-type"
}

# --- server-side encryption: honestly refused, never faked ---
aws_encryption() {
	log "encryption"
	# threecchi does not encrypt at rest. Rather than silently store plaintext
	# for an object a client asked to encrypt, the server refuses the request
	err="$(aws_run s3api put-object --bucket testbucket --key enc.bin \
		--server-side-encryption AES256 2>&1 || true)"
	assert_contains "$err" "NotImplemented" "server-side encryption is refused, not faked"
}

# --- multipart: real big-file upload, plus an explicit abort ---
aws_multipart() {
	log "multipart"
	# >8MiB trips the cli multipart path: signed streaming chunks + trailers
	head -c 20971520 /dev/urandom >"$WORK/big.bin"
	aws_run s3 cp /work/big.bin "s3://testbucket/big.bin" >/dev/null
	aws_run s3 cp "s3://testbucket/big.bin" /work/big.out >/dev/null
	want="$(shasum -a 256 "$WORK/big.bin" | cut -d' ' -f1)"
	got="$(shasum -a 256 "$WORK/big.out" | cut -d' ' -f1)"
	assert_eq "$got" "$want" "multipart object round-trips byte-for-byte"
	out="$(aws_run s3api head-object --bucket testbucket --key big.bin --query ETag --output text)"
	assert_contains "$out" "-" "multipart etag carries the -N part suffix"

	# initiate then abort: the upload must appear, then vanish
	uid="$(aws_run s3api create-multipart-upload --bucket testbucket --key aborted.bin \
		--query UploadId --output text)"
	out="$(aws_run s3api list-multipart-uploads --bucket testbucket --query 'Uploads[].UploadId' --output text)"
	assert_contains "$out" "$uid" "in-flight upload is listed"
	aws_run s3api abort-multipart-upload --bucket testbucket --key aborted.bin --upload-id "$uid" >/dev/null
	out="$(aws_run s3api list-multipart-uploads --bucket testbucket --query 'Uploads[].UploadId' --output text)"
	case "$out" in *"$uid"*) fail "aborted upload still listed";; *) ok "aborted upload is gone";; esac

	# copy the object: >8MiB takes the multipart-copy path (UploadPartCopy)
	aws_run s3 cp "s3://testbucket/big.bin" "s3://copytarget/big.bin" >/dev/null
	aws_run s3 cp "s3://copytarget/big.bin" /work/copied.bin >/dev/null
	assert_eq $(sha256 "$WORK/big.bin") $(sha256 "$WORK/copied.bin") "server-side copy of large object round-trips"
}

# --- batch delete ---
aws_batch_delete() {
	log "batch delete"
	out="$(aws_run s3api delete-objects --bucket testbucket \
		--delete 'Objects=[{Key=page/1.txt},{Key=page/2.txt},{Key=page/3.txt}],Quiet=false' \
		--query 'Deleted[].Key' --output text)"
	for n in 1 2 3; do assert_contains "$out" "page/$n.txt" "batch delete reports page/$n.txt"; done
}

# --- error paths ---
aws_errors() {
	log "errors"
	if aws_run s3api head-object --bucket testbucket --key nope 2>/dev/null; then
		fail "head of a missing key succeeded"
	else
		ok "missing key gives an error"
	fi
	# "nobucket" is aliased (resolvable) but never created
	err="$(aws_run s3 ls "s3://nobucket/" 2>&1 || true)"
	assert_contains "$err" "NoSuchBucket" "missing bucket gives NoSuchBucket"
}

# --- authentication is required and actually verified ---
aws_authn() {
	log "authentication required"
	# no credentials at all must be refused — proves the gate exists
	err="$(aws_run --no-sign-request s3 ls "s3://testbucket/" 2>&1 || true)"
	assert_contains "$err" "AccessDenied" "unsigned request is rejected"
	# valid key id, wrong secret -> the signature must not verify
	err="$(AWS_SECRET="wrong$SECRET" aws_run s3 ls "s3://testbucket/" 2>&1 || true)"
	assert_contains "$err" "SignatureDoesNotMatch" "wrong secret is rejected"
	# unknown key id -> refused before any signature comparison
	err="$(AWS_AKID="UNKNOWNKEYID" aws_run s3 ls "s3://testbucket/" 2>&1 || true)"
	assert_contains "$err" "InvalidAccessKeyId" "unknown access key is rejected"
	# the write path is gated too, not just reads
	err="$(aws_run --no-sign-request s3 cp /work/hello.txt "s3://testbucket/anon.txt" 2>&1 || true)"
	assert_contains "$err" "AccessDenied" "unsigned write is rejected"

	if AWS_REGION=eu-central-1 aws_run s3 ls "s3://testbucket/" >/dev/null 2>&1; then
		ok "eu-central-1 client accepted against region-agnostic server"
	else
		fail "cross-region client rejected (region enforcement crept in without config?)"
	fi

	# presigned GET: valid serves, expired refused, tampered refused (so the
	# query signature is genuinely checked, not just the expiry)
	url="$(aws_run s3 presign "s3://testbucket/hello.txt" --expires-in 120)"
	assert_eq "$(curl_body "$url")" "hello threecchi" "presigned GET serves the object"
	assert_eq "$(curl_code "${url}&injected=1")" "403" "tampered presigned URL is refused"
	url="$(aws_run s3 presign "s3://testbucket/hello.txt" --expires-in 1)"
	sleep 2
	assert_eq "$(curl_code "$url")" "403" "expired presigned URL is refused"
}

# --- authorization: api-key scope is enforced (read vs write) ---
aws_authz() {
	log "authorization (scope)"
	# the read-only key may read but not write
	if AWS_AKID="$RO_AKID" AWS_SECRET="$RO_SECRET" \
		aws_run s3api head-object --bucket testbucket --key hello.txt >/dev/null 2>&1; then
		ok "read-only key can read"
	else
		fail "read-only key was denied a read"
	fi
	if AWS_AKID="$RO_AKID" AWS_SECRET="$RO_SECRET" \
		aws_run s3 cp /work/hello.txt "s3://testbucket/ro.txt" >/dev/null 2>&1; then
		fail "read-only key was allowed to write"
	else
		ok "read-only key is denied a write"
	fi
}

# --- concurrent multipart uploads ---
aws_concurrent() {
	local count="$1" i
	log "concurrency: $count simultaneous multipart uploads"

	# distinct keys: every concurrent upload must land byte-for-byte intact
	for i in $(seq 1 "$count"); do head -c 20971520 /dev/urandom >"$WORK/cc-$i.bin"; done
	for i in $(seq 1 "$count"); do
		( aws_run s3 cp "/work/cc-$i.bin" "s3://testbucket/cc-$i.bin" >/dev/null 2>&1
		  echo $? >"$WORK/cc-$i.rc" ) &
	done
	wait
	local bad=0
	for i in $(seq 1 "$count"); do
		[ "$(cat "$WORK/cc-$i.rc")" = 0 ] || { bad=$((bad + 1)); continue; }
		aws_run s3 cp "s3://testbucket/cc-$i.bin" "/work/cc-$i.out" >/dev/null 2>&1
		[ "$(sha256 "$WORK/cc-$i.bin")" = "$(sha256 "$WORK/cc-$i.out")" ] || bad=$((bad + 1))
	done
	assert_eq "$bad" "0" "$count concurrent uploads to distinct keys all land intact"

	# same key: concurrent uploads race; the final object must be exactly one
	# complete upload (atomic rename), never a mix of parts from different ones
	local -a sums
	for i in $(seq 1 "$count"); do
		head -c 20971520 /dev/urandom >"$WORK/same-$i.bin"
		sums[i]="$(sha256 "$WORK/same-$i.bin")"
	done
	for i in $(seq 1 "$count"); do
		( aws_run s3 cp "/work/same-$i.bin" "s3://testbucket/samekey.bin" >/dev/null 2>&1
		  echo $? >"$WORK/same-$i.rc" ) &
	done
	wait
	local succeeded=0
	for i in $(seq 1 "$count"); do [ "$(cat "$WORK/same-$i.rc")" = 0 ] && succeeded=$((succeeded + 1)); done
	aws_run s3 cp "s3://testbucket/samekey.bin" "/work/same.out" >/dev/null 2>&1
	local final matched=no
	final="$(sha256 "$WORK/same.out")"
	for i in $(seq 1 "$count"); do [ "$final" = "${sums[i]}" ] && matched=yes; done
	if [ "$succeeded" = "$count" ] && [ "$matched" = yes ]; then
		ok "$count concurrent uploads to one key lands one upload intact"
	else
		fail "same-key concurrency: succeeded=$succeeded/$count, final-matches-an-input=$matched"
	fi
}

# --- teardown: a non-empty bucket cannot be removed, then rb --force ---
aws_teardown() {
	log "bucket teardown"
	# testbucket still holds objects here: a plain delete must be refused
	err="$(aws_run s3 rb "s3://testbucket" 2>&1 || true)"
	assert_contains "$err" "BucketNotEmpty" "non-empty bucket cannot be deleted"
	# rb --force empties then removes
	aws_run s3 rb "s3://testbucket" --force >/dev/null
	aws_run s3 rb "s3://copytarget" --force >/dev/null
	out="$(aws_run s3api list-buckets --query 'Buckets[].Name' --output text)"
	assert_eq "${out:-}" "" "buckets removed after rb --force"
}

# --- region enforcement: a server with a configured region rejects a
#     mismatched SigV4 scope, the same AuthorizationHeaderMalformed real S3
#     gives. The complement of the default server's intentional divergence. ---
aws_enforced_suite() {
	log "region enforcement ($ENFORCED_ENDPOINT, server region=$ENFORCED_REGION)"
	aws_setup
	echo "enforced hello" >"$WORK/enf.txt"
	# a client signing the configured region is accepted
	if AWS_ENDPOINT="$ENFORCED_ENDPOINT" AWS_REGION="$ENFORCED_REGION" \
		aws_run s3 mb "s3://testbucket" >/dev/null 2>&1; then
		ok "matching region is accepted by the enforcing server"
	else
		fail "matching region rejected by the enforcing server"
	fi
	AWS_ENDPOINT="$ENFORCED_ENDPOINT" AWS_REGION="$ENFORCED_REGION" \
		aws_run s3 cp /work/enf.txt "s3://testbucket/enf.txt" >/dev/null 2>&1
	# a client signing a different region is rejected (400)
	err="$(AWS_ENDPOINT="$ENFORCED_ENDPOINT" AWS_REGION=eu-central-1 \
		aws_run s3 ls "s3://testbucket/" 2>&1 || true)"
	assert_contains "$err" "AuthorizationHeaderMalformed" "mismatched region is rejected on the enforcing server"
}

# --- TLS: the object lifecycle over CA-trusted HTTPS, exercising the cert path
#     end to end through botocore's TLS stack ---
aws_tls_suite() {
	log "TLS round-trip ($TLS_ENDPOINT, aws cli, CA-trusted)"
	aws_setup
	echo "secure hello" >"$WORK/tls.txt"
	if AWS_ENDPOINT="$TLS_ENDPOINT" aws_run s3 mb "s3://testbucket" >/dev/null 2>&1; then
		ok "bucket created over CA-trusted HTTPS"
	else
		fail "HTTPS bucket create failed (CA trust or cert SAN?)"
	fi
	AWS_ENDPOINT="$TLS_ENDPOINT" aws_run s3 cp /work/tls.txt "s3://testbucket/tls.txt" >/dev/null 2>&1
	AWS_ENDPOINT="$TLS_ENDPOINT" aws_run s3 cp "s3://testbucket/tls.txt" /work/tls.out >/dev/null 2>&1
	assert_eq "$(cat "$WORK/tls.out")" "secure hello" "object round-trips over HTTPS"
	# trust is genuinely enforced: a client with neither -k nor the CA refuses
	# the self-signed cert, so the handshake fails before any HTTP status
	code="$(podman run --rm --network "$NET" "$CURL_IMG" \
		-s -o /dev/null -w '%{http_code}' "$TLS_ENDPOINT/" 2>/dev/null || true)"
	assert_eq "${code:-000}" "000" "HTTPS without the CA is refused (untrusted cert)"
}

aws_suite() {
	log "aws cli suite"
	aws_setup
	aws_buckets
	aws_objects
	aws_listing
	aws_copy
	aws_encryption
	aws_multipart
	aws_batch_delete
	aws_errors
	aws_authn
	aws_authz
	aws_concurrent 10
	aws_teardown
}

# run when executed directly, not when sourced by run.sh (an if, so the
# false case still returns 0 and does not trip `set -e` in the sourcing script)
if [ "${BASH_SOURCE[0]}" = "${0}" ]; then
	aws_suite
	aws_enforced_suite
	aws_tls_suite
	summary
fi
