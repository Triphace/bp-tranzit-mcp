# BP Tranzit

BP Tranzit is an [MCP](https://modelcontextprotocol.io) server that lets AI assistants answer questions about public transport in Budapest and its surroundings, with live data from BKK.

This is an unofficial project. It isn't made, run or endorsed by BKK.

[Magyarul](README.hu.md)

## What it can do

| Tool | Answers |
| --- | --- |
| `find_stops` | Which stops have this name, and which lines serve them? |
| `nearby_stops` | Which stops are around this position? |
| `departures` | When does the next tram leave, and is it late? |
| `plan_trip` | How do I get from one stop to another? |
| `plan_trip_card` | The same, on a card, when the person asks for one |
| `service_alerts` | Are there disruptions, for all lines or for one? |

All tools are read-only. `departures` and `plan_trip` take stop names, so an assistant usually needs one call. Times are Budapest time, and each tells whether it comes from live data or from the timetable.

Each trip of `plan_trip` also comes in lines that are ready to show to a person (`text`, and `summary` in one line): a square in the colour of each line, its name and the stops in bold, and a line of its own only for what needs care, such as a notice of BKK or a tight transfer.

`plan_trip_card` gives the same answer, and clients that support [MCP Apps](https://github.com/modelcontextprotocol/ext-apps) show it as a card: the options closed, side by side on one scale, each counting down to when its vehicle departs, and a button to refresh. A client can't leave out the card of a tool for one call, so the card has a tool of its own, for when the person asks for it. The card loads nothing from the web, and each refresh is one more tool call.

What it can't do: look up street addresses (it asks the assistant to use a stop near one, and to tell which), tickets and prices, and shared bikes.

## Use the public server

Add this address to your assistant as a custom MCP server. It needs no sign-in and no key.

```
https://mcp.bptranzit.hu/mcp
```

[bptranzit.hu](https://bptranzit.hu/en/) shows the steps for ChatGPT, Claude, Gemini, Muse and Grok. For Claude Code:

```sh
claude mcp add --transport http bp-tranzit https://mcp.bptranzit.hu/mcp
```

The server is free and has limits for each caller, so that there is enough for everyone. The [privacy notice](https://bptranzit.hu/en/privacy/) and the [terms of use](https://bptranzit.hu/en/terms/) are for this server. If you need more, run your own.

## Run it yourself

You need [Go](https://go.dev/dl/) 1.26 or later, and a free API key from [opendata.bkk.hu](https://opendata.bkk.hu).

```sh
git clone https://github.com/Triphace/bp-tranzit-mcp
cd bp-tranzit-mcp
go build ./cmd/bp-tranzit-mcp
```

### On your computer

With `-stdio` an MCP client starts the server itself. For Claude Code:

```sh
claude mcp add bp-tranzit --env BKK_API_KEY=your-key -- /path/to/bp-tranzit-mcp -stdio
```

### As a remote server

Without `-stdio` it serves Streamable HTTP at `/mcp`, and a health check at `/health`.

```sh
docker build -t bp-tranzit-mcp .
docker run --rm -p 127.0.0.1:8080:8080 --env-file .env bp-tranzit-mcp
```

This way only your own computer reaches it. [`.env.example`](.env.example) shows what goes into `.env`. The server has no sign-in: anyone who knows its address can use it, and with it your API key's allowance. Read [docs/operating.md](docs/operating.md) before you open it to others.

On Cloud Run, [admin pages](docs/admin.md) can show what the server did, pause it, and send a notice to the people who use it: a separate web service in the same image, with a sign-in.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `BKK_API_KEY` | required | Your key from opendata.bkk.hu. |
| `PORT` | `8080` | Port of the HTTP server. |
| `MCP_PATH` | `/mcp` | Path of the MCP endpoint. A long random path keeps a private server unlisted. |
| `PAUSED` | `false` | `true` answers every call with a notice, and sends nothing to BKK. The admin pages can pause the server too, without a deploy. |
| `DAILY_REQUEST_LIMIT` | `500` | Most requests sent to BKK in a day. This is the server's own limit, not one set by BKK. |
| `FIRESTORE_COLLECTION` | none | On Google Cloud: a collection in Firestore, such as `transit-quota`, that keeps the count for `DAILY_REQUEST_LIMIT`, so that it survives a restart. The server also reads the operator's settings from there, which the [admin pages](docs/admin.md#control) write: a notice, a pause, a lower limit and blocked networks. [docs/operating.md](docs/operating.md) tells how to set it up. |
| `CLIENT_CALLS_PER_DAY` | `200` | Most tool calls from one network address in a day. |
| `CLIENT_CALLS_PER_MINUTE` | `20` | Most tool calls from one network address in a minute. |
| `CLIENT_REQUESTS_PER_MINUTE` | `120` | Most HTTP requests of any kind from one network address in a minute. An address of an assistant's cloud may send ten times as many. |
| `CHATGPT_NETWORKS` | none | Networks that ChatGPT calls from. The two limits for tool calls then hold for each person who uses ChatGPT, not for an address. [docs/operating.md](docs/operating.md#limits-for-the-users-of-assistants) tells where to get the list. |
| `CLAUDE_NETWORKS` | Anthropic's list | Networks that Claude calls from. Claude doesn't tell its users apart, so they share the next two limits. |
| `SHARED_CALLS_PER_DAY` | `3000` | Most tool calls in a day from all people together whom an assistant doesn't tell apart. |
| `SHARED_CALLS_PER_MINUTE` | `60` | The same for a minute. |
| `GROK_CALLS_PER_DAY`, `MUSE_CALLS_PER_DAY`, `GEMINI_CALLS_PER_DAY` | `1000` | Most tool calls in a day from all people together who use Grok, and the same for Muse and for Gemini. The server knows these three only by the name that they send: see [docs/operating.md](docs/operating.md#limits-for-the-users-of-assistants). |
| `GROK_CALLS_PER_MINUTE`, `MUSE_CALLS_PER_MINUTE`, `GEMINI_CALLS_PER_MINUTE` | `30` | The same for a minute. |
| `CHATGPT_PATH` | none | A second path with the same tools, such as `/chatgpt`, for a plugin in ChatGPT. The card names `CHATGPT_CARD_DOMAIN` there, and the assistant is told not to ask for a person's precise GPS location: ChatGPT requires both of a plugin. Other assistants must use `MCP_PATH`: Claude shows an error in place of a card that names a domain. |
| `CHATGPT_CARD_DOMAIN` | none | The website of the plugin, such as `https://example.com`. `CHATGPT_PATH` needs it. |
| `ALLOWED_ORIGINS` | `https://claude.ai,https://chatgpt.com` | Websites whose pages may call the server from a browser. Clients outside a browser don't need this. |
| `BLOCKED_NETWORKS` | none | Networks that get no answer, such as `203.0.113.0/24,2001:db8::/32`. |
| `MEASURE_UNTIL` | none | Last day of a measurement, such as `2027-01-10`. Until then the log holds more about each request: see [Privacy](#privacy). |
| `BEHIND_PROXY` | `false` | `true` if a trusted proxy adds the caller's address to the end of `X-Forwarded-For`, as Cloud Run does. |

Counters are kept in memory. They start again with the server, and each instance has its own. A platform that stops an idle server, as Cloud Run does by default, starts the counts again each time: there many times more requests than the daily limit can go out in a day. With `FIRESTORE_COLLECTION` the count of requests to BKK is kept in Firestore instead, where it survives a restart and all instances share it. The counts for each caller stay in memory either way. With `-stdio` the limits for a caller don't apply.

## How it treats BKK's API

Answers are cached and shared between callers: departures for 30 seconds, alerts for 2 minutes, stops for a day. Trip plans aren't cached. Simultaneous questions about the same stop become one request.

## Privacy

The server writes nothing to disk. With `FIRESTORE_COLLECTION` it keeps one number for each day in Firestore: how many requests it sent to BKK. The operator's settings are there too, and hold nothing about callers except the networks that the operator blocked. In memory it keeps two things. Answers from BKK stay under the stop name that was asked, or the position rounded to about 100 metres, for up to a day and without a link to the caller. Network addresses stay with their counts while a limit needs them, at most until the end of the day. For a person who uses ChatGPT it is a hash of the anonymous id that ChatGPT sends, in place of the address. Both go soon after that time, when the next question comes, or when the server stops.

Answers are shared between callers, and that shows: a quick answer can tell a caller that someone asked about the same stop name or the same area in the last day, or about the departures of the same stop in the last 30 seconds. It doesn't tell who, and for names and areas it doesn't tell when.

It logs the name of the tool, the name of the client, the duration and the outcome of each call, and whether it counted for an address, a person or an assistant. It doesn't log who that was. It doesn't log questions, stops or positions. A network address is logged only when it goes over its daily limit, once a day, so that the operator can block it. How many calls and requests the limits refused is logged as a count, at most once in ten minutes, without addresses. Stops and positions are sent to BKK to get the answer. A website that isn't allowed to call the server is logged by its address on the web, not by the caller's.

With `MEASURE_UNTIL` the log also holds, for every MCP request until the end of that day: the method, the name and version of the client, how many requests to BKK it caused, the limit that refused it, and the names of the headers and `_meta` fields that the client sent. In place of the values of those fields, and of the network address, there is a short mark made with a secret key. It is the same for the same value on one day, so the log can tell how many people and networks called on that day, but not who they are, and not whether they came back on another day. Don't use it on a public server without telling its users.

A hosting platform can keep its own request logs, with network addresses and the path, so also with a secret `MCP_PATH`: turn those off if you run the server for others. [docs/operating.md](docs/operating.md#the-platforms-log-of-requests) tells how on Cloud Run.

## Development

```sh
go test -race ./...
```

The tests use a fake API with made-up answers, so they need no key. See [CONTRIBUTING.md](CONTRIBUTING.md) for the conventions and [CHANGELOG.md](CHANGELOG.md) for the changes.

## Licence

The code is under the [MIT licence](LICENSE).

For third-party acknowledgements and licence information, see [NOTICE](NOTICE).

The data is from BKK, under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/): *Adatok forrása: BKK Zrt., CC BY 4.0*. Every answer holds this text. See the [terms](https://opendata.bkk.hu/data-sources).
