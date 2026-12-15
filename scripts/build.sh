#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Build the Butler binary. This is the single definition of the compiler
# settings shared by the production image and the development supervisor.
set -eu

output="${1:?usage: scripts/build.sh OUTPUT}"
cd "$(dirname "$0")/.."

version="${VERSION:-dev}"
commit="${COMMIT:-none}"
date="${BUILD_DATE:-unknown}"

export CGO_ENABLED=0
export GOTOOLCHAIN=local

exec go build \
  -trimpath \
  -buildvcs=false \
  -tags goolm \
  -ldflags "-s -w -X main.version=$version -X main.commit=$commit -X main.date=$date" \
  -o "$output" \
  .
