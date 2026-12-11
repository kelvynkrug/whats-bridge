# 11. Let the dashboard confirm sends

Status: Accepted

Date: 2026-12-11

## Context

The send gate asks for two steps: a draft, which a human reads, and a confirm. Until now
the confirm could only come from the agent that created the draft, after it showed the
preview in its own conversation. The dashboard listed pending drafts and could discard
them, but never confirm: `GET /gate` exposes an opaque id (a hash of the confirm token),
and that id was deliberately useless to confirm.

Two things changed that. The dashboard gained an unread inbox where the human answers a
message directly, so it has to create and confirm its own drafts. And approving an agent's
draft meant going back to the agent's conversation, even though the dashboard already
shows the same bubbles, warnings and destination.

The dashboard keeps the API token in the browser. A page that could frame it or script it
would be able to click through a confirm, which is why this was not allowed before.

## Decision

The dashboard can confirm any pending send draft, its own or an agent's.

- A new route, `POST /gate/drafts/:id/confirm`, confirms by the opaque id. It resolves the
  id to the token inside the gate and calls the same `Confirm`, so the blocklist, the
  limits, the quiet hours and the single use of the token are exactly the ones of
  `/send/confirm`. The confirm token still never appears in `/gate`.
- It takes the same `urgent` and `acknowledge` fields. The dashboard only sends them after
  the human ticks the matching checkbox, and the confirm button stays locked until then.
- Edit and delete drafts are refused with `WRONG_DRAFT_ACTION` and stay with the agent.
- The dashboard's own replies use the regular `/send/draft` and `/send/confirm`.
- What the dashboard does on the gate is recorded under the agent `dashboard`, in the audit
  log and in the metrics. Its polling stays out of the metrics, as before.

This is only acceptable with the protections the dashboard already has, and they are now
load bearing: `X-Frame-Options: DENY`, a CSP with `frame-ancestors 'none'` and
`default-src 'self'`, `nosniff`, `no-referrer`, and message content rendered with
`textContent` only. A test asserts the headers on every dashboard response.

## Consequences

- A human can read, answer and approve without leaving the dashboard, with the same
  preview and the same checks an agent goes through.
- The draft id is no longer harmless: whoever holds the API token and reads `/gate` can
  confirm a draft another agent created. The token already allowed drafting and confirming
  any message, so the boundary did not move, but one agent can now approve another's
  draft. The audit log records who confirmed.
- `X-WA-Agent` is declared by the caller, so "confirmed by `dashboard`" is a label, not
  proof that a human clicked.
- The MCP server does not expose the new route: agents keep confirming with their own
  token, after showing the preview to the human.
- Loosening the frame or content security headers of the dashboard now needs a new record.
- The `send.confirmed` audit event of an approval by id carries `draftId` and `draftedBy`,
  so a send an agent drafted and the dashboard approved can be traced to both. An id that
  points to an expired draft is simply not found: the `draft.expired` event is only
  recorded when the token itself is presented.
