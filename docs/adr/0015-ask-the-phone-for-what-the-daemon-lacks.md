# 15. Ask the phone for what the daemon lacks

Status: Accepted

Date: 2026-12-21

## Context

The daemon only had what WhatsApp pushed to it. Messages older than the history received at
pairing were out of reach, and media that left the WhatsApp servers before being downloaded
was reported as lost, although the phone usually still has both. The protocol lets a linked
device ask the phone for them. The answer arrives later, as an event, and never comes when
the phone is off.

## Decision

- `POST /chats/:jid/history { count? }` and the tool `wa_fetch_history` ask for up to 50
  messages older than the oldest one stored in one chat. The route waits up to 45 seconds
  and answers how many were imported, not the messages. A late answer is still stored.
- One history request runs at a time, and there is no route to copy every chat.
- These messages ignore `WA_HISTORY_DAYS`, even at `0`: that setting limits what is imported
  without being asked. Message retention still applies to them.
- When a download fails because the media expired, the daemon asks the phone to upload it
  again and waits up to 30 seconds. There is no new route: `MEDIA_EXPIRED` now means that
  the phone could not help either.
- When a message arrives without content, or cannot be decrypted, the daemon asks the phone
  for it. After a minute without an answer, `GET /events` publishes a `missing` event, so a
  bot can tell its owner instead of staying silent. A late answer is still a normal message.

None of them needs the send gate, because nothing reaches another person.

## Consequences

- The contract grows by one route and one tool, both additive
  ([ADR 0004](0004-keep-a-stable-http-and-mcp-contract.md)).
- `POST /media/:messageId` may take 30 seconds longer on expired media.
- An agent can read further back than before. `docs/agents.md` tells it to do so only when
  the human asked for something that old.
- The wait for a message without content is not persisted: a restart within the minute, or a
  consumer that was not connected to `/events`, misses the `missing` event.
- Going back is relative to the oldest stored message, so a chat without any stored message
  cannot be fetched.
