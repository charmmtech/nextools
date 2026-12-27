#!/usr/bin/env bash
# Moves every service next to this folder to a released nextools version and builds it.
#
#   scripts/update-services.sh v0.0.26             # every service that uses nextools
#   scripts/update-services.sh v0.0.26 tax wallet  # only these
#
# It changes only go.mod and go.sum. It never commits.
set -uo pipefail

version=${1:?usage: update-services.sh VERSION [service...]}
shift
module=github.com/charmmtech/nextools
cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1

if [ $# -eq 0 ]; then
  for mod in */go.mod; do
    dir=${mod%/go.mod}
    if [ "$dir" != nextools ] && grep -q "$module v" "$mod"; then set -- "$@" "$dir"; fi
  done
fi

failed=""
for service in "$@"; do
  if (cd "$service" && GOWORK=off go get "$module@$version" && GOWORK=off go build ./...) >"/tmp/nextools-$service.log" 2>&1; then
    echo "ok    $service"
  else
    echo "FAIL  $service (see /tmp/nextools-$service.log)"
    failed="$failed $service"
  fi
done

if [ -n "$failed" ]; then
  echo "Not updated:$failed"
  exit 1
fi
