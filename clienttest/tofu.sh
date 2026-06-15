#!/usr/bin/env bash
# OpenTofu S3-backend tests. The focus is state locking.
# Assumes bring_up has already run; invoke standalone or let run.sh source it.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

TOFU_IMG="threecchi-tofu:clienttest"
TFDIR="$TMP/tf"                                       # tofu working directory
TFLOCK="/data/tfstate/terraform.tfstate.tflock"       # lock path inside the volume

tofu_setup() {
	log "building image $TOFU_IMG"
	# --pull=never keeps the build from re-resolving the amd64 base manifests
	# from the registry on every run (the --platform flag otherwise forces a
	# manifest fetch under the default policy: slow, and it burns the pull
	# limit). Fall back to a pulling build only when a base is not yet cached
	# (first run on a clean host). stderr goes to a log, shown only on failure.
	if ! podman build -q --pull=never --platform linux/amd64 -t "$TOFU_IMG" \
			-f "$ROOT/Containerfile.tofu" "$ROOT" >/dev/null 2>"$TFDIR.build.log" \
		&& ! podman build -q --platform linux/amd64 -t "$TOFU_IMG" \
			-f "$ROOT/Containerfile.tofu" "$ROOT" >/dev/null 2>>"$TFDIR.build.log"; then
		cat "$TFDIR.build.log" >&2
		die "tofu image build failed"
	fi
	make_bucket tfstate
	mkdir -p "$TFDIR"
	# path-style addressing keeps the backend simple; terraform_data is built
	# in, so init pulls no providers and the test stays hermetic.
	cat >"$TFDIR/main.tf" <<'EOF'
terraform {
  backend "s3" {
    bucket = "tfstate"
    key    = "terraform.tfstate"
    region = "us-east-1"

    endpoints                   = { s3 = "http://s3.local:9000" }
    use_path_style              = true
    skip_credentials_validation = true
    skip_metadata_api_check     = true
    skip_region_validation      = true
    skip_requesting_account_id  = true

    use_lockfile = true
  }
}

resource "terraform_data" "x" {
  input = "hello threecchi"
}
EOF
	# fresh working dir each run; the staged state bucket persists in the volume
	rm -rf "$TFDIR/.terraform" "$TFDIR/.terraform.lock.hcl"
}

# tofu_run_dir runs tofu in a given working directory; tofu_run uses the shared
# one. The concurrency test needs a separate working dir per "machine" over one
# shared backend.
tofu_run_dir() {
	local wd="$1"
	shift
	podman run --pull=never --rm --network "$NET" --platform linux/amd64 \
		-e AWS_ACCESS_KEY_ID="$AKID" \
		-e AWS_SECRET_ACCESS_KEY="$SECRET" \
		-e AWS_DEFAULT_REGION=us-east-1 \
		-e TF_IN_AUTOMATION=1 \
		-w /tf -v "$wd":/tf \
		"$TOFU_IMG" "$@"
}

tofu_run() { tofu_run_dir "$TFDIR" "$@"; }

# stage / clear a lock file directly in the volume to stand in for a concurrent
# holder, so the contention path is deterministic.
hold_lock() {
	podman run --pull=never $(platform_flag "$ALPINE_IMG") --rm -i -v "$VOL":/data "$ALPINE_IMG" sh -c "cat > $TFLOCK" <<'EOF'
{"ID":"00000000-0000-0000-0000-000000000000","Operation":"clienttest","Who":"clienttest","Created":"2026-06-14T00:00:00Z","Path":"tfstate/terraform.tfstate"}
EOF
}
release_lock() {
	podman run --pull=never $(platform_flag "$ALPINE_IMG") --rm -v "$VOL":/data "$ALPINE_IMG" rm -f "$TFLOCK"
}

# backend_state reads the state object straight from the data volume, bypassing
# tofu — so we can tell a real upload apart from tofu silently falling back to a
# local errored.tfstate when the backend write fails.
backend_state() {
	podman run --pull=never $(platform_flag "$ALPINE_IMG") --rm -v "$VOL":/data "$ALPINE_IMG" \
		cat /data/tfstate/terraform.tfstate 2>/dev/null || true
}

