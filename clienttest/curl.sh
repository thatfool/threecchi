#!/usr/bin/env bash
# Raw-HTTP compatibility tests: drive plain curl with --aws-sigv4.
# Doubles as a guard for the examples in README.
# Assumes bring_up has already run; invoke standalone after `make clienttest-up`
# or let run.sh source it.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

CURL_BUCKET="curltest"

# curl_run invokes curl in a throwaway container on the test network, with the
# shared fixture dir mounted so -T can upload a staged file. No auth, so it also
# stands in for an anonymous client.
curl_run() {
	podman run --rm --network "$NET" -v "$WORK":/work "$CURL_IMG" -s "$@"
}

# csigned signs the request with SigV4 using the full-scope test key, exactly as
# the README examples do: path-style, region us-east-1, service s3.
csigned() {
	curl_run --aws-sigv4 "aws:amz:us-east-1:s3" --user "$AKID:$SECRET" "$@"
}

# status runs a curl invocation and prints only the resulting HTTP status code.
status() { "$@" -o /dev/null -w '%{http_code}'; }

curl_suite() {
	log "curl"
	printf 'hello from curl' >"$WORK/hello.txt"

	# create a bucket
	code="$(status csigned -X PUT "$ENDPOINT/$CURL_BUCKET")"
	assert_eq "$code" "200" "PUT creates a bucket"

	# upload an object
	code="$(status csigned -T /work/hello.txt "$ENDPOINT/$CURL_BUCKET/hello.txt")"
	assert_eq "$code" "200" "PUT uploads an object"

	# download it back
	body="$(csigned "$ENDPOINT/$CURL_BUCKET/hello.txt")"
	assert_eq "$body" "hello from curl" "GET returns the uploaded bytes"

	# the ETag response header keeps S3's exact casing
	hdrs="$(csigned -I "$ENDPOINT/$CURL_BUCKET/hello.txt")"
	assert_contains "$hdrs" "ETag:" "HEAD returns an ETag with S3 casing"

	# a missing key is a NoSuchKey error document
	body="$(csigned "$ENDPOINT/$CURL_BUCKET/missing.txt")"
	assert_contains "$body" "NoSuchKey" "GET of a missing key returns NoSuchKey"

	# unsigned access to a private object is refused
	code="$(status curl_run "$ENDPOINT/$CURL_BUCKET/hello.txt")"
	assert_eq "$code" "403" "unsigned GET of a private object is denied"

	# public-read exposes an object to an unsigned GET
	code="$(status csigned -T /work/hello.txt -H 'x-amz-acl: public-read' \
		"$ENDPOINT/$CURL_BUCKET/public.txt")"
	assert_eq "$code" "200" "PUT with x-amz-acl: public-read"
	body="$(curl_run "$ENDPOINT/$CURL_BUCKET/public.txt")"
	assert_eq "$body" "hello from curl" "unsigned GET serves a public-read object"

	# delete and confirm it is gone
	code="$(status csigned -X DELETE "$ENDPOINT/$CURL_BUCKET/hello.txt")"
	assert_eq "$code" "204" "DELETE removes an object"
	code="$(status csigned "$ENDPOINT/$CURL_BUCKET/hello.txt")"
	assert_eq "$code" "404" "GET after DELETE returns 404"
}

if [ "${BASH_SOURCE[0]}" = "${0}" ]; then
	curl_suite
	summary
fi
