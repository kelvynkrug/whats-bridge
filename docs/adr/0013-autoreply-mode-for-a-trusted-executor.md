# 13. Autoreply mode for a trusted executor

Status: Accepted

Date: 2026-12-19

## Context

Every send goes through the gate in two steps, and [`agents.md`](../agents.md) asks the agent
to show the draft to a human before the confirm. That is the core safety property of
whats-bridge: an instruction injected in an incoming message cannot make the account send
anything on its own.

One owner runs a support number for a product and wants a bot to answer it by itself,
around the clock, with nobody approving each message. Doing that with the existing routes
would mean an agent calling `/send/draft` and `/send/confirm` back to back with nobody
looking, which breaks the rule of `agents.md` without the daemon knowing, and runs into the
gate limits (10 sends per hour, 40 per day), sized for a person, not for a support line.

The owner's decision (2026-12-19) was to add an explicit automatic mode with limits of its
own, off by default, instead of going around the gate.

## Decision

The daemon gets an autoreply mode, the opposite of the human gate, fenced on every side.

- It is off by default: `WA_AUTOREPLY_ENABLED=true` turns it on, per daemon. Once on, a
  global switch (`whats-bridge auto on|off`, `POST /auto/pause`, `POST /auto/resume`) pauses
  and resumes it, and the paused state is kept in the database across restarts.
- It has a token of its own, `$WA_BRIDGE_HOME/autoreply-token` (mode `600`), created the
  first time the mode is enabled and never equal to the API token. That token is accepted
  only on `POST /auto/reply`; the API token is refused there (`403
  AUTOREPLY_TOKEN_REQUIRED`) and the autoreply token is refused everywhere else, the MCP
  server, the dashboard and `/events` included (`403 AUTOREPLY_TOKEN_NOT_ALLOWED`).
- The caller is a trusted local executor that already decided the text. The language model
  that writes the text never holds this token, and the MCP server has no tool for the mode.
- `POST /auto/reply` sends text only (no media, no mentions, no `urgent`, no `acknowledge`)
  to a person's chat (`@s.whatsapp.net` or `@lid`), and only when the latest message of
  that chat came from the other person within `WA_AUTOREPLY_INBOUND_WINDOW_SECONDS`. It
  never starts a conversation and never sends in quiet hours: a draft with
  `NEVER_CONTACTED` or `QUIET_HOURS` is discarded.
- The mode stays out of a chat a human took over. Any message from the account in that chat
  that the mode did not send (from the phone, the dashboard or another agent) pauses it
  there for `WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES`, counted from that message. The messages
  the mode sent are recorded in `autoreply_messages`, so the rule is derived from the
  stored messages and survives restarts. A chat can also be paused and resumed by hand.
- Its limits are its own: `WA_AUTOREPLY_PER_HOUR`, `WA_AUTOREPLY_PER_DAY` and
  `WA_AUTOREPLY_CHAT_MIN_INTERVAL_SECONDS`. Its sends are marked in `sends.auto_reply`, so
  they do not count in the gate's hourly and daily limits, and the gate's sends do not
  count in its.
- Every reply still goes through the gate, as an internal draft and confirm under the
  agent `autoreply`. It inherits the resolution of the chat, the blocklist, the bubbles,
  the human pacing, one send at a time with the gap between recipients, the per chat
  interval of the gate, the new conversation quota and the audit trail. Only the hourly and
  daily limits of the gate are skipped. A draft of the mode is confirmed only by the mode.
- A pause, a takeover or an automatic pause also holds back the replies still in the
  queue: they are cancelled, and each reply is checked again right before its first
  message. Each message from the other person is answered once
  (`AUTOREPLY_ALREADY_ANSWERED`).
- It pauses itself when sends fail: if at least 5 replies started in the last 10 minutes
  and more than 20% of them failed to send, the mode pauses and says so in the audit
  (`autoreply.paused` with `reason: "send_failures"`) and in the log. A refusal of a policy
  never counts as a failure.
- Every refusal has its own code and an `autoreply.refused` audit event. The audit also
  records `autoreply.sent`, `autoreply.paused`, `autoreply.resumed` and
  `autoreply.takeover`.

### Exception: the owner's chat (2026-12-19)

The support bot needs to ask the owner when it cannot solve something: a request it has no
access for, a decision it should not take alone. That message starts from the bot, with no
message from the owner to answer, so the rule "only answer the person who just wrote"
refuses it (`AUTOREPLY_NOT_INBOUND`, `AUTOREPLY_INBOUND_STALE`,
`AUTOREPLY_ALREADY_ANSWERED`).

