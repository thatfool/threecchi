#!/usr/bin/env bash
# Full client-test run: bring the harness up, run the suite, always tear down.
here="$(dirname "${BASH_SOURCE[0]}")"
source "$here/lib.sh"
# each client file defines a <client>_suite function and does not auto-run
# when sourced
source "$here/aws.sh"
source "$here/tofu.sh"
source "$here/rclone.sh"
source "$here/boto3.sh"

trap tear_down EXIT
bring_up
aws_suite
tofu_suite
rclone_suite
boto3_suite
# summary exits nonzero on hard failures (known divergences do not count)
summary
