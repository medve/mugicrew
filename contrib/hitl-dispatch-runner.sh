#!/bin/sh
# Usage: sh hitl-dispatch-runner.sh QUEUE HANDOFFS LOCK DISPATCHER
# Run from the campaign workspace. A later handoff can wake a drained queue.
set -eu
queue=${1:?queue file required}
handoffs=${2:?handoff file required}
lock=${3:?admission lock required}
dispatcher=${4:?dispatcher script required}
while :; do
  if ! jq -e '.complete == true' "$queue" >/dev/null ||
     { [ -f "$handoffs" ] && jq -e 'any(.[]; (.sentAt == null) and (.menuChoice == null or .inputAt == null))' "$handoffs" >/dev/null; }; then
    flock --close -w 3 "$lock" node "$dispatcher" || true
  fi
  sleep 20
done