`WA_AUTOREPLY_OWNER_JID`, empty by default, names one chat, the owner's own number (a phone
JID or a LID, matched under both addresses of the person). For that chat only, those three
checks are skipped. Everything else still holds: the mode on and not paused, the chat's
pause and takeover, the blocklist, the text rules, text only, the mode's limits, the per chat
intervals, quiet hours and `NEVER_CONTACTED`. Messages to the owner have a limit of their own,
`WA_AUTOREPLY_OWNER_PER_HOUR` (20 by default), counted apart and also inside the mode's
limits. `autoreply.sent` carries `detail.owner: true`.

It is one number, set by the owner in the daemon's configuration, never by the caller,
because it is the only place where the mode writes without being asked. A list, or a flag in
the request, would turn the mode back into a way to start conversations, which is exactly
what the inbound rule prevents. The owner is a person who already talks to the account, and
`NEVER_CONTACTED` still refuses a number that never did. The owner's own messages are
inbound and never a takeover; a message from the account to the owner sent by a human (the
phone, the dashboard) pauses the chat like any other.

### Exception: a reply the owner approved (2026-12-20)

The flow of a consultation is: the person writes, the bot answers "I will check with the
team", asks the owner in the owner's chat, and the owner answers there with a message that
starts with `/admin`. The final answer to the person then finds the chat already answered
and is refused (`AUTOREPLY_NOT_INBOUND`, `AUTOREPLY_ALREADY_ANSWERED`), although the person
is waiting for it.

The consultation itself goes through `POST /auto/reply` to the owner's chat with an
optional `consultForChat`, the client it is about. It is accepted only on a message to the
owner's chat, must be a person's chat and never the owner, and is stored canonical in
`autoreply_consults` in the same transaction as the send.

`POST /auto/reply` takes an optional `ownerApprovalMessageId`. It skips the same three
inbound checks for that one reply only when all of this holds:

- an owner is configured, and the message exists, is in the owner's chat (the same set of
  addresses as above, decided by the canonical chat), came from the owner (not from the
  account), was not deleted nor edited, and its text starts with `/admin`;
- the message is at most `WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES` old (30 by default) and at
  most 5 minutes ahead of the daemon's clock;
- the approval was not used yet. Each `/admin` message releases one reply in total;
- the destination is not the owner's chat, and it is a conversation in progress: the person
  wrote and the mode delivered a message to them in the last
  `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS` (24 by default), so an approval never opens a
  cold contact;
- the owner was consulted about that destination: a consultation with `consultForChat`
  equal to the canonical destination was delivered to the owner in the same window, is not
  answered yet, and the `/admin` came after its delivery. The reply answers it, so one
  consultation releases one reply too.

The executor points at the approval and at the destination, but the destination must be a
client about whom the owner was consulted. A `/admin` the owner wrote about one person
cannot release a reply to another, and an old `/admin` cannot answer a newer question.

Spending the approval and answering the consultation happen in the transaction that
consumes the draft and inserts the send row: both are inserted or updated there, and a
conflict rolls the whole confirm back with `AUTOREPLY_APPROVAL_USED`. There is no
reservation, so a reply refused at any step before that (quiet hours, first contact, a
missing quote, shutdown) leaves the approval untouched, and a crash cannot burn one. The
uses live in `autoreply_approvals` and `autoreply_consults` and survive restarts.

Every other rule still applies, and the reply is audited with `detail.ownerApproval: true`
and the message id. The release comes from a message the owner typed on their own phone,
which the executor cannot forge: it can only point at it. That keeps the human decision
behind the exception, as the gate does for every other send.

## Consequences

- A support bot can answer a number by itself, and the human can take over at any moment
  just by answering from the phone.
- The gate's promise changes for that daemon: with the mode on, a message can leave the
  account without a human approving it. That is why the mode is off by default, takes its
  own token, cannot be reached by the MCP tools, answers only someone who just wrote, and
  has its own limits, an automatic pause and a switch that survives restarts.
- Whoever holds the autoreply token can send text to anyone who wrote to the account in
  the last few minutes, within the limits. The token must stay with the executor, never in
  a prompt, a tool result or a chat.
- The gate's per chat interval (`WA_CHAT_MIN_INTERVAL_SECONDS`, 30 s by default) still
  applies, so the effective gap between two replies in one chat is the larger of it and the
  mode's own interval. The gap between recipients (60 to 90 s by default) also applies, so
  replies to several people queue one after the other.
- WhatsApp's rules are not public. An account that answers many people automatically can
  still be restricted; the limits only keep the volume and the patterns modest.
- The contract grows by six routes (`POST /auto/reply`, `GET /auto`, `POST /auto/pause`,
  `POST /auto/resume`, `POST /auto/chats/:jid/pause`, `POST /auto/chats/:jid/resume`) and
  new error codes. Nothing existing changes, except that `sendsLastHour` in `GET /gate`
  leaves out the mode's sends, as the gate's limit does.
