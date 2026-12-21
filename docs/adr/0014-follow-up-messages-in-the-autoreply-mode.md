# 14. Follow-up messages in the autoreply mode

Status: Accepted

Date: 2026-12-21

## Context

The autoreply mode ([ADR 0013](0013-autoreply-mode-for-a-trusted-executor.md)) only answers
the latest message of a person who wrote in the last `WA_AUTOREPLY_INBOUND_WINDOW_SECONDS`
(10 minutes by default). That is the rule that keeps it from starting conversations.

One owner runs a sales bot on the same number as the support bot, and decided (2026-12-21)
that it should also pick a conversation up again by itself in three cases: a lead that did
not answer for 3 days (once), a date the person asked for ("call me on the 5th") and the
10th day of a free trial. None of those has a fresh message to answer, so `POST /auto/reply`
refuses them with `AUTOREPLY_NOT_INBOUND` or `AUTOREPLY_INBOUND_STALE`. Widening the inbound
window would let every reply go out days later, and would not tell a follow-up from a late
answer.

## Decision

The mode gets a second route, `POST /auto/follow-up { chatJid, text }`, with the same
autoreply token and nothing else in the body.

- It is off unless `WA_AUTOREPLY_FOLLOWUP_ENABLED=true`, on top of `WA_AUTOREPLY_ENABLED`.
  Off, it answers `409 AUTOREPLY_FOLLOWUP_DISABLED`.
- It runs every check `POST /auto/reply` starts with, with the same codes: the mode on and
  not paused, a person's chat, the text rules, the blocklist, the chat's own pause and a
  takeover. Then its own rule replaces the inbound rule: never the owner's chat; the person
  wrote in the chat, and their latest message is at most `WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS`
  old (30 by default); the account answered (any message from the account counts, from the
  mode or from a human); the person did not write after the account's latest message (that
  is a reply, for `/auto/reply`); and nothing of the mode is queued for that chat.
- Quiet hours are a refusal of its own, `AUTOREPLY_FOLLOWUP_QUIET_HOURS`, with
  `detail.retryAfterMs` and `detail.endsAt`, because a follow-up is planned and the executor
  should try again when they end, while a reply in quiet hours is simply dropped.
- Its limits are its own and are added to the mode's: at most one follow-up per chat in
  `WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS` (72) and `WA_AUTOREPLY_FOLLOWUP_PER_DAY` (20) in
  all (`RATE_LIMITED` with `followup_chat` and `followup_day`). On top of those, a chat gets
  at most `WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED` (2) follow-ups delivered after the person's
  latest message (`409 AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT`, decided by the owner on
  2026-12-21): the interval alone would let a chat get one every 3 days for the whole
  month, and until then only the executor and its own database held that back. The count
  starts again when the person writes. A follow-up is also a send of
  the mode, so it uses up `WA_AUTOREPLY_PER_HOUR`, `WA_AUTOREPLY_PER_DAY` and the per chat
  intervals, and counts in the automatic pause after failures.
- Each follow-up is recorded in `autoreply_followups` (schema migration 10) in the
  transaction that consumes the draft and inserts the send, like the owner approvals. A
  follow-up that delivered nothing (held back or failed before its first message) does not
  count in its limits, the one of follow-ups without an answer included.
- A reaction is not a message for these rules, on either side: a reaction from the person
  does not count as writing after the answer (and does not reset the count above), and a
  reaction from the account is no answer.
- A follow-up waiting in the queue is held back, like any send of the mode, when the mode or
  the chat is paused or a human takes over, and also when the person writes before its first
  message goes out.
- The audit is the mode's: `autoreply.sent` and `autoreply.refused`, with
  `detail.kind: "followup"`. `GET /auto` gains a `followUp` object with its switch, limits
  and counters, and `whats-bridge auto status` prints them.

The daemon decides only whether a follow-up is allowed. When to send one (3 days without an
answer, the date the person chose, the 10th day of a trial) is the executor's decision, as
the text of a reply is.

## Consequences

- A sales bot can bring back a lead that went quiet without a human, but only someone who
  wrote to the account and was answered, within a month, at most once every 3 days and twice
  in a row without an answer, and never while the person's own message waits for an answer.
- With the switch on, whoever holds the autoreply token can send one message every 72 hours
  to anyone who talked to the account in the last 30 days, within the limits. That is a
  wider reach than the 10 minute window, which is why the switch is separate and off by
  default, and the per chat interval is counted in hours.
- WhatsApp's rules are not public. Messages nobody asked for are the pattern most likely to
  get an account restricted; the limits keep them few, and the owner should keep them so.
- The contract grows by one route, the `AUTOREPLY_FOLLOWUP_*` codes, two `RATE_LIMITED`
  scopes, the `followUp` object of `GET /auto` and `detail.kind` in the audit. The
  autoreply token is now accepted on two routes. Nothing existing changes.
