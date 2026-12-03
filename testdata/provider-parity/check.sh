#!/bin/sh
set -eu
if [ "$(cat greeting.txt)" != "Hello from MugiCrew" ]; then
    echo 'fixture check: expected the new greeting' >&2
    exit 1
fi
