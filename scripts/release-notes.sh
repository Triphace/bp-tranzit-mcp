#!/bin/sh
# Prints the part of CHANGELOG.md about one version, such as 0.1.0.
# Fails if there is none, so that nothing is released without notes.
set -eu

cd "$(dirname "$0")/.."

notes=$(awk -v heading="## [$1]" '
	/^## / { found = index($0, heading) == 1; next }
	/^\[[^]]*\]: / { next }
	found { print }
' CHANGELOG.md)

if [ -z "$(printf %s "$notes" | tr -d '[:space:]')" ]; then
	echo "CHANGELOG.md says nothing about version $1" >&2
	exit 1
fi
printf '%s\n' "$notes"
