#!/usr/bin/env bash
# Bring up the harness (network, server, provisioned key) and leave it
# running for manual poking. Tear down with down.sh.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
bring_up
log "ready: endpoint $ENDPOINT (virtual hosted), key $AKID"
log "run a suite, or tear down with: clienttest/down.sh"
