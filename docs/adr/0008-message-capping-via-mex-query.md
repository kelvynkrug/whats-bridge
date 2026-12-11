# 8. Message capping via MEX query

Status: Accepted

Date: 2026-12-11

## Context

WhatsApp limits how many new conversations some accounts may start in a cycle and warns the
account as it approaches the limit. Starting conversations in series is also the pattern
most likely to get an account restricted. The send gate uses that information: when the
quota is capped, or at 10% or less remaining (minimum 1), a first contact is refused with
`RATE_LIMITED` and `scope: whatsapp_quota`.

Baileys exposes the server push as a `message-capping.update` event. whatsmeow does not:
the notification is discarded before reaching the application. There is no public API for
the quota.

WhatsApp Web asks for the same information through a MEX (GraphQL over the WhatsApp
socket) query. whatsmeow can send MEX queries through `DangerousInternals().SendMexIQ`.

## Decision

Before confirming a first contact, the gate queries the quota on demand with
`SendMexIQ`, using the query id Baileys uses for `MESSAGE_CAPPING_INFO`
(`24503548349331633`).

- A capped quota, or 10% or less remaining (minimum 1), refuses the send with
  `RATE_LIMITED`, `scope: whatsapp_quota`.
- An active `NotifyAccountReachoutTimelock` (the account is temporarily barred from
  reaching out to new contacts) is a hard block with the same code and scope.
- The query runs before the gate takes its mutex ([ADR 0007](0007-serialize-the-send-gate.md)).
- The client user agent must not be `MACOS`, because `SendMexIQ` fails with it.
- If the query fails, the gate degrades to the local limits only and does not block the
  send. `/status` shows the quota as `unknown`.

## Consequences

- whats-bridge keeps the protection the earlier Node.js bridge had through Baileys' push,
  with fresher data: the answer reflects the moment of the send instead of the last push
  received.
- It depends on an internal query id and an API marked dangerous. WhatsApp can change
  either without notice. When that happens, the check fails open to the local limits, the
  status shows it, and a fix is a constant change plus validation on a real account.
- One extra round trip to WhatsApp per first contact confirm. Ordinary sends to known
  contacts are unaffected.
- The behavior differs from the earlier Node.js bridge and is listed in the architecture
  document's differences section.
