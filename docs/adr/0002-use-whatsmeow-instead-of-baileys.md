# 2. Use whatsmeow instead of Baileys

Status: Accepted

Date: 2026-12-11

## Context

An earlier Node.js bridge built on Baileys, a TypeScript implementation of the WhatsApp
Web multi-device protocol, already did what whats-bridge does. Several problems
accumulated with that stack:

- Baileys has announced a long term support phase: from 2027 it moves to maintenance only.
  A project whose whole value depends on staying connected cannot sit on a library that
  will only receive fixes on a best effort basis.
- Its architecture is fragile in ways the Node.js bridge had to work around repeatedly:
  history sync silently dropped unless a callback was set, timestamps arriving as `Long`
  objects, retry handling that depended on the application caching messages, event shapes
  changing between release candidates, and security advisories in the retry path. Each
  major upgrade required a backup of the session and careful validation.
- Replacing only the connection layer would mean running a Go process next to the Node
  daemon, with two runtimes to install, supervise and keep in sync.

whatsmeow (`go.mau.fi/whatsmeow`) implements the same protocol in Go. It has been in
production for years behind the mautrix WhatsApp bridge and other projects, has a
consistent maintainer, stores sessions in SQL through a documented `sqlstore`, and exposes
the protocol at a level that lets us keep the earlier bridge's behavior (history sync
limits, retry store, LID mapping, raw message access).

Alternatives considered:

- **Stay on Baileys** and keep upgrading. Rejected: the maintenance only horizon and the
  history of breaking changes make it the riskiest option over time.
- **Go sidecar with whatsmeow, Node for everything else.** Rejected: two runtimes, an
  internal protocol between them, and twice the operational surface, for no benefit over a
  full rewrite.
- **hypermeow**, a fork of whatsmeow. Rejected: it has a much smaller user base, its changes
  are not reviewed upstream, and protocol fixes reach it later than they reach whatsmeow.
  For a project whose main risk is WhatsApp changing the protocol, following the upstream
  with the most production use is the safer bet.
- **The official WhatsApp Business Platform (Cloud API).** Rejected: it does not give access
  to a personal account's existing conversations, which is the point of the project.

## Decision

whats-bridge is written in Go on top of whatsmeow. whatsmeow is pinned to an exact commit in
`go.mod`. Upgrades are deliberate, made in their own pull request, and validated against a
real paired session before release.

## Consequences

- The whole project moves to Go: one language, one static binary, no Node runtime on the
  user's machine (see [ADR 0003](0003-single-go-binary-with-subcommands.md)).
- Everything the earlier bridge did has to be ported, including the parts tied to Baileys
  internals. Some behaviors differ and are documented: the message capping quota
  ([ADR 0008](0008-message-capping-via-mex-query.md)), offline queue detection, retry
  handling and message unwrapping (see "Differences from the earlier Node.js bridge" in
  [`architecture.md`](../architecture.md#differences-from-the-earlier-nodejs-bridge)).
- Sessions are not portable: a Baileys `auth/` directory cannot be turned into a whatsmeow
  device. Users pair whats-bridge as a new linked device.
- We depend on a library without tagged releases, so pinning by commit and validating each
  bump is mandatory, not optional.
