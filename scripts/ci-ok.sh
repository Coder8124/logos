#!/usr/bin/env bash
#
# Did every job `ci ok` waits for pass? It is the only check main requires, and
# a release publishes on it.
#
#   NEEDS='${{ toJSON(needs) }}' EVENT=pull_request scripts/ci-ok.sh
#
# Only `success` passes. The gate used to look for `failure` or `cancelled`, and
# for 0.5.12 two macOS jobs were cancelled without ever getting a machine while
# it printed "every job passed": a list of bad results has to name every one
# GitHub can report, and it did not.
set -euo pipefail

# `commits` reads a pull request's own commits, so it is skipped on every other
# event, and only there is a skip expected.
bad=$(jq -r --arg event "${EVENT:?}" '
  if type != "object" or length == 0 then "no jobs reported" else
    to_entries[]
    | select(.value.result != "success")
    | select((.key == "commits" and .value.result == "skipped" and $event != "pull_request") | not)
    | "\(.key): \(.value.result // "" | if . == "" then "no result" else . end)"
  end' <<<"${NEEDS:?}")

if [ -n "$bad" ]; then
  echo "not every job passed:"
  echo "$bad"
  exit 1
fi
echo "every job passed ($(jq length <<<"$NEEDS") jobs)"
