# Changelog

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org).

## [Unreleased]

### Changed

- The server describes itself more precisely.
- On the path for ChatGPT (`CHATGPT_PATH`), the instructions and the tools that take a position ask the assistant not to request the precise GPS location of a person, as OpenAI requires of plugins. The tools work as before, and the other path stays the same.

## [1.0.1] - 2026-12-31

### Added

- The log tells how many calls and requests to BKK each assistant used up on a day, and how often a limit refused it, as sums (`use of the day`). The line about a start has the daily limits.
- The admin pages have a page about the limits: what each assistant used up today and on the days before, next to its daily limit.

### Changed

- The admin pages read the parts of a long log at the same time, and show what they could read if it takes too long. The control page, which pauses the server, no longer waits for the log.

## [1.0.0] - 2026-12-29

The first public release. The public server is at `https://mcp.bptranzit.hu/mcp`, and [bptranzit.hu](https://bptranzit.hu/en/) tells how to add it to an assistant.
