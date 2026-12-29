#!/bin/bash
# Puts an image on Cloud Run: first without traffic, then with all of it, and
# back to the revision before if the server doesn't answer as it should.
#
#	PROJECT=… REGION=… SERVICE=… scripts/deploy.sh IMAGE VERSION
#
# The settings of the service stay as they are. The output never holds the
# server's address, because its path can be a secret and logs can be public.
set -euo pipefail

image=$1
version=$2
tag=next # of the revision that is being tried
pause=${PAUSE:-5}

fail() {
	echo "$*" >&2
	exit 1
}

run() { # gcloud run, quiet when it works
	local out
	if ! out=$(gcloud run "$@" --project "$PROJECT" --region "$REGION" --quiet 2>&1); then
		printf '%s\n' "$out" | sed -E 's#(https?://)?[A-Za-z0-9.-]+\.run\.app[^[:space:]]*#(address)#g' >&2
		return 1
	fi
}

field() { # a value from the description of the service
	local json
	json=$(gcloud run services describe "$SERVICE" --project "$PROJECT" --region "$REGION" --format json 2>/dev/null) ||
		fail "can't read the service"
	jq -r --arg tag "$tag" "$1" <<<"$json"
}

hide() { # keeps a value out of the log of GitHub Actions
	if [ -n "${GITHUB_ACTIONS:-}" ] && [ -n "$1" ]; then echo "::add-mask::$1"; fi
}

healthy() { # whether the server at an address runs the new version
	local got i
	for i in 1 2 3 4 5 6; do
		got=$(curl --silent --max-time 20 "$1/health" 2>/dev/null | jq -r '.version? // empty' 2>/dev/null) || got=
		if [ "$got" = "$version" ]; then return 0; fi
		if [ "$i" -lt 6 ]; then sleep "$pause"; fi
	done
	echo "the health check gave version '${got:0:20}', not '$version'" >&2
	return 1
}

finds_stops() { # whether a tool gets an answer from BKK. It is one call of the day.
	local got
	got=$(curl --silent --max-time 40 --user-agent acceptance-test/1 \
		--header 'Content-Type: application/json' --header 'Accept: application/json, text/event-stream' \
		--data '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"find_stops","arguments":{"query":"Széll Kálmán tér"}}}' \
		"$1$path" 2>/dev/null) || got=
	if jq -e '.result.structuredContent.stops | length > 0' <<<"$got" >/dev/null 2>&1; then return 0; fi
	echo "find_stops gave no stops" >&2
	return 1
}

address=$(field .status.url)
hide "${address#https://}"
path=$(field '[.spec.template.spec.containers[0].env[]? | select(.name == "MCP_PATH") | .value][0] // "/mcp"')
if [ "$path" != /mcp ]; then hide "$path"; fi

before=$(field '[.status.traffic[] | select((.percent // 0) > 0)] | if length == 1 then .[0].revisionName else "" end')
[ -n "$before" ] || fail "traffic is split between revisions: finish or undo that first"
echo "Now: $before"

run deploy "$SERVICE" --image "$image" --no-traffic --tag "$tag" ||
	fail "the new revision didn't start. Traffic is still on $before."
new=$(field .status.latestCreatedRevisionName)
trial=$(field '[.status.traffic[] | select(.tag == $tag) | .url][0] // ""')
[ "$new" != "$before" ] && [ -n "$trial" ] || fail "there is no new revision to try. Traffic is still on $before."
echo "Trying without traffic: $new"
healthy "$trial" && finds_stops "$trial" || fail "$new failed its trial. Traffic is still on $before."

# Traffic follows the latest revision, so that a changed setting, such as PAUSED,
# takes effect at once. Nobody else may have made a newer one meanwhile.
[ "$(field .status.latestCreatedRevisionName)" = "$new" ] || fail "someone else changed the service. Traffic wasn't moved."
if run services update-traffic "$SERVICE" --to-latest && healthy "$address"; then
	run services update-traffic "$SERVICE" --remove-tags "$tag" || echo "the tag '$tag' is still on $new" >&2
	echo "Live: $new, version $version"
	echo "To go back: gcloud run services update-traffic $SERVICE --region $REGION --to-revisions $before=100"
	exit 0
fi
run services update-traffic "$SERVICE" --to-revisions "$before=100" ||
	fail "$new isn't well, and going back to $before FAILED. Do it by hand now."
fail "$new wasn't well with traffic. Traffic is back on $before."
