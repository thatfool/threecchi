#!/usr/bin/env bash
# Tear down the harness: server container, volume, network.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
tear_down
