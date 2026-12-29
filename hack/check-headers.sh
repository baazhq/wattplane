#!/usr/bin/env bash
# Checks that every source file opens with its licence and the copyright
# line, and that the three Apache-2.0 folders hold their LICENSE.
#
#   .go outside gen/ and examples/     AGPL-3.0-only
#   .proto                             Apache-2.0
#   .go under gen/                     Apache-2.0
#   .go and .py under examples/        Apache-2.0; in a script the two lines
#                                      may follow the #! line
#
# A Go file under gen/ or examples/ may import no package of WattPlane
# outside gen/: those are AGPL, and the three folders are built into
# software that is not.
#
# LICENSING.md says which licence covers which folder. Files that
# .gitignore names are skipped.
#
#   hack/check-headers.sh          part of make lint
#   hack/check-headers.sh -fix     writes the two lines into files written
#                                  by hand; for gen/ it says to run make proto
set -euo pipefail

cd "$(dirname "$0")/.."

FIX="${1:-}"
OWNER='Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting'
APACHE_FOLDERS=(proto gen examples)

# licence_of FILE prints the licence the file must name.
licence_of() {
  case "$1" in
    proto/* | gen/* | examples/*) echo 'Apache-2.0' ;;
    *) echo 'AGPL-3.0-only' ;;
  esac
}

# comment_of FILE prints what starts a comment line in the file.
comment_of() {
  case "$1" in
    *.py) echo '#' ;;
    *) echo '//' ;;
  esac
}

# files prints every file to check, one a line: tracked or new, and not
# ignored. Outside a git checkout it falls back to find.
files() {
  if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    git ls-files --cached --others --exclude-standard -- '*.go' '*.proto' 'examples/*.py'
  else
    find . \( -name '*.go' -o -name '*.proto' -o -path './examples/*' -name '*.py' \) \
      -not -path './.git/*' -not -path './out/*' -not -path './bin/*' | sed 's|^\./||'
  fi | sort -u
}

missing=0
regenerate=0

for folder in "${APACHE_FOLDERS[@]}"; do
  if [[ ! -f "${folder}/LICENSE" ]]; then
    echo "check-headers: ${folder}/LICENSE is not there: the folder is Apache-2.0 and holds the licence's text" >&2
    missing=1
  fi
done

MODULE="$(sed -n 's/^module //p' go.mod)"

while IFS= read -r file; do
  [[ -f "${file}" ]] || continue
  if [[ "${file}" == *.go && ("${file}" == gen/* || "${file}" == examples/*) ]]; then
    if grep -n "\"${MODULE}/" "${file}" | grep -v "\"${MODULE}/gen/" >&2; then
      echo "check-headers: ${file} imports a package of WattPlane outside gen/, which is AGPL-3.0-only" >&2
      missing=1
    fi
  fi
  c="$(comment_of "${file}")"
  spdx="${c} SPDX-License-Identifier: $(licence_of "${file}")"
  copyright="${c} ${OWNER}"

  first=1
  if [[ "${file}" == *.py && "$(sed -n 1p "${file}")" == '#!'* ]]; then
    first=2
  fi
  if [[ "$(sed -n "${first}p" "${file}")" == "${spdx}" && "$(sed -n "$((first + 1))p" "${file}")" == "${copyright}" ]]; then
    continue
  fi

  if [[ "${FIX}" != "-fix" ]]; then
    echo "check-headers: ${file} does not open with \"${spdx}\" and the copyright line" >&2
    missing=1
    continue
  fi
  if [[ "${file}" == gen/* ]]; then
    echo "check-headers: ${file} is generated: put the two lines above \"syntax\" in its .proto file and run make proto" >&2
    regenerate=1
    continue
  fi
  {
    if [[ "${first}" -eq 2 ]]; then
      sed -n 1p "${file}"
    fi
    printf '%s\n%s\n\n' "${spdx}" "${copyright}"
    sed -n "${first},\$p" "${file}"
  } >"${file}.tmp"
  # Keep the file's mode: a script stays a script.
  chmod --reference="${file}" "${file}.tmp" 2>/dev/null || true
  mv "${file}.tmp" "${file}"
done < <(files)

if [[ "${missing}" -ne 0 ]]; then
  echo "check-headers: run hack/check-headers.sh -fix" >&2
  exit 1
fi
if [[ "${regenerate}" -ne 0 ]]; then
  exit 1
fi