# tofu_concurrent fires <count> applies at one shared backend state at the same
# time, each in its own working dir. The winner holds the state lock for <hold>
# seconds via a local-exec sleep — standing in for slow real-world provisioning,
# and, crucially, long enough that the others genuinely overlap and contend
# (without it the winner releases in milliseconds and nobody actually races).
# Exactly one apply may win; the rest must be refused the lock.
tofu_concurrent() {
	log "concurrency"
	local count="$1" hold="$2"
	local base="$TMP/tfc"
	local marker="change-marker-string"
	rm -rf "$base" "$TMP"/tfc-*
	mkdir -p "$base"
	# separate key from the main suite; local-exec sleep is built in (no
	# providers), so init still pulls nothing
	cat >"$base/main.tf" <<EOF
terraform {
  backend "s3" {
    bucket = "tfstate"
    key    = "concurrent.tfstate"
    region = "us-east-1"
    endpoints                   = { s3 = "http://s3.local:9000" }
    use_path_style              = true
    skip_credentials_validation = true
    skip_metadata_api_check     = true
    skip_region_validation      = true
    skip_requesting_account_id  = true
    use_lockfile = true
  }
}
variable "change" { type = string }
variable "hold"   { type = string }
resource "terraform_data" "x" {
  triggers_replace = var.change
  provisioner "local-exec" {
    command = "sleep \${var.hold}"
  }
}
EOF
	# init once, then clone the initialized dir per machine (no providers, so
	# .terraform is identical and safe to copy)
	if ! tofu_run_dir "$base" init -input=false -no-color >"$base/init.log" 2>&1; then
		cat "$base/init.log" >&2
		fail "concurrent test: init failed"
		return
	fi
	local i
	for i in $(seq 1 "$count"); do cp -r "$base" "$TMP/tfc-$i"; done

	# fire them all at once, each applying a slightly different change; collect
	# every apply's exit code and output. set +e in the subshell so a losing
	# apply's nonzero exit does not abort it before $? is recorded.
	for i in $(seq 1 "$count"); do
		(
			set +e
			tofu_run_dir "$TMP/tfc-$i" apply -auto-approve -input=false -lock-timeout=0s \
				-no-color -var "change=$marker-$i" -var "hold=$hold" >"$TMP/tfc-$i/out" 2>&1
			echo $? >"$TMP/tfc-$i/rc"
		) &
	done
	wait

	local won=0 blocked=0 other=0
	for i in $(seq 1 "$count"); do
		if [ "$(cat "$TMP/tfc-$i/rc")" = 0 ]; then
			won=$((won + 1))
		elif grep -q "state lock" "$TMP/tfc-$i/out"; then
			blocked=$((blocked + 1))
		else
			other=$((other + 1))
		fi
	done
	assert_eq "$won/$blocked/$other" "1/$((count - 1))/0" \
		"tofu apply x$count concurrently succeeds exactly once"

	out=$(tofu_run_dir "$TMP/tfc-1" state pull -no-color)
	assert_contains "$out" "$marker" "tofu state pull shows a change was applied"
}

tofu_suite() {
	log "opentofu s3 backend + state locking"
	tofu_setup

	if tofu_run init -input=false -no-color >/dev/null 2>&1; then
		ok "tofu init configures the s3 backend"
	else
		fail "tofu init failed"
		tofu_run init -input=false -no-color 2>&1 | tail -8 >&2
		return
	fi

	# apply acquires the lock (If-None-Match:* create), writes state, releases it
	if tofu_run apply -auto-approve -input=false -no-color >/dev/null 2>&1; then
		ok "tofu apply writes state (acquires and releases the lock)"
	else
		fail "tofu apply failed"
		tofu_run apply -auto-approve -input=false -no-color 2>&1 | tail -8 >&2
		return
	fi

	out="$(tofu_run state list -no-color 2>/dev/null)"
	assert_contains "$out" "terraform_data.x" "state round-trips through the backend"

	# confirm the write actually landed on the backend, not in a local fallback:
	# read the object off the volume and check it holds the applied value
	state="$(backend_state)"
	assert_contains "$state" "terraform_data" "state object is present on the backend"
	assert_contains "$state" "hello threecchi" "backend state holds the applied value"

	# contention: with a lock already present, acquisition must be refused —
	# the conditional create returns 412, which threecchi's locking depends on
	hold_lock
	err="$(tofu_run apply -auto-approve -input=false -lock-timeout=0s -no-color 2>&1 || true)"
	release_lock
	assert_contains "$err" "state lock" "a held lock blocks apply (conditional-write 412)"

	# once released, apply proceeds again — the lock was a gate, not a wall
	if tofu_run apply -auto-approve -input=false -no-color >/dev/null 2>&1; then
		ok "apply succeeds after the lock is released"
	else
		fail "apply failed after lock release"
	fi

	# real contention: several applies racing at once, the winner holding the
	# lock long enough that the rest must genuinely fail to acquire it
	tofu_concurrent 10 5
}

if [ "${BASH_SOURCE[0]}" = "${0}" ]; then
	tofu_suite
	summary
fi
