#!/usr/bin/env bash
# haloy stop is asynchronous. A connectivity or authentication error is not proof of a stop.
set -euo pipefail
export NO_COLOR=1
stopped() {
  local status
  status=$(infra/haloy.sh status api 2>&1) || {
    [[ $status == *"not currently deployed or running"* ]]
    return
  }
  grep -Eq 'State: (Stopped|Exited)' <<<"$status"
}
if stopped; then exit 0; fi
infra/haloy.sh stop api
for i in {1..30}; do
  if stopped; then exit 0; fi
  sleep 2
done
echo 'API shutdown could not be verified. Migration aborted.' >&2
exit 1
