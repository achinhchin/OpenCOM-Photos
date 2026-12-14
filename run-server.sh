#!/usr/bin/env bash
# Starts the photo site for ~/.startlist: loads .env literally (bcrypt hashes
# contain '$', so the file is not sourced), then runs the built binary.
# Build first: go build -o bin/opencom-photos .
set -euo pipefail
cd "$(dirname "$0")"
while IFS= read -r line || [[ -n $line ]]; do
    [[ -z $line || $line == \#* || $line != *=* ]] && continue
    export "${line%%=*}=${line#*=}"
done < .env
exec ./bin/opencom-photos
