# Running the server for others

The server has no sign-in, so it can't know who calls it. It is built so that abuse costs little and harms nobody else for long, not so that abuse is impossible.

## What is protected, and how

| Risk | Protection |
| --- | --- |
| Someone uses up the API key's allowance | Daily limit for all requests to BKK, shared cache, at most 4 requests a second after a burst of 20. |
| BKK is down, and requests that fail use up the day | After two failures in a row, requests of that kind pause for 15 seconds, and then one tries if BKK is back. When BKK asks for fewer requests, all pause. |
| One caller takes everything | Limits by minute and by day for each network address, for each person who uses ChatGPT, and for all users of Claude, of Grok, of Muse and of Gemini together. A caller can't pick another address by sending headers, can't pick an id outside ChatGPT's networks, and can't reset the count by using many. Of one IPv6 /48 network, 32 callers have limits of their own and the rest share those of one. |
| A caller learns where others are | `nearby_stops` rounds a position to about 100 metres before it sends it to BKK or keeps it. A trip needs the exact position: BKK gets it, and the server doesn't keep it. Lists of stops don't say when they were fetched. |
| One request asks for a lot of work | Bodies over 64 KB and batches are refused. Texts, times, distances and list lengths have limits. |
| A website makes its visitors' browsers call the server | Requests from pages that aren't in `ALLOWED_ORIGINS` are refused. |
| The API key leaks | It is read from the environment and sent only to BKK. Errors and logs never hold it, and redirects aren't followed. |
| A key gets into the repository | CI scans every change and the whole history for secrets. |
| A crash or a flood of memory stops the service | Crashes in a tool are caught. Caches, counters and answers from BKK have a maximum size. |
| Harmful text in an alert or a name | HTML, invisible characters and unusual links are removed. Assistants are told to treat names and alerts as information. |
| Someone changes or deletes data | There is nothing to change: all tools only read, and the server keeps only copies of BKK's answers, in memory. |
| The tools' descriptions change unnoticed, and mislead assistants | A test compares them with a reviewed copy. |
| A flawed dependency gets in | Actions and base images are pinned, and every change is checked for known vulnerabilities. |

## What it can't prevent

- **Limits for each person in every assistant.** Hosted assistants call from their own cloud. Only ChatGPT tells its users apart. One person can use up what all users of Claude, of Grok, of Muse or of Gemini have for the day, but not what is left for others. In other assistants the limits hold for an address of their cloud, which many people can share.
- **Clients that call themselves Grok, Muse or Gemini.** The server knows these three only by the name that they send, and any client can send it. It then takes calls from the users of that assistant, but gets no more than they have together.
- **Banning a person.** Only an address or a network can be blocked, and blocking the cloud of an assistant blocks all its users.
- **A determined attacker with many addresses.** They can use up the day's requests. The tools then stop until midnight, but the key and the costs stay within their limits. The server counts at most 100,000 addresses apart. With more than that, new addresses share the limits of one until midnight. This doesn't touch the people who use ChatGPT or Claude, and the users of Grok, of Muse and of Gemini then share limits apart from the rest.
- **Someone building on your server.** They look like any other caller.
- **Counts in memory that survive a restart.** Where the platform stops an idle server and starts it again for the next call, as Cloud Run does by default, every start counts from zero. A caller then gets more than `CLIENT_CALLS_PER_DAY`. Without `FIRESTORE_COLLECTION` the same goes for `DAILY_REQUEST_LIMIT`: one caller who waits for the server to stop, again and again, can send BKK many times the limit in a day. The limits by minute, the cache and the spending limit hold either way. This is fine while you test alone. Before you serve the public, set `FIRESTORE_COLLECTION`.
- **That shared answers show.** A quick answer can tell a caller that someone asked about the same stop name or the same area of about 100 metres in the last day, and the `as_of` of a departure board that someone asked about the same stop in the last 30 seconds. It doesn't tell who.

## Before you open it

