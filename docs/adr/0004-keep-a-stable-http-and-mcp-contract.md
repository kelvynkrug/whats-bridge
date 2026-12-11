# 4. Keep a stable HTTP and MCP contract

Status: Accepted

Date: 2026-12-11

## Context

whats-bridge has consumers that are not part of its code: agents configured with its MCP
tools, prompts and instructions that mention tool names and argument names, the dashboard,
and scripts that call the local HTTP API and read its JSON. Many of those setups were
written for an earlier Node.js bridge built on Baileys, whose contract whats-bridge
inherits: 29 HTTP routes, their payloads, the error envelope and codes, the SSE format and
16 MCP tools.

A rewrite is a good moment to redesign an API, and it is also the moment when redesigning
does the most damage: every consumer would have to change at the same time as the daemon
under it, and the old and new implementations could not be compared side by side.

## Decision

whats-bridge treats the original contract as stable:

- the same 29 HTTP routes, methods, query parameters and JSON payloads, field for field;
- the same error envelope `{ "error": { "code", "message", "detail"? } }` and the same codes
  and HTTP statuses;
- the same SSE stream on `/events`;
- the same 16 MCP tools, with the same names, argument names, two-mode pattern and
  descriptions;
- the same environment variable names (`WA_*`), with only four defaults changed so both
  daemons can run side by side ([ADR 0009](0009-run-side-by-side-with-the-earlier-bridge.md));
- the same dashboard, embedded in the binary.

Go specific rules protect the contract: no `omitempty` on contract fields, lists always
encoded as `[]` and never `null`, `editedAt` and `deletedAt` always present. Golden tests
hold responses recorded from the original Node.js implementation on a fixture database and
compare whats-bridge's responses against them, with ids, times and tokens normalized.

Additions are allowed when they are strictly additive (for example a new field in
`/status`). Changes and removals are not.

## Consequences

- Existing agent setups, prompts and scripts keep working. Moving an agent from the Node.js
  bridge to whats-bridge is a configuration change: the binary path, the port and the
  token.
- The original TypeScript MCP shim could be pointed at whats-bridge during development,
  which validated the API before the Go MCP server existed.
- Some quirks are carried over on purpose for compatibility with existing clients, such as
  the `node` field name in `/status`. Cleaning them up later requires a versioned contract
  change and its own ADR.
- Human readable error messages are not part of the contract and may differ.
