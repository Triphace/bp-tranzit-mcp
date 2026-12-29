# Contributing

Please open an issue before you write code.

- Code, comments, commit messages and documentation are in English. `README.hu.md` is a short Hungarian summary; keep it true when the features change.
- Format with `gofmt`. `go vet ./...` and `staticcheck ./...` must be clean.
- Every change in behaviour comes with a test. Tests must not need a key or the network: extend the fake API in `internal/futartest`.
- Never put an API key, or a recorded answer that holds one, into the repository. The real API repeats the key in its answers.
- Never log what people ask or where they are. A network address may be logged only when it goes over its daily limit.
- A change that touches a protection in `docs/operating.md` comes with a test that fails without it.
- Describe changes that users notice under *Unreleased* in `CHANGELOG.md`.

## From a change to a release

1. Work on a short-lived branch and open a pull request. Nothing goes straight to `main`.
2. CI checks format, tests, known vulnerabilities, secrets in the history and the container image. Merge only when it is green.
3. `main` is the reviewed state, not what runs. Merging doesn't update any server: only a version tag can.
4. For a release, a pull request sets `version` in `cmd/bp-tranzit-mcp/main.go` and moves the *Unreleased* notes in `CHANGELOG.md` under the new version.
5. After the merge, tag that commit on `main`:

   ```sh
   git tag -a v1.0.0 -m "1.0.0"
   git push origin v1.0.0
   ```

   The release workflow repeats the checks, makes sure that the commit is on `main` and that the tag is the server's version, and publishes the notes.
6. If the repository's variables name a server, the same workflow then deploys the release to it: **pushing the tag changes what runs**. `docs/operating.md` tells how. Update any other server only from a release, never from a branch. To go back, use the release before it.

## Packages

| Package | Content |
| --- | --- |
| `cmd/bp-tranzit-mcp` | the server |
| `cmd/transit-admin` | the admin pages, a web service of their own |
| `internal/config` | settings from environment variables |
| `internal/futar` | client for BKK's API |
| `internal/transit` | turns API data into answers |
| `internal/mcpserver` | MCP tools and the HTTP server |
| `internal/netaddr` | the network address of a caller |
| `internal/cache`, `internal/quota` | shared answers and the daily limit |
| `internal/crash` | describes a crash without what was asked |
| `internal/admin` | the admin pages: reads the log, shows it |
| `internal/claudelogin` | sign-in with a Claude account |
