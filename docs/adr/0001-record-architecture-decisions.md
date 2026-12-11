# 1. Record architecture decisions

Status: Accepted

Date: 2026-12-11

## Context

whats-bridge replaces an earlier Node.js bridge built on Baileys, in a different language
and on top of a different WhatsApp library. Many of its choices only make sense next to the
alternatives that were rejected: why Go, why two databases, why the send gate takes a lock,
why some behavior differs from the earlier bridge. Future contributors will ask these questions, and
the answers tend to live in chat logs and in the heads of whoever made the call.

[`docs/architecture.md`](../architecture.md) describes how the system works today. It is not
the right place to keep the reasoning behind each choice, nor the options that lost.

## Decision

We record significant architecture decisions as Architecture Decision Records, using the
lightweight format described by Michael Nygard: Title, Status, Date, Context, Decision,
Consequences.

- One decision per file, in `docs/adr/`, named `NNNN-kebab-case-title.md`, numbered in
  order and never renumbered.
- A new ADR is written when a change adds a dependency, changes a public interface (HTTP
  routes, MCP tools, state directory layout, environment variables), or makes a trade-off
  future contributors should understand.
- An accepted ADR is not rewritten. When a decision changes, a new ADR supersedes it and the
  old one gets its status updated to `Superseded by NNNN`.
- [`README.md`](README.md) in this directory indexes every ADR.

## Consequences

- The reasoning behind the architecture is versioned next to the code and reviewed in the
  same pull requests.
- Writing an ADR adds a small cost to significant changes. That cost is intended.
- `docs/architecture.md` stays focused on the current state and links to ADRs for the why.
