#!/usr/bin/env bash
# Bring up the harness (network, servers, provisioned keys) and leave it
# running for manual poking. Tear down with down.sh.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
bring_up
log "ready (key $AKID):"
log "  default  $ENDPOINT (HTTP, region-agnostic)"
log "  enforced $ENFORCED_ENDPOINT (region $ENFORCED_REGION enforced)"
log "  tls      $TLS_ENDPOINT (HTTPS, CA at $CA_CERT)"
log "run a suite, or tear down with: clienttest/down.sh"
