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
source "$here/curl.sh"

trap tear_down EXIT
bring_up
# main suites run against the default HTTP, region-agnostic server
aws_suite
tofu_suite
rclone_suite
boto3_suite
curl_suite
# focused scenarios on the dedicated servers
aws_enforced_suite   # region mismatch rejected once a region is configured
aws_tls_suite        # botocore over CA-trusted HTTPS
rclone_tls_suite     # Go TLS stack over CA-trusted HTTPS
# summary exits nonzero on hard failures (known divergences do not count)
summary
