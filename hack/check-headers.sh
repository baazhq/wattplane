#!/usr/bin/env bash
# Checks that every Go file opens with the licence and the copyright line.
# Generated files under gen/ are left as they are.
#
#   hack/check-headers.sh          part of make lint
#   hack/check-headers.sh -fix     writes the two lines where they are missing
set -euo pipefail

cd "$(dirname "$0")/.."

SPDX='// SPDX-License-Identifier: AGPL-3.0-only'
COPYRIGHT='// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting'

missing=0
while IFS= read -r file; do
  if [[ "$(sed -n 1p "${file}")" == "${SPDX}" && "$(sed -n 2p "${file}")" == "${COPYRIGHT}" ]]; then
    continue
  fi
  if [[ "${1:-}" == "-fix" ]]; then
    { printf '%s\n%s\n\n' "${SPDX}" "${COPYRIGHT}"; cat "${file}"; } >"${file}.tmp"
    mv "${file}.tmp" "${file}"
  else
    echo "check-headers: ${file} does not open with the licence and the copyright line" >&2
    missing=1
  fi
done < <(find . -name '*.go' -not -path './gen/*' -not -path './.git/*' -not -path './out/*' | sort)

if [[ "${missing}" -ne 0 ]]; then
  echo "check-headers: run hack/check-headers.sh -fix" >&2
  exit 1
fi
