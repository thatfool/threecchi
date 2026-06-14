#!/usr/bin/env bash
# boto3 tests. Since this shares botocore with the aws cli, we focus on
# testing behavior that is more difficult to test with the cli.
# Assumes bring_up has already run; invoke standalone or let run.sh source it.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

BOTO3_IMG="threecchi-boto3:clienttest"
BOTO3BUCKET="boto3bucket"

boto3_setup() {
	log "building image $BOTO3_IMG"
	# host-native (python-slim is multi-arch), so no --platform and the default
	# pull policy does not re-resolve from the registry; stderr shown on failure
	if ! podman build -q -t "$BOTO3_IMG" -f "$ROOT/Containerfile.boto3" "$ROOT" \
			>/dev/null 2>"$TMP/boto3.build.log"; then
		cat "$TMP/boto3.build.log" >&2
		die "boto3 image build failed"
	fi
}

# boto3_run executes the Python driver, which is mounted read-only from the
# clienttest dir; config is passed through the environment.
boto3_run() {
	podman run --rm --network "$NET" \
		-e ENDPOINT="$ENDPOINT" -e AKID="$AKID" -e SECRET="$SECRET" -e BUCKET="$BOTO3BUCKET" \
		-v "$ROOT":/clienttest:ro \
		"$BOTO3_IMG" python /clienttest/boto3_tests.py
}

boto3_suite() {
	log "boto3 (python SDK: error codes, paginator, waiters, presign)"
	boto3_setup
	local done=0 errlog="$TMP/boto3.err"
	while IFS=$'\t' read -r status msg; do
		case "$status" in
			PASS) ok "$msg" ;;
			FAIL) fail "$msg" ;;
			DONE) done=1 ;;
		esac
	done < <(boto3_run 2>"$errlog")
	if [ "$done" != 1 ]; then
		fail "boto3 driver did not run to completion"
		tail -5 "$errlog" >&2
	fi
}

if [ "${BASH_SOURCE[0]}" = "${0}" ]; then
	boto3_suite
	summary
fi