- Run a release, not a branch: its checks have passed, and you can go back to the one before.
- Keep the key in a secret store, and give the server an account that can read this one secret and nothing else.
- Run one instance. The counts for each address are in memory, and this also bounds the cost.
- Keep the count for `DAILY_REQUEST_LIMIT` in Firestore. Create the default database of the project in Native mode, give the server's account the role `roles/datastore.user`, and set `FIRESTORE_COLLECTION` to a name such as `transit-quota`. Each day gets a document there with one number. Then try it: after the server has stopped and started, `api_requests_today` in the log must go on where it was.
- Behind a proxy, set `BEHIND_PROXY=true`. Without it all callers count as one. Never set it without a proxy, because callers could then choose their address. Then try it: calls from two networks must be counted apart.
- Set a spending limit at your hosting provider that stops the service, not only one that sends an email.
- Get an email when the log has a warning or an error. Nobody reads logs every day. The [admin pages](admin.md) show them too, to the one person who may sign in.
- Check what your hosting platform logs. Its request logs can hold network addresses and the path, so also a secret `MCP_PATH`. [Turn them off](#the-platforms-log-of-requests) if you tell people that you don't keep their addresses.
- Set `CHATGPT_NETWORKS`, or the users of ChatGPT share the limits of an address.
- Ask BKK before you serve the public with one key. An unusual load can get the key restricted.
- Leave `MEASURE_UNTIL` empty. It is for tests, or for a public server that tells its users about it.
- While you test alone, set `MCP_PATH` to a long random path, and don't publish it.

## Limits for the users of assistants

A call from ChatGPT's networks counts for the person: ChatGPT sends an anonymous id, `openai/subject`, [for this purpose](https://developers.openai.com/apps-sdk/reference). `CLIENT_CALLS_PER_DAY` and `CLIENT_CALLS_PER_MINUTE` hold for each. Claude sends nothing that tells people apart, so its users share `SHARED_CALLS_PER_DAY` and `SHARED_CALLS_PER_MINUTE`. Calls from ChatGPT's networks without an id share the same amounts, apart from Claude.

The users of Grok share `GROK_CALLS_PER_DAY` and `GROK_CALLS_PER_MINUTE`, those of Muse `MUSE_CALLS_PER_DAY` and `MUSE_CALLS_PER_MINUTE`, and those of Gemini `GEMINI_CALLS_PER_DAY` and `GEMINI_CALLS_PER_MINUTE`. We know of nothing in their calls that tells people apart, and of no list of the networks that they call from, so the server goes by the start of the `User-Agent`, as seen in a few calls on 2026-12-28 (Gemini: 2026-12-29):

| Assistant | `User-Agent` | Addresses | Without limits of its own |
| --- | --- | --- | --- |
| Grok | `grok-connectors-manager` | all calls had the same one | all its users would share the limits of one address |
| Muse | `Python-urllib`, the name of Python's own HTTP client | nearly every request had another one | the limits would never stop it |
| Gemini | `Google` | not known: the log doesn't tell | its users would share the limits of an address, if they share one |

Gemini draws no card. When it calls `plan_trip_card`, the answer asks it to show the trips as text.

For a call with the name of Muse the limits of the address hold too, so that one Python script can't use up what Muse has. If an assistant changes its name, its calls count for their address again: look at `client` and `counted_as` in the log now and then. All other calls count for their address.

Leave room for others when an assistant uses up its share. A call takes about 1.2 requests to BKK, so the default of 3,000 calls is about 3,500 requests, 70% of a `DAILY_REQUEST_LIMIT` of 5,000, and 1,000 calls for Grok, Muse or Gemini about 25%. A trip from a stop given by its name takes one more. If every call were such a trip, that would be about 6,600 requests, so look at `api_requests_today` in the log. If all of them use up their share on the same day, `DAILY_REQUEST_LIMIT` stops everyone before that. With a lower limit, set `SHARED_CALLS_PER_DAY` lower too, and keep `SHARED_CALLS_PER_MINUTE` at 60 at most: the server sends BKK about 240 requests a minute, and a trip can take four.

Only the network proves where a call is from. For ChatGPT and Claude it is known. OpenAI [publishes ChatGPT's networks](https://developers.openai.com/api/docs/guides/ip-addresses), and they change, so look at the list every month:

```sh
networks=$(curl -fsS https://openai.com/chatgpt-connectors.json | jq -r '[.prefixes[] | .ipv4Prefix // .ipv6Prefix] | join(",")')
echo "$networks" # look at it before you use it
gcloud run services update bp-tranzit-mcp --update-env-vars "^@^CHATGPT_NETWORKS=$networks"
```

`counted_as` in the log tells for what each call counted. If calls of the client `openai-mcp` count for an `address`, the list is old, or something only calls itself ChatGPT. The server goes on: those calls have the limits of an address. The networks of Claude are in the code, and [change only with notice](https://platform.claude.com/docs/en/api/ip-addresses).

The log also has what each assistant used up (`use of the day`): calls, requests to BKK (`bkk_requests`) and what a limit refused (`refusals`). There is at most one such line in 10 minutes, one more when the day is over and one when the server stops. Each has the counts since the line before, so the lines of a day add up. They have no number for a person. `other` is everyone who calls from no known assistant. The [admin pages](admin.md) show them next to the limits.

With the list, the log also has the number of people who called from ChatGPT on a day (`people of the day`). If you tell people what you use their data for, tell them that the anonymous id is counted too, not only limited.

## The platform's log of requests

Cloud Run writes a line for every request with the caller's network address and the path. The server and the admin pages don't need these lines. To keep them out of the log, for all services of the project:

1. See what is there. Logs must go to the `_Default` bucket only, and its `retentionDays` is how long lines are kept:

   ```sh
   gcloud logging sinks list
   gcloud logging buckets describe _Default --location=global
   ```

2. Stop the lines:

   ```sh
   gcloud logging sinks update _Default \
     --add-exclusion='name=no-request-log,description=Holds network addresses,filter=log_id("run.googleapis.com/requests")'
   ```

3. Try it. Call a tool, wait five minutes, and look for lines since then. The first command must give nothing, the second the call:

   ```sh
   gcloud logging read 'log_id("run.googleapis.com/requests")' --freshness=4m --limit=1
   gcloud logging read 'log_id("run.googleapis.com/stderr") AND jsonPayload.msg="tool call"' --freshness=10m --limit=1
   ```

4. Lines from before stay until their time is over. This deletes them at once, **for good**:

   ```sh
   gcloud logging logs delete run.googleapis.com%2Frequests
   ```

To have the lines again: `gcloud logging sinks update _Default --remove-exclusions=no-request-log`. That brings back new lines, not those that were left out.

Without them nobody can look up which address sent a request. The server's own log still has an address that went over its daily limit. Do what needs addresses first, such as checking that ChatGPT's calls come from `CHATGPT_NETWORKS`.

Cloud Run also [samples requests for Cloud Trace](https://docs.cloud.google.com/run/docs/trace). If the Cloud Trace API is on in the project, look at what a trace holds before you promise anything about it.

## Deploying releases from GitHub

The release workflow can put each new version tag on Cloud Run. The repository holds no key for that: Google Cloud accepts the identity that GitHub gives to this workflow, and only when it runs for a version tag of this repository.

What happens after the checks and the release, in `scripts/deploy.sh`:

1. The image is built and stored under the version, and a new revision starts **without traffic**. The settings of the service stay as they are.
2. The new revision must report the new version at `/health`, and `find_stops` must give stops. That is one call with the API key, and it counts for the day.
3. All traffic moves to it. If it then doesn't report the new version, the traffic goes back to the revision before.

A deploy that fails before step 3 changes nothing for callers. The log of the workflow never holds the address of the server or the id of the project.

To set it up, once:

- Create the service, and the Artifact Registry repository `server` for Docker images in the same region, by hand.
- Create a service account `github-deploy` with these roles and no others: `roles/run.developer` on the service, `roles/artifactregistry.writer` on the repository `server`, and `roles/iam.serviceAccountUser` on the account that the server runs as. It can then read the settings of the service, so also `MCP_PATH`, but not the API key if that is in Secret Manager.
- Create a workload identity pool with an OIDC provider for `https://token.actions.githubusercontent.com`. Map `google.subject` to `assertion.sub` and `attribute.repository_id` to `assertion.repository_id`, and set a condition on the numeric ids of the repository and its owner, `assertion.event_name == 'push'`, `assertion.ref_type == 'tag'`, and a `workflow_ref` that starts with `OWNER/REPOSITORY/.github/workflows/release.yml@refs/tags/v`. Names can be taken over by others, ids can't.
- Let the pool's identities with that `repository_id` act as `github-deploy`, with `roles/iam.workloadIdentityUser`.
- Set the repository's secret `DEPLOY_PROJECT` with the id of the project, and the secret `DEPLOY_IDENTITY_PROVIDER` with the full name of the provider. Neither is a key, but the logs of a public repository are public, and the provider's name holds the project's number, which can be part of the server's address. Then set the variable `DEPLOY_REGION`, which turns the deploy on.

To turn it off, delete `DEPLOY_REGION`. Anyone who can push a version tag to the repository can deploy, so give nobody else write access, and protect the tags when the repository's plan allows it.

## When something goes wrong

| What you see | What to do |
| --- | --- |
| `caller over the daily limit` in the log, again and again | Block the `network` on the control page of the [admin pages](admin.md#control), or add it to `BLOCKED_NETWORKS`. Check first that it isn't the cloud of an assistant. |
| `shared limit reached` in the log | The users of the `assistant` in this line used up their calls for the day together, and get no answers until midnight. Many calls spread over the day are popularity: raise `SHARED_CALLS_PER_DAY`, `GROK_CALLS_PER_DAY`, `MUSE_CALLS_PER_DAY` or `GEMINI_CALLS_PER_DAY`. A burst is probably one person or script. |
| `refused by a limit` in the log | Callers went over the limits for a caller, as often as the counts say. A few are normal. If there are many, look for `caller over the daily limit` with the address, and raise the limits only if the callers are people. |
| `daily limit reached` in the log | Find out if it is popularity or abuse. Raise `DAILY_REQUEST_LIMIT` only for the first. |
| `the count of the day wasn't kept` in the log | Firestore can't be reached, or refuses the server's account: the error tells which. The server goes on with the count in its memory, as it does without Firestore, and hands in what was missed when Firestore answers again. |
| `the settings can't be read` in the log | The server can't read what the control page of the admin pages stored: Firestore can't be reached, or the document isn't what the page writes. The server goes on with the last settings that it read. If the error stays, save the settings again on the control page. |
| BKK's API is down, or its data is wrong | On the control page, let the server run with a notice, or pause it with a message. Callers get your message with the next call, half a minute later at most. |
| A deploy failed | Callers still get the revision before, but the settings now name the new image, and traffic no longer follows the latest revision. Fix it with a new release. Before you change a setting without one, give the service the image of the revision before, and after the change send the traffic to the latest revision. |
| A new version misbehaves later | Send the traffic to the revision before: the end of the deploy's log has the command. |
| Anything you don't understand | Pause the server on the control page of the admin pages, or set `PAUSED=true`. The tools answer that the server is paused, and BKK gets no requests. |
| The key may have leaked | Set `PAUSED=true`, delete the key at opendata.bkk.hu, and ask for a new one. |

## What this follows

- [MCP specification](https://modelcontextprotocol.io/specification/2026-07-28/server/tools#security-considerations): servers must validate inputs, limit calls and clean outputs, and [must check the `Origin` header](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http#security-%26-endpoint).
- [OWASP MCP Security Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/MCP_Security_Cheat_Sheet.html). One advice is left out on purpose: it asks to log every call with its parameters. Here they tell where someone is going, so they aren't logged.
