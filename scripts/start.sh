#!/bin/sh
set -eu
cd "$(dirname "$0")"
if [ ! -f gateway.json ]; then
    ./gateway -setup
fi
exec ./gateway -config gateway.json
