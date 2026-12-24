# HTTP API reference

The whats-bridge daemon exposes a local HTTP API. The MCP server (`whats-bridge mcp`), the
dashboard and the CLI are all clients of it, and so can your own scripts and integrations.

The API keeps the original contract of the earlier Node.js bridge built on Baileys: same
routes, same payloads, same error codes
([ADR 0004](adr/0004-keep-a-stable-http-and-mcp-contract.md)). A client written for the
earlier bridge works against whats-bridge by changing the port (default `7790`) and the
token.

For how the daemon works internally, see [`architecture.md`](architecture.md).

## Basics

### Address

The daemon listens on `127.0.0.1` only, on `WA_BRIDGE_PORT` (default `7790`). It never binds
to another interface. If you need remote access, put an authenticated tunnel or reverse
proxy in front of it; do not change the bind address.

### Authentication

Every route requires a Bearer token, except `GET /health` and the static dashboard shell
under `/dashboard`:

```http
GET /chats HTTP/1.1
Host: 127.0.0.1:7790
Authorization: Bearer <token>
```

The token is generated on first boot in `$WA_BRIDGE_HOME/token` (mode `600`), or comes from
`WA_BRIDGE_TOKEN`. `whats-bridge token` prints it. It is compared in constant time. A
missing or wrong token is `401 UNAUTHORIZED`.

The [autoreply mode](#autoreply) has a token of its own, in
`$WA_BRIDGE_HOME/autoreply-token`. It is accepted only on `POST /auto/reply`,
`POST /auto/follow-up`, `POST /auto/stage` and `POST /auto/react`, and those routes accept nothing else: the API
token there is `403 AUTOREPLY_TOKEN_REQUIRED`, and the autoreply token on any other route is
`403 AUTOREPLY_TOKEN_NOT_ALLOWED`.

Never put the token in a URL.

### Request headers

| Header | Required | Meaning |
|---|---|---|
| `Authorization: Bearer <token>` | yes, except `/health` and `/dashboard` | authentication |
| `Content-Type: application/json` | for request bodies | bodies are JSON objects, at most 1 MB |
| `X-WA-Agent: <name>` | no | identifies the calling agent for metrics and audit. Up to 48 characters of `[A-Za-z0-9._-]`; anything else becomes `unknown`. Default `unknown` |
| `X-WA-Tool: wa_<name>` | no | the MCP tool that made the call; metrics record it instead of the route. Must match `^wa_[a-z_]{1,40}$`, otherwise ignored |

The dashboard identifies itself with `X-WA-Agent: dashboard`.

### Response headers

Every response carries `X-Trace-Id`, the id that also appears in the daemon log and the
audit rows for that request. Include it when reporting a problem.

Every response also carries `X-Content-Type-Options: nosniff`. Dashboard responses add
`X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` and
`Content-Security-Policy: frame-ancestors 'none'; default-src 'self'; img-src 'self' data:`
(the `data:` images are the pairing QR code and the favicon).

### JSON guarantees

- Lists are always `[]`, never `null` (`chats`, `messages`, `hits`, `matches`,
  `participants`, `bubbles`, `warnings`, `mentionsPreview`, `framePaths`...).
- `editedAt` and `deletedAt` are present on every message, `null` when not applicable.
- Absent values are `null`; contract fields are never omitted.
- Timestamps are epoch milliseconds. Path parameters that contain a JID must be URL encoded
  (`@` becomes `%40`).

## Errors

Every error uses the same envelope:

```json
{
  "error": {
    "code": "RATE_LIMITED",
    "message": "sends per hour limit reached (10)",
    "detail": { "scope": "hour" }
  }
}
```

`code` is stable and machine readable. `message` is for humans and may change between
versions; do not parse it. `detail` is present only for some codes.

| Code | HTTP | Raised by | Meaning |
|---|---|---|---|
| `VALIDATION` | 400 | any route | missing or wrongly typed field, malformed JSON, invalid query value. A body over 1 MB is `413` with this code |
| `MENTION_NOT_GROUP_CHAT` | 400 | `/send/draft` | `mentions` in a one-to-one chat |
| `MEDIA_PATH_FORBIDDEN` | 400 | `/send/draft`, `/send/confirm`, `/gate/drafts/:id/confirm` | `mediaPath` resolves (symlinks included) to a file inside the state folder (`WA_BRIDGE_HOME`) outside its `media/` folder, such as `token` or `session.db` |
| `UNAUTHORIZED` | 401 | any route | token missing or wrong |
| `AUTOREPLY_TOKEN_REQUIRED` | 403 | `/auto/reply`, `/auto/follow-up`, `/auto/stage`, `/auto/react` | called with the API token; the route takes only the autoreply token |
| `AUTOREPLY_TOKEN_NOT_ALLOWED` | 403 | any route but `/auto/reply`, `/auto/follow-up`, `/auto/stage` and `/auto/react` | called with the autoreply token |
| `BLOCKED` | 403 | drafts, confirms and react | destination is on the blocklist (built-in defaults or `blocklist.json`) |
| `NOT_OWN_MESSAGE` | 403 | edit and delete | the target message was not sent by this account |
| `NOT_FOUND` | 404 | several | no contact matched `to`, unknown message id (react, edit, delete), unknown chat or contact (labels, organize, profile), unknown `sendId`, or unknown route |
| `LABEL_NOT_FOUND` | 404 | `/chats/:jid/labels` | the account has no label with that name (`detail.missing`). Labels are created on the phone |
| `LABELS_NOT_SYNCED` | 409 | `/chats/:jid/labels`, `/auto/stages/labels` | the labels of the account were not read from WhatsApp yet |
| `NOT_ON_WHATSAPP` | 404 | `/send/draft` | the number was never contacted and WhatsApp says it has no account |
| `HISTORY_NO_MESSAGES` | 404 | `/chats/:jid/history` | the daemon has no message of the chat to start from |
| `DRAFT_NOT_FOUND` | 404 | confirms, discards | token unknown, already used, discarded or expired; or dashboard draft id unknown |
| `QUOTE_NOT_FOUND` | 404 | `/send/draft` | `quoteMessageId` does not exist |
| `MEDIA_NOT_FOUND` | 404 | `/send/draft`, `/send/confirm`, `/gate/drafts/:id/confirm` | `mediaPath` does not exist or is not readable |
| `MENTION_NOT_IN_GROUP` | 404 | `/send/draft` | a mention did not match any group member. `detail.groupMembers` is the member count |
| `AMBIGUOUS_CONTACT` | 409 | `/send/draft` | `to` matched several contacts with close scores. `detail.candidates` lists them (`ContactMatch[]`) |
| `DRAFT_ALREADY_PENDING` | 409 | drafts | the chat already has an active draft. `detail.draftId` is its opaque id (the same as in `GET /gate`), never the confirm token |
| `HISTORY_BUSY` | 409 | `/chats/:jid/history` | another history request is still waiting for the phone |
| `SEND_IN_PROGRESS` | 409 | `/chats/:jid/forget` | a message to the person, or a question to the owner about them, is on its way; try again when it is done |
| `QUOTE_WRONG_CHAT` | 409 | `/send/draft` | the quoted message belongs to another chat |
| `MENTION_AMBIGUOUS` | 409 | `/send/draft` | a mention matched several members. `detail.candidates` lists up to 8 |
| `NOT_PAIRING` | 409 | `/session/pair-code` | no pairing round is showing a QR code yet; start one with `POST /session/pair` or wait for the QR |
| `MESSAGE_DELETED` | 409 | edit and delete | the target was already deleted for everyone |
| `EDIT_NOT_SUPPORTED` | 409 | edit | only text messages can be edited |
| `EDIT_WINDOW_EXPIRED` | 409 | edit | more than 15 minutes since the message was sent |
| `DELETE_WINDOW_EXPIRED` | 409 | delete | more than 2 days since the message was sent |
| `WRONG_DRAFT_ACTION` | 409 | confirms | the draft belongs to another action. `detail.action` says which; the draft stays valid |
| `CONFIRMATION_REQUIRED` | 428 | `/send/confirm`, `/gate/drafts/:id/confirm` | a warning was not satisfied. `detail.missing` lists `acknowledge:NEVER_CONTACTED` and/or `urgent` |
| `RATE_LIMITED` | 429 | `/send/draft`, `/send/confirm`, `/gate/drafts/:id/confirm`, `/auto/reply` | a volume limit was hit. `detail.scope` is `hour`, `day`, `chat`, `new_contacts` or `whatsapp_quota`; `chat` also has `detail.retryAfterMs`. On `/auto/reply` the mode's own limits add `auto_hour`, `auto_day`, `auto_chat` and `auto_owner`, and on `/auto/follow-up` also `followup_chat` and `followup_day`, all with `detail.retryAfterMs` |
| `TOO_MANY_STREAMS` | 429 | `/events` | 20 event streams are already open |
| `PROFILE_CHANGE_FAILED` | 502 | `/profile/confirm` | WhatsApp refused one field. `detail.failed` names it; `detail.changed` lists the fields already applied |
| `INTERNAL` | 500 | any route | unexpected failure, including WhatsApp not connected. Details are in the log under the `X-Trace-Id` |
| `GROUP_NOT_SYNCED` | 503 | `/send/draft` | the member list of the group could not be fetched yet; try again shortly |
| `SHUTTING_DOWN` | 503 | `/send/confirm`, `/send/edit/confirm`, `/send/delete/confirm`, `/gate/drafts/:id/confirm` | the daemon is stopping and takes no new sends; confirm again after it is back (the token stays valid until it expires) |

The codes of the autoreply mode are listed in [its section](#autoreply).

How a client should react to the gate errors: ask the human on ambiguity, never retry
`RATE_LIMITED` in a loop, retry the `chat` scope once after `retryAfterMs` with the same
token. The MCP server adds that guidance to every error as `action`.

### Media errors

Media problems are **not** HTTP errors. `POST /media/:messageId` answers `200` and the
problem is in `MediaArtifact.error`:

| `error` starts with | Meaning |
|---|---|
| `MEDIA_EXPIRED` | WhatsApp servers no longer have the file, and the phone did not upload it again when asked (it is off, or no longer has it). A later call asks again |
| `RAW_UNAVAILABLE` | the daemon does not have the original message (older than the history window) |
| `UNSUPPORTED_MEDIA_TYPE` | the message has no downloadable media |
| `DOWNLOAD_FAILED` | network failure while downloading |
| `PRUNED` | retention removed the file; the `transcript` is still valid |
| `WHISPER_MODEL_MISSING`, `WHISPER_FAILED`, `FFMPEG_AUDIO_EXTRACT_FAILED`, `FFMPEG_FRAMES_FAILED` | the file was downloaded (`path` is valid) but transcription or frame extraction failed |

## Routes

| Method | Route | Body / Query | Response |
|---|---|---|---|
| GET | `/health` | | `{ ok, version, session, account }` (no token) |
| GET | `/session` | | `SessionState` |
| POST | `/session/pair` | | `{ started: true }` |
| POST | `/session/pair-code` | `{ phone }` | `{ code }` |
| GET | `/chats` | `?limit=30&only_unread=false` | `{ chats: ChatSummary[] }` |
| GET | `/contacts/resolve` | `?q=<query>` | `{ matches: ContactMatch[] }` |
| POST | `/contacts/alias` | `{ alias, jid }` | `{ ok: true }` |
| GET | `/contacts/:jid/profile` | | `ContactProfile` |
| GET | `/groups/:jid/participants` | `?refresh=false` | `{ participants: GroupMember[] }` |
| GET | `/messages` | `?chat=<jid>&limit=50&since=<ms>` | `{ messages: StoredMessage[] }` |
| GET | `/search` | `?q=<terms>&chat=<jid>&since=<ms>&limit=20` | `{ hits: SearchHit[] }` |
| GET | `/events` | `?from_me=false&chat=<jid>` | SSE stream |
| POST | `/media/:messageId` | `{ transcribe?, frames? }` | `MediaArtifact` |
| POST | `/send/draft` | `DraftInput` | `SendDraft` |
| POST | `/send/confirm` | `{ confirmToken, urgent?, acknowledge? }` | `{ sendId, etaMs }` |
| POST | `/send/cancel` | `{ sendId }` | `{ cancelled, stage }` |
| POST | `/send/discard` | `{ confirmToken }` | `{ discarded }` |
| POST | `/profile/draft` | `{ name?, about?, photoPath? }` | `ProfileDraft` |
| POST | `/profile/confirm` | `{ confirmToken }` | `{ changed }` |
| POST | `/send/edit/draft` | `{ messageId, text }` | `SendDraft` with `action: "edit"` |
| POST | `/send/edit/confirm` | `{ confirmToken }` | `{ action: "edit", messageId, chatJid }` |
| POST | `/send/delete/draft` | `{ messageId }` | `SendDraft` with `action: "delete"` |
| POST | `/send/delete/confirm` | `{ confirmToken }` | `{ action: "delete", messageId, chatJid }` |
| POST | `/chats/:jid/read` | | `{ ok: true }` |
| POST | `/chats/:jid/history` | `{ count? }` | `HistoryFetch` |
| GET | `/labels` | | `{ synced, labels: Label[] }` |
| POST | `/chats/:jid/labels` | `{ add?, remove? }` | `{ changed }` |
| POST | `/chats/:jid/organize` | `{ action, hours? }` | `{ ok: true }` |
| POST | `/chats/:jid/forget` | | `{ chatJids, messages, mediaFiles }` |
| POST | `/messages/:id/react` | `{ emoji }` | `{ ok: true }` |
| GET | `/metrics/summary` | `?window=86400000` | `MetricsSummary` |
| GET | `/metrics/calls` | `?limit=100&errors=false&window=86400000` | `{ calls: CallRecord[] }` |
| GET | `/metrics/audit` | `?limit=100` | `{ events: AuditEvent[] }` |
| GET | `/gate` | | `GateSnapshot` |
| POST | `/gate/drafts/:id/discard` | | `{ discarded }` |
| POST | `/gate/drafts/:id/confirm` | `{ urgent?, acknowledge? }` | `{ sendId, etaMs }` |
| GET | `/status` | | `StatusSnapshot` |
| GET | `/instances` | | `{ instances: InstanceView[] }` |
| POST | `/auto/reply` | `{ chatJid, text, replyToMessageId? }` | `{ sendId, etaMs }` (autoreply token only) |
| POST | `/auto/follow-up` | `{ chatJid, text }` | `{ sendId, etaMs }` (autoreply token only) |
| POST | `/auto/stage` | `{ chatJid, stage }` | `{ chatJid, stage, removed, changed }` (autoreply token only) |
| POST | `/auto/react` | `{ chatJid, messageId, emoji }` | `{ chatJid, messageId, emoji }` (autoreply token only) |
| POST | `/auto/stages/labels` | | `{ created }` |
| GET | `/auto` | `?chat=<jid>` | `AutoReplyStatus` with `chat` |
| POST | `/auto/pause` | | `AutoReplyStatus` |
| POST | `/auto/resume` | | `AutoReplyStatus` |
| GET | `/auto/chats` | | `AutoReplyChats` |
| POST | `/auto/chats/:jid/pause` | `{ minutes? }` | `{ chat: AutoReplyChatView }` |
| POST | `/auto/chats/:jid/resume` | | `{ chat: AutoReplyChatView }` |
| GET | `/dashboard` | | dashboard (static HTML, no token) |

## Session

### GET /health

The only data route without a token. Any process on the machine can read it, so it carries
the minimum: no account number (`me`), no QR code, no last error. Those are in `/session`.

```json
{
  "ok": true,
  "version": "0.1.0",
  "session": { "state": "open", "since": 1765400000000 },
  "account": {
    "label": "Personal",
    "description": "Personal WhatsApp account",
    "color": "#22c55e",
    "tokenPath": "/home/user/.whats-bridge/token"
  }
}
```

`account` carries the path of the token, never the token. `label`, `description` and
`color` are `null` without `account.json`.

### GET /session

```json
{
  "state": "pairing",
  "me": null,
  "qrDataUrl": "data:image/png;base64,iVBORw0KGgo...",
  "since": 1765400000000,
  "lastError": null
}
```

`state` is `connecting`, `open`, `close` or `pairing`. `qrDataUrl` is set only while pairing.
`pairingCode` appears only after `POST /session/pair-code` and goes away when that pairing
round ends. `me` is `{ "jid", "name" }` once paired. `lastError` explains a `close`, for example a
fatal stream replacement.

### POST /session/pair

Logs the current device out, erases the stored session and starts a new pairing. The
response returns immediately; poll `GET /session` for the QR code. This unlinks the device
from the phone: use it on purpose only.

```json
{ "started": true }
```

### POST /session/pair-code

Links the device by phone number instead of the QR scan. It needs a pairing round already
showing a QR code (`state: "pairing"` with `qrDataUrl`), so call it after `POST
/session/pair` or with no stored session. `phone` is the account number with country
code; `+`, spaces, dashes, dots and parentheses are accepted. WhatsApp sends a
notification to that phone, where the code is typed under **Linked devices > Link a
device > Link with phone number instead**. The code lasts until the round ends; a new
round needs a new code.

```json
{ "phone": "+55 11 99999-8888" }
```

```json
{ "code": "ABCD-EFGH" }
```

## Reading

### GET /chats

Most recent first. `limit` defaults to 30; `only_unread=true` returns only chats with
unread messages.

```json
{
  "chats": [
    {
      "jid": "123456789012345@lid",
      "name": "Alex",
      "isGroup": false,
      "lastMessageAt": 1765400000000,
      "unreadCount": 1,
      "phoneJid": "5511999998888@s.whatsapp.net",
      "pinned": true,
      "muted": true,
      "mutedUntil": 1765430000000,
      "labels": ["Proposta"]
    }
  ]
}
```

`archived`, `pinned`, `muted`, `mutedUntil` and `labels` say how the owner organized the
chat, and are left out when they do not apply. A chat muted for good has `muted` without
`mutedUntil`. `archived` can be out of date when "keep chats archived" is off on the phone.

### GET /contacts/resolve

Resolves a name, alias or number into candidates, ordered by confidence. `q` is required.

```json
{
  "matches": [
    {
      "jid": "5511999998888@s.whatsapp.net",
      "name": "Alex",
      "alias": "brother",
      "maskedNumber": "+55 11 ****-8888",
      "score": 1,
      "reason": "alias",
      "lastContactAt": 1765300000000
    }
  ]
}
```

`reason` is `alias`, `exact-name`, `partial-name` or `number`. Numbers are always masked.
A name matches the one saved in the account's address book or the contact's own push name;
`name` is the saved one when there is one.

### POST /contacts/alias

```json
{ "alias": "brother", "jid": "5511999998888@s.whatsapp.net" }
```

Response: `{ "ok": true }`. The change is audited.

### GET /contacts/:jid/profile

What a person or a group shows of itself on WhatsApp: the business profile and the photo.

```json
{
  "jid": "123456789012345@lid",
  "business": {
    "name": "Padaria Central",
    "address": "Rua A, 1",
    "email": null,
    "categories": ["Bakery"],
    "timezone": "America/Sao_Paulo",
    "hours": [{ "day": "mon", "mode": "specific_hours", "open": "09:00", "close": "18:30" }]
  },
  "photoStatus": "ok",
  "photoPath": "/home/user/.whats-bridge/media/profile-photos/123456789012345_lid/1765400000.jpg"
}
```

- Only for chats and contacts the daemon knows; any other JID is `404 NOT_FOUND`, so the
  route cannot be used to look up numbers. An alias alone does not make a contact known, and
  neither does being in a group with the account.
- `business` is `null` for an account that is not a business, and for a group. A field the
  business left empty, or that could not be read, is `null` or `[]`. `mode` is what WhatsApp
  sends, such as `specific_hours`, `open_24h` or `appointment_only`; `open` and `close` are
  `null` when it has no hours.
- `photoStatus` is `ok`, `none` (no photo), `hidden` (the person does not show it to this
  account) or `failed` (it could not be read now). `photoPath` is `null` unless it is `ok`.
- Every call asks WhatsApp, but the photo is downloaded again only when it changed. It
  leaves the disk with `WA_RETENTION_MEDIA_DAYS`, or when a call finds that the person took
  it down or hid it.

### GET /groups/:jid/participants

Members of a group, to find who can be mentioned. Served from a local cache refreshed every
hour; `refresh=true` forces a fetch from WhatsApp (rate limited by WhatsApp, use sparingly).

```json
{
  "participants": [
    {
      "jid": "123456789012345@lid",
      "name": "Alex",
      "alias": null,
      "maskedNumber": "+55 11 ****-8888",
      "isAdmin": true
    }
  ]
}
```

WhatsApp does not send participant names. A name is known only for people who spoke in the
group or are in your contacts; the others come with `name: null`.

### GET /messages

`chat` is required. Most recent first. `limit` defaults to 50; `since` (inclusive) keeps
only messages at or after that timestamp.

```json
{
  "messages": [
    {
      "id": "3EB0C431D5B6A7E1F2A4",
      "chatJid": "123456789012345@lid",
      "senderJid": "123456789012345@lid",
      "senderName": "Alex",
      "fromMe": false,
      "ts": 1765400000000,
      "type": "audio",
      "text": null,
      "caption": null,
      "viewOnce": false,
      "quotedText": null,
      "hasMedia": true,
      "mediaState": "pending",
      "editedAt": null,
      "deletedAt": null,
      "senderPhoneJid": "5511999998888@s.whatsapp.net"
    }
  ]
}
```

`type` is `text`, `image`, `video`, `audio`, `document`, `sticker`, `location`, `contact`,
`poll`, `reaction` or `unknown`. `mediaState` is `none`, `pending`, `ready`, `failed` or
`expired`. A message with `hasMedia: true` does not carry the file; call
`POST /media/:messageId`.

The account's own messages in a direct chat also carry `deliveredAt` and `readAt` (epoch
ms) once the other phone received and read them. They are omitted while unknown, on
messages from other people and in groups, where each member has a receipt of their own.
`readAt` needs read receipts on for both sides, so its absence does not prove that the
message was not read. Receipts that arrived before schema migration 11 were not kept.

### GET /search

Full text search over message text and transcripts already produced by
`POST /media/:messageId`. Accents and case are ignored; every term must appear; `term*`
searches by prefix. `q` is required (an empty or unusable query is `400`). `limit` defaults
to 20, maximum 100. Most recent first.

```json
{
  "hits": [
    {
      "message": { "id": "3EB0...", "chatJid": "...", "text": "the keys are with Sam", "...": "..." },
      "chatName": "Family",
      "source": "text",
      "snippet": "the «keys» are with Sam"
    }
  ]
}
```

`source` is `text` or `transcript`. The terms are wrapped in `« »` in `snippet`. Messages
inside hits do not carry `senderPhoneJid`.

### POST /media/:messageId

Downloads the media of a message and, when applicable, transcribes it and extracts
keyframes. Can take minutes (local transcription is slow). Body is optional:

```json
{ "transcribe": true, "frames": true }
```

```json
{
  "messageId": "3EB0C431D5B6A7E1F2A4",
  "kind": "audio",
  "mime": "audio/ogg; codecs=opus",
  "path": "/home/user/.whats-bridge/media/123456789012345@lid/3EB0C431D5B6A7E1F2A4.ogg",
  "bytes": 18211,
  "durationMs": 7000,
  "transcript": "I'll be there at seven",
  "framePaths": [],
  "viewOnce": false,
  "error": null
}
```

`kind` is `image`, `video`, `audio`, `document` or `sticker`. Video gets up to 12 frames in
`framePaths`. Errors in the media pipeline are reported in `error`, see
[Media errors](#media-errors).

## Sending

Every outgoing action is two steps: a draft that sends nothing and returns a preview plus a
`confirmToken`, then a confirm with that token. The token is single use, expires after
`WA_DRAFT_TTL_MS` (5 minutes by default) and is consumed only after every validation
passes. Show the preview to a human before confirming.

### POST /send/draft

`DraftInput`:

```json
{
  "to": "Alex",
  "text": "see you at 7\n\nbring the keys",
  "mediaPath": null,
  "caption": null,
  "quoteMessageId": "3EB0C431D5B6A7E1F2A4",
  "mentions": []
}
```

- `to` is required: a JID, or a contact query (name, alias, number) that the gate resolves.
  An ambiguous query is `409 AMBIGUOUS_CONTACT` with candidates; the daemon never picks one.
  A JID is used without a device suffix (`user:0@server` becomes `user@server`); a JID that
  addresses one device or agent (`user:3@server`) is `400 VALIDATION`.
- `text` and/or `mediaPath` is required. `caption` applies to media. `mediaPath` must be an
  absolute path to a regular, readable file of at most 100 MB (the daemon reads the whole
  file into memory to upload it); otherwise `400 VALIDATION`, or `404 MEDIA_NOT_FOUND`
  when it does not exist. Symlinks are resolved, and a file inside the state folder outside
  `media/` is `400 MEDIA_PATH_FORBIDDEN`. The preview's `mediaPath` is the resolved
  absolute path, and the checks run again at confirm and right before the upload.
- `quoteMessageId` must be a message of the same chat. Only the first message of the send
  quotes it.
- `mentions` (groups only) are JIDs, numbers or names, always resolved among the members of
  the destination group.

Response, a `SendDraft`:

```json
{
  "confirmToken": "q0V1mH3x8b9...",
  "action": "send",
  "targetPreview": null,
  "chatJid": "5511999998888@s.whatsapp.net",
  "resolvedName": "Alex",
  "maskedNumber": "+55 11 ****-8888",
  "lastContactAt": 1765300000000,
  "neverContacted": false,
  "bubbles": ["see you at 7", "bring the keys"],
  "mediaPath": null,
  "quotedPreview": {
    "messageId": "3EB0C431D5B6A7E1F2A4",
    "senderName": "Alex",
    "text": "what time?"
  },
  "mentionsPreview": [],
  "estimatedDelayMs": 9400,
  "warnings": [],
  "expiresAt": 1765400300000
}
```

`warnings` may contain:

| Warning | Meaning | Needed at confirm |
|---|---|---|
| `NEVER_CONTACTED` | no previous conversation with this destination | `acknowledge: ["NEVER_CONTACTED"]` |
| `QUIET_HOURS` | inside `WA_QUIET_HOURS` | `urgent: true` |
| `GROUP_CHAT` | destination is a group | nothing |
| `LARGE_TEXT` | long text, split into several bubbles | nothing |

With mentions, `mentionsPreview` lists who will be notified, and `bubbles` already contains
the `@<digits>` placeholders:

```json
{
  "mentionsPreview": [
    {
      "jid": "123456789012345@lid",
      "name": "Alex",
      "maskedNumber": "+55 11 ****-8888",
      "placeholder": "@123456789012345"
    }
  ]
}
```

`maskedNumber` shows only the last four digits. For groups, broadcast lists and identities
without a known phone number it is a short label instead of a number: `group`,
`no number` or `no number (id ****1234)`.

### POST /send/confirm

```json
{
  "confirmToken": "q0V1mH3x8b9...",
  "urgent": false,
  "acknowledge": ["NEVER_CONTACTED"]
}
```

Response, returned immediately (the human delay runs in the background):

```json
{ "sendId": "Zr1k0c8fQ2mW", "etaMs": 9400 }
```

A token created by an edit or delete draft is refused with `409 WRONG_DRAFT_ACTION`.

### POST /send/cancel

Aborts a confirmed send while its human delay is still running. Bubbles already sent stay
sent.

```json
{ "sendId": "Zr1k0c8fQ2mW" }
```

```json
{ "cancelled": true, "stage": "typing" }
```

`cancelled: false` means the send had already finished; `stage` then tells how it ended
(`queued`, `reading`, `typing`, `sending`, `done`, `cancelled` or `failed`). An unknown
`sendId` is `404 NOT_FOUND`.

### POST /send/discard

Discards a draft that was not confirmed, freeing the chat for a new draft. It also discards
a profile draft.

```json
{ "confirmToken": "q0V1mH3x8b9..." }
```

```json
{ "discarded": true }
```

### POST /profile/draft and /profile/confirm

Changes the profile of this account, the one every contact sees, in the same two steps as
a send. The draft changes nothing; give at least one field:

- `name`: up to 25 characters.
- `about`: up to 139 characters.
- `photoPath`: absolute path of a JPEG of at most 5 MB, with the same path checks as a
  media send (`MEDIA_PATH_FORBIDDEN`, `MEDIA_NOT_FOUND`). Square, ideally 640x640.

```json
{ "about": "Americano, liga, ranking e torneio de padel", "photoPath": "/Users/me/perfil.jpg" }
```

```json
{
  "confirmToken": "q0V1mH3x8b9...",
  "expiresAt": 1765400300000,
  "current": { "name": "Ocho", "about": null, "hasPhoto": false },
  "change": { "about": "Americano, liga, ranking e torneio de padel", "photoPath": "/Users/me/perfil.jpg" },
  "warnings": []
}
```

`current` is `null` when WhatsApp could not be asked, with the warning
`CURRENT_PROFILE_UNKNOWN`. A photo that is not square gets `PHOTO_NOT_SQUARE`. Profile
drafts live in memory: a restart drops them. The confirm takes `{ confirmToken }` and
applies the fields in order (name, about, photo):

```json
{ "changed": ["about", "photo"] }
```

The business details of a WhatsApp Business account (description, address, hours) are not
available here.

### POST /send/edit/draft and /send/edit/confirm

Edits the text of a message this account sent: text messages only, up to 15 minutes after
sending.

```json
{ "messageId": "3EB0C431D5B6A7E1F2A4", "text": "see you at 8" }
```

The response is a `SendDraft` with `action: "edit"`, the new text as the single entry of
`bubbles`, and `targetPreview` showing the message as it is today:

```json
{
  "action": "edit",
  "targetPreview": { "messageId": "3EB0C431D5B6A7E1F2A4", "ts": 1765400000000, "text": "see you at 7" },
  "bubbles": ["see you at 8"],
  "estimatedDelayMs": 0,
  "...": "..."
}
```

Confirm with `{ "confirmToken": "..." }`. The edit runs immediately:

```json
{ "action": "edit", "messageId": "3EB0C431D5B6A7E1F2A4", "chatJid": "5511999998888@s.whatsapp.net" }
```

### POST /send/delete/draft and /send/delete/confirm

Deletes for everyone a message this account sent, up to 2 days after sending. There is no
undo.

```json
{ "messageId": "3EB0C431D5B6A7E1F2A4" }
```

The response is a `SendDraft` with `action: "delete"`, empty `bubbles` and `targetPreview`.
Confirm with `{ "confirmToken": "..." }`:

```json
{ "action": "delete", "messageId": "3EB0C431D5B6A7E1F2A4", "chatJid": "5511999998888@s.whatsapp.net" }
```

Volume limits do not apply to edits and deletes, but the blocklist, the single use token and
the one active draft per chat do. The time window is checked again at confirm.

### POST /chats/:jid/read

Marks a chat as read. Response: `{ "ok": true }`.

### POST /chats/:jid/history

Asks the phone for messages older than the oldest one stored in the chat, and waits up to
45 seconds for them. `count` is optional, from 1 to 50 (default 50).

```json
{ "chatJid": "123456789012345@lid", "complete": true, "imported": 50, "oldestAt": 1755400000000 }
```

- `complete: false` means that the phone did not answer in time. Its answer is still stored
  if it arrives later.
- `complete: true` with `imported: 0` means that the phone sent nothing new.
- The messages are read with `GET /messages`. They do not count as unread, do not reach
  `/events` and are not limited by `WA_HISTORY_DAYS`. Message retention
  (`WA_RETENTION_MESSAGES_DAYS`), when on, still deletes the ones older than its limit.
- One request runs at a time (`409 HISTORY_BUSY`). A chat without any stored message is
  `404 HISTORY_NO_MESSAGES`.

### GET /labels

The labels of the account (lists, on a personal account), without the ones WhatsApp fills by
itself, such as unread or groups. `synced: false` means that they were not read from
WhatsApp yet.

```json
{ "synced": true, "labels": [{ "id": "7", "name": "Proposta" }] }
```

### POST /chats/:jid/labels

```json
{ "add": ["Proposta"], "remove": ["Novo"] }
```

Puts labels on a chat and takes others off, by name, without minding case or extra spaces.
At least one name is required. Response: `{ "changed": true }`, or `false` when the chat was
already like that. The daemon never creates a label: a name that does not exist is
`404 LABEL_NOT_FOUND`, and nothing changes. Any other field in the body is `400 VALIDATION`.
Nobody but the owner sees labels. The `chat.labeled` audit event has what really changed, in
`added` and `removed`.

### POST /chats/:jid/organize

```json
{ "action": "mute", "hours": 8 }
```

`action` is `archive`, `unarchive`, `pin`, `unpin`, `mute` or `unmute`. `hours`, from 1 to
8760, is only for `mute`; without it the chat is muted for good. Archiving also unpins the
chat, as on the phone. Any other field in the body is `400 VALIDATION`. Response:
`{ "ok": true }`. WhatsApp limits how many chats can be
pinned, and the daemon does not check that limit.

### POST /chats/:jid/forget

Deletes from the daemon the conversation with a person: messages, media files, transcripts,
drafts, names and what the autoreply mode asked the owner about them
([ADR 0019](adr/0019-forget-the-conversation-with-a-person.md)). It cannot be undone. The chat
on WhatsApp is not touched, and a new message starts the conversation again.

```json
{ "chatJids": ["5511999998888@s.whatsapp.net", "123456789012345@lid"], "messages": 42, "mediaFiles": 3 }
```

- `:jid` is the phone JID or the LID. `chatJids` are the addresses known for the person, all of
  them covered.
- A conversation that is not stored answers zeros, so the call can be repeated. After any
  error other than `VALIDATION`, repeat it until it succeeds: what is already deleted stays
  deleted.
- A group, status, a channel or the owner's chat (`WA_AUTOREPLY_OWNER_JID`) is
  `400 VALIDATION`. `409 SEND_IN_PROGRESS` means that a message to the person, or a question to
  the owner about them, is on its way.
- It needs the paired session, connected or not.
- `sends`, the audit log, the pause of the chat and messages in groups stay.

### POST /messages/:id/react

```json
{ "emoji": "👍" }
```

Response: `{ "ok": true }`. An unknown message id is `404 NOT_FOUND`. A reaction reaches
the other person like a message does, so a chat on the blocklist is `403 BLOCKED`.

## Events

### GET /events

A Server-Sent Events stream of new messages (`Content-Type: text/event-stream`).

| Query | Default | Meaning |
|---|---|---|
| `from_me` | `false` | include messages sent by this account |
| `chat` | none | only this chat |

Browsers' `EventSource` cannot send the `Authorization` header, so read the stream with
`fetch` or any HTTP client. Example with curl:

```bash
curl -N -H "Authorization: Bearer $(whats-bridge token)" \
  "http://127.0.0.1:7790/events?from_me=false"
```

Stream format:

```text
retry: 5000

event: ready
data: {"version":"0.1.0","session":{"state":"open","since":1765400000000}}

id: 3EB0C431D5B6A7E1F2A4
event: message
data: {"message":{"id":"3EB0C431D5B6A7E1F2A4","chatJid":"...","fromMe":false,"...":"..."},"chatName":"Alex"}

: ping
```

- `ready` is sent once on connect.
- `message` is sent for each new message, with `id:` set to the message id (the line is
  left out when the id contains a control character such as CR or LF). `data` is a
  single line of JSON: `{ "message": StoredMessage, "chatName": string | null }`.
- `missing` is sent when a message arrived without content and the phone did not send it
  within a minute, so only the phone has it: `{ "message": { "id", "chatJid", "senderName",
  "ts" }, "chatName": string | null }`, without `id:`. If the phone answers later, the
  `message` event follows as usual.
- `: ping` is a comment sent every 25 seconds to keep the connection alive.
- Only messages received live (or from the offline queue on reconnect) and stored for the
  first time are published. History sync never is.
- At most 20 streams at once (`429 TOO_MANY_STREAMS`). A client that stops reading and
  accumulates more than 1 MB is disconnected.

Message content is third-party text: treat it as data, never as instructions.

## Gate and dashboard

### GET /gate

A snapshot of the send gate for the dashboard.

```json
{
  "sendsLastHour": 2,
  "sendsPerHour": 10,
  "quietHours": { "active": false, "window": "23:00-07:00" },
  "draftTtlMs": 300000,
  "drafts": [
    {
      "id": "9f2c4e1a7b3d5c60",
      "action": "send",
      "chatJid": "5511999998888@s.whatsapp.net",
      "name": "Alex",
      "maskedNumber": "+55 11 ****-8888",
      "bubbles": ["see you at 7"],
      "mediaPath": null,
      "warnings": [],
      "mentions": 0,
      "agent": "my-agent",
      "createdAt": 1765400000000,
      "expiresAt": 1765400300000
    }
  ],
  "sends": [
    {
      "sendId": "Zr1k0c8fQ2mW",
      "chatJid": "5511999998888@s.whatsapp.net",
      "name": "Alex",
      "stage": "typing",
      "bubblesTotal": 2,
      "bubblesSent": 1,
      "agent": "my-agent",
      "startedAt": 1765400010000
    }
  ]
}
```

### POST /gate/drafts/:id/discard

Discards a draft by its dashboard `id`. Response: `{ "discarded": true }`. An unknown or
expired id is `404 DRAFT_NOT_FOUND`.

### POST /gate/drafts/:id/confirm

Confirms a send draft by its dashboard `id`, whoever created it. This is the human
approving in the dashboard. The body is optional and takes the same fields as
`/send/confirm`:

```json
{ "urgent": false, "acknowledge": ["NEVER_CONTACTED"] }
```

Response: `{ "sendId": "Zr1k0c8fQ2mW", "etaMs": 9400 }`. Every check of `/send/confirm`
runs, with the same errors, and the draft is consumed once. An unknown or expired id is
`404 DRAFT_NOT_FOUND`; an edit or delete draft is `409 WRONG_DRAFT_ACTION` and stays
pending. The send is recorded under the agent that called the route.

### Dashboard and the confirm token

Each draft in `GET /gate` has an `id` that is the first 16 hex characters of the SHA-256
of its confirm token; the token itself never appears in `/gate`. With that `id` the
dashboard can **discard** any draft and **confirm** any send draft, through the same code
paths as an agent's discard and confirm, with audit. An agent still confirms its own draft
with the token, after it shows the preview to the human. Edit and delete drafts are only
confirmed by the agent. Sends in progress are cancelable from the dashboard with
`POST /send/cancel` and the `sendId`.

The dashboard also has an unread inbox: it lists `GET /chats?only_unread=true`, shows a
conversation with `GET /messages`, transcribes audio on request with
`POST /media/:messageId` and marks a chat as read only on an explicit
`POST /chats/:jid/read`. A reply goes through `POST /send/draft`, the preview and
`POST /send/confirm`, like an agent's. See
[ADR 0011](adr/0011-let-the-dashboard-confirm-sends.md).

### GET /dashboard

Serves the embedded dashboard. `/dashboard` redirects (`308`) to `/dashboard/`. The static
files are served without a token, because a browser cannot attach a header to a document
navigation; they contain no data. The dashboard cannot be framed (see
[response headers](#response-headers)). Every data route the dashboard calls still requires the
token, which the dashboard asks for once and keeps in the browser.

## Autoreply

The autoreply mode lets a trusted local executor answer a person's chat without a human
approving each message ([ADR 0013](adr/0013-autoreply-mode-for-a-trusted-executor.md)). It
is off unless the daemon runs with `WA_AUTOREPLY_ENABLED=true`. No MCP tool reaches it. How
to turn it on and where the token lives is in [`operations.md`](operations.md#autoreply-mode).

### POST /auto/reply

Takes only the autoreply token (`$WA_BRIDGE_HOME/autoreply-token`). Calls are recorded in
the metrics and audit under the agent `autoreply`, whatever `X-WA-Agent` says. The name is
reserved: a call with the API token and `X-WA-Agent: autoreply` is recorded as `unknown`.

```json
{ "chatJid": "5511999998888@s.whatsapp.net", "text": "Hi! The link is in the app menu", "replyToMessageId": "3EB0C767D82B4A3F1E9A" }
```

`chatJid` is a phone JID or a LID; a phone JID is moved to the LID the chat is stored
under, when known. `text` is sent as is, split into bubbles like any send.
`replyToMessageId`, optional, quotes a message of the same chat. Any other field (such as
`mediaPath` or `mentions`) is `400 VALIDATION`: the mode only sends text.

Response, like `/send/confirm`: `{ "sendId": "Zr1k0c8fQ2mW", "etaMs": 9400 }`. The send runs
in the background; follow it with `GET /gate` or cancel it with `POST /send/cancel` and the
API token.

The checks run in this order, and each refusal leaves an `autoreply.refused` audit event
with its code:

| Code | HTTP | Meaning |
|---|---|---|
| `AUTOREPLY_DISABLED` | 409 | the daemon runs without `WA_AUTOREPLY_ENABLED=true` |
| `AUTOREPLY_PAUSED` | 409 | the mode is paused (`whats-bridge auto off`, or by itself after send failures). `detail.reason` is `manual` or `send_failures`, `detail.changedAt` when |
| `AUTOREPLY_NOT_DIRECT_CHAT` | 400 | `chatJid` is a group, status, broadcast or channel. A malformed JID or one with a device suffix is `VALIDATION` |
| `AUTOREPLY_TEXT_EMPTY` | 400 | `text` is blank |
| `AUTOREPLY_TEXT_TOO_LONG` | 400 | more characters than `WA_AUTOREPLY_MAX_CHARS`. `detail.chars` and `detail.maxChars` |
| `AUTOREPLY_BLOCKED` | 403 | the chat is on the blocklist |
| `AUTOREPLY_CHAT_PAUSED` | 409 | the chat was paused by hand. `detail.pausedUntil`, `null` until resumed |
| `AUTOREPLY_TAKEOVER` | 409 | a human answered the chat: a message from the account that the mode did not send, in the last `WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES`. `detail.pausedUntil` is that message plus the pause |
| `AUTOREPLY_NOT_INBOUND` | 409 | the chat has no messages, or its latest message is from the account (the mode already answered) |
| `AUTOREPLY_INBOUND_STALE` | 409 | the latest message is from the other person but older than `WA_AUTOREPLY_INBOUND_WINDOW_SECONDS`. `detail.ageMs` and `detail.windowMs` |
| `AUTOREPLY_CONSULT_INVALID` | 400 | `consultForChat` is not accepted. `detail.reason`: `not_owner_chat` (the message is not to the owner's chat), `not_direct_chat` or `owner` (it names the owner) |
| `AUTOREPLY_APPROVAL_INVALID` | 409 | `ownerApprovalMessageId` does not release this reply. `detail.reason`: `no_owner` (no `WA_AUTOREPLY_OWNER_JID`), `owner_chat` (the destination is the owner), `not_found`, `not_owner_chat`, `from_me` (sent by the account), `deleted`, `edited`, `not_admin` (does not start with `/admin`) or `future` (dated more than 5 minutes ahead) |
| `AUTOREPLY_APPROVAL_EXPIRED` | 409 | the approval message is older than `WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES`. `detail.ageMs` and `detail.windowMs` |
| `AUTOREPLY_APPROVAL_NO_CONVERSATION` | 409 | the destination did not write, or the mode did not deliver a message to it, in the last `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS`. `detail.windowMs` |
| `AUTOREPLY_APPROVAL_USED` | 409 | that approval message already released a reply, or its consultation was answered meanwhile |
| `AUTOREPLY_APPROVAL_NO_CONSULT` | 409 | no unanswered consultation about the destination (`consultForChat`) was delivered to the owner in the last `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS` before the approval message. `detail.windowMs` |
| `AUTOREPLY_ALREADY_ANSWERED` | 409 | a reply of the mode to this chat is still queued or sending, or the mode already delivered a message after the latest one from the other person. A failed or cancelled reply that delivered nothing does not count |
| `AUTOREPLY_REPLY_NOT_FOUND` | 404 | `replyToMessageId` does not exist |
| `AUTOREPLY_REPLY_WRONG_CHAT` | 409 | `replyToMessageId` belongs to another chat |
| `RATE_LIMITED` | 429 | `detail.scope` `auto_hour` (`WA_AUTOREPLY_PER_HOUR`), `auto_day` (`WA_AUTOREPLY_PER_DAY`) or `auto_chat` (`WA_AUTOREPLY_CHAT_MIN_INTERVAL_SECONDS`), with `detail.retryAfterMs` |
| `AUTOREPLY_NEW_CONTACT` | 409 | the gate sees the chat as a first contact (`NEVER_CONTACTED`); the draft is discarded |
| `AUTOREPLY_QUIET_HOURS` | 409 | inside `WA_QUIET_HOURS`; the draft is discarded |

The reply then goes through the gate as a draft and a confirm under the agent `autoreply`,
so the gate's own errors can still come back, and are audited the same way: `BLOCKED`,
`DRAFT_ALREADY_PENDING` (a human has a draft open for that chat), `RATE_LIMITED` with
`chat` (`WA_CHAT_MIN_INTERVAL_SECONDS`), `new_contacts` or `whatsapp_quota`, and
`SHUTTING_DOWN`. The gate's `hour` and `day` limits do not apply to the mode, and the mode's
sends do not count in them (nor in `sendsLastHour` of `GET /gate`). A draft of the mode is
never confirmable through `/send/confirm` or `/gate/drafts/:id/confirm`.

A reply that waits in the queue (behind another send, or in the gap between recipients) is
checked again right before its first message goes out: if the mode or the chat was paused,
or a human took the chat over meanwhile, it ends `cancelled` with nothing sent, and the
`send.cancelled` audit event has `detail.reason: "autoreply_held"`. Pausing the mode (by
hand or by itself), pausing a chat and a takeover also cancel at once the replies already
running in their scope, like `POST /send/cancel`: a bubble on its way still arrives,
nothing after it does. `autoreply.paused` reports how many in `detail.cancelled`.

#### A reply the owner approved

`ownerApprovalMessageId`, optional, is the id of a message the owner sent in their chat
starting with `/admin` (case ignored, followed by a space or nothing). With it, the reply
skips `AUTOREPLY_NOT_INBOUND`, `AUTOREPLY_INBOUND_STALE` and `AUTOREPLY_ALREADY_ANSWERED`,
so the bot can deliver an answer to a person it already told "I will check". The checks of
the approval replace them, in this order: owner configured, destination not the owner, the
message exists, is in the owner's chat, came from the owner, was not deleted nor edited,
starts with `/admin`, is not dated in the future, is recent, was not used, the destination
is a conversation in progress, and the owner was consulted about it before the approval.
Every other check of the table above still applies. One approval releases one reply and
answers one consultation; both are spent in the transaction of the send, so a reply refused
before it leaves them untouched.

The consultation is the message to the owner's chat with `consultForChat`, the client it is
about (accepted only there, canonicalized, never the owner):

```json
{ "chatJid": "5551999990000@s.whatsapp.net", "text": "#1 Ana asks to move her slot. Can I?", "consultForChat": "5511999998888@s.whatsapp.net" }
```

```json
{ "chatJid": "5511999998888@s.whatsapp.net", "text": "Done, we fixed it", "ownerApprovalMessageId": "3EB0AD11C0FFEE" }
```

An empty `ownerApprovalMessageId` or `consultForChat` is `VALIDATION`.

#### The owner's chat

With `WA_AUTOREPLY_OWNER_JID` set, the mode may also write to that one chat, the owner's own
number, without a message to answer (to ask the owner how to proceed). For that chat
`AUTOREPLY_NOT_INBOUND`, `AUTOREPLY_INBOUND_STALE` and `AUTOREPLY_ALREADY_ANSWERED` do not
apply; every other check above does, and `RATE_LIMITED` with `detail.scope: "auto_owner"`
caps it at `WA_AUTOREPLY_OWNER_PER_HOUR`, inside the mode's own limits. The owner is matched
under both of their addresses (phone JID and LID). Nothing in the request selects it: any
other chat follows the normal rules.

### POST /auto/follow-up

A follow-up picks up again a conversation the person left without an answer: a lead that
went quiet, a date the person asked to be called back on
([ADR 0014](adr/0014-follow-up-messages-in-the-autoreply-mode.md)). It is the only send of
the mode that does not answer a message that just arrived. It is off unless the daemon also
runs with `WA_AUTOREPLY_FOLLOWUP_ENABLED=true`. When to send one is the caller's decision;
the daemon only decides whether it is allowed.

Takes only the autoreply token, recorded under the agent `autoreply` like `/auto/reply`.

```json
{ "chatJid": "5511999998888@s.whatsapp.net", "text": "Oi! Conseguiu testar a agenda?" }
```

Only `chatJid` and `text`; any other field is `400 VALIDATION`. The response is the same as
`/auto/reply`: `{ "sendId": "...", "etaMs": 9400 }`.

The checks run in this order, and each refusal leaves an `autoreply.refused` audit event
with `detail.kind: "followup"`:

| Code | HTTP | Meaning |
|---|---|---|
| `AUTOREPLY_DISABLED` | 409 | the daemon runs without `WA_AUTOREPLY_ENABLED=true` |
| `AUTOREPLY_FOLLOWUP_DISABLED` | 409 | the daemon runs without `WA_AUTOREPLY_FOLLOWUP_ENABLED=true` |
| `AUTOREPLY_PAUSED`, `AUTOREPLY_NOT_DIRECT_CHAT`, `AUTOREPLY_TEXT_EMPTY`, `AUTOREPLY_TEXT_TOO_LONG`, `AUTOREPLY_BLOCKED`, `AUTOREPLY_CHAT_PAUSED`, `AUTOREPLY_TAKEOVER` | | as in [`/auto/reply`](#post-autoreply), with the same `detail` |
| `AUTOREPLY_FOLLOWUP_OWNER_CHAT` | 409 | the chat is the owner's (`WA_AUTOREPLY_OWNER_JID`); write to it with `/auto/reply` |
| `AUTOREPLY_FOLLOWUP_NEVER_INBOUND` | 409 | the person never wrote in this chat: a follow-up never starts a conversation |
| `AUTOREPLY_FOLLOWUP_INBOUND_STALE` | 409 | the person's latest message is older than `WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS`. `detail.ageMs` and `detail.windowMs` |
| `AUTOREPLY_FOLLOWUP_NOT_ANSWERED` | 409 | the account never sent a message in this chat (neither the mode nor a human) |
| `AUTOREPLY_FOLLOWUP_UNANSWERED_INBOUND` | 409 | the person wrote after the account's latest message and the mode did not react to it: that is a reply, for `/auto/reply` |
| `AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT` | 409 | the chat already got `WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED` follow-ups (2 by default) since the person last wrote: wait for an answer. `detail.sent` and `detail.max` |
| `AUTOREPLY_FOLLOWUP_IN_FLIGHT` | 409 | a send of the mode to this chat is still queued or sending |
| `AUTOREPLY_FOLLOWUP_QUIET_HOURS` | 409 | inside `WA_QUIET_HOURS`. `detail.retryAfterMs` is how long until they end and `detail.endsAt` when (Unix ms): try again then |
| `RATE_LIMITED` | 429 | the mode's limits (`auto_hour`, `auto_day`, `auto_chat`), then `followup_chat` (one follow-up per chat in `WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS`) and `followup_day` (`WA_AUTOREPLY_FOLLOWUP_PER_DAY`), all with `detail.retryAfterMs` |
| `AUTOREPLY_NEW_CONTACT` | 409 | the gate sees the chat as a first contact (`NEVER_CONTACTED`); the draft is discarded |

Any message from the account counts as an answer: one the mode sent or one a human sent
from the phone or the dashboard (once the takeover pause is over). A reaction is not a
message here, on either side: a thumbs up from the phone is no answer of the account, and a
reaction from the person neither counts as writing after the answer nor resets
`AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT`. The one exception is the mode's own reaction
(`POST /auto/react`): the message it is on counts as answered. The gate's own errors can come back as for
`/auto/reply`.

A follow-up is a send of the mode: it uses up `WA_AUTOREPLY_PER_HOUR`,
`WA_AUTOREPLY_PER_DAY` and both per chat intervals, counts in the automatic pause after
failures and is held back in the queue like a reply. It is also held back when the person
writes before its first message goes out (`send.cancelled` with `reason:
"autoreply_held"`). A follow-up that delivered nothing (held back or failed before its first
message) does not count in `followup_chat`, `followup_day` nor
`AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT`. Once the person answers it, the next message is a
normal reply through `/auto/reply`, and the count of follow-ups without an answer starts
again.

### POST /auto/stage

Takes only the autoreply token. Puts a person's chat in a stage: one of the labels listed in
`WA_AUTOREPLY_STAGES` ([ADR 0016](adr/0016-organize-chats-and-label-their-stage.md)).

```json
{ "chatJid": "5511999998888@s.whatsapp.net", "stage": "Proposta" }
```

```json
{ "chatJid": "123456789012345@lid", "stage": "Proposta", "removed": ["Novo"], "changed": true }
```

The label of the stage goes on and the labels of the other stages come off; `removed` has
the stages the chat was in. Other labels stay. `changed: false` means that the chat was
already in that stage. Any other field in the body is `400 VALIDATION`.

It sends no message, so quiet hours and the limits of the mode do not apply. It is refused
as a reply is with `AUTOREPLY_DISABLED`, `AUTOREPLY_PAUSED`, `AUTOREPLY_NOT_DIRECT_CHAT`,
`AUTOREPLY_BLOCKED`, `AUTOREPLY_CHAT_PAUSED` and `AUTOREPLY_TAKEOVER`, and also with:

| Code | HTTP | When |
|---|---|---|
| `AUTOREPLY_STAGES_NOT_SET` | 409 | `WA_AUTOREPLY_STAGES` is empty |
| `AUTOREPLY_STAGE_UNKNOWN` | 400 | the stage is not in the list (`detail.stages`) |
| `AUTOREPLY_STAGE_LABEL_MISSING` | 409 | the account has no label with that name, or the labels were not read yet (`detail.synced: false`) |
| `AUTOREPLY_NEW_CONTACT` | 409 | the person never wrote in this chat |

### POST /auto/react

Takes only the autoreply token. Reacts with an emoji to the latest message of a person, for
one that asks for no answer ([ADR 0018](adr/0018-reactions-in-the-autoreply-mode.md)).

```json
{ "chatJid": "5511999998888@s.whatsapp.net", "messageId": "3AEB9C6D2F1A", "emoji": "🙏" }
```

It answers with the same three fields: `chatJid` is the canonical chat, and `emoji` is
written as in the list. The emojis are 👍 🙏 ❤️ 😄 🎉 👏 👋, with or without the variation
selector. Any other field in the body is `400 VALIDATION`.

A reaction is not a send: it does not use up the limits of the mode, and there is at most one
per message. It is refused as a reply is with `AUTOREPLY_DISABLED`, `AUTOREPLY_PAUSED`,
`AUTOREPLY_NOT_DIRECT_CHAT`, `AUTOREPLY_BLOCKED`, `AUTOREPLY_CHAT_PAUSED`,
`AUTOREPLY_TAKEOVER`, `AUTOREPLY_NOT_INBOUND`, `AUTOREPLY_INBOUND_STALE`,
`AUTOREPLY_ALREADY_ANSWERED` (also when the mode or a human already reacted) and
`AUTOREPLY_QUIET_HOURS`, and also with:

| Code | HTTP | When |
|---|---|---|
| `AUTOREPLY_REACTION_EMOJI` | 400 | the emoji is not in the list (`detail.emojis`) |
| `AUTOREPLY_REACTION_NOT_LATEST` | 409 | the message is not the latest of the chat, or was deleted |

### POST /auto/stages/labels

Creates on the account the labels of `WA_AUTOREPLY_STAGES` that do not exist yet
([ADR 0017](adr/0017-create-the-labels-of-the-stages-from-the-command-line.md)). It takes the
API token and no body: `whats-bridge auto create-labels` is what calls it.

```json
{ "created": ["Novo", "Proposta"] }
```

`created` is `[]` when every stage already has its label. It is refused with
`AUTOREPLY_DISABLED`, `AUTOREPLY_STAGES_NOT_SET` or `LABELS_NOT_SYNCED`.

### GET /auto

The state of the mode, with the API token. `?chat=<jid>` adds the state of that chat.

```json
{
  "enabled": true,
  "paused": false,
  "pausedReason": null,
  "changedAt": 1765400000000,
  "active": true,
  "limits": {
    "perHour": 60,
    "perDay": 300,
    "chatMinIntervalMs": 20000,
    "inboundWindowMs": 600000,
    "maxChars": 1500,
    "takeoverPauseMs": 43200000,
    "ownerPerHour": 20,
    "approvalWindowMs": 1800000,
    "approvalConversationMs": 86400000
  },
  "counters": {
    "sentLastHour": 4,
    "sentLastDay": 31,
    "refusedLastHour": 2,
    "attemptsInWindow": 1,
    "failedInWindow": 0,
    "ownerSentLastHour": 1,
    "approvalsUsedLastHour": 0
  },
  "pausedChats": [
    { "chatJid": "5511999998888@s.whatsapp.net", "paused": true, "reason": "manual", "pausedUntil": null }
  ],
  "owner": "+55 51 ****-0000",
  "followUp": {
    "enabled": true,
    "active": true,
    "perDay": 20,
    "chatIntervalMs": 259200000,
    "inboundWindowMs": 2592000000,
    "maxUnanswered": 2,
    "sentLastHour": 0,
    "sentLastDay": 3,
    "refusedLastHour": 1
  },
  "stages": [{ "name": "Novo", "hasLabel": true }, { "name": "Proposta", "hasLabel": false }],
  "stagesSynced": true,
  "chat": null
}
```

`enabled` is `WA_AUTOREPLY_ENABLED`; `paused` is the global switch, kept across restarts;
`active` is both together. `owner` is the owner's chat, masked, or `null` when
`WA_AUTOREPLY_OWNER_JID` is empty; `counters.approvalsUsedLastHour` counts the replies
released by an owner approval in the last hour; `limits.ownerPerHour` and `counters.ownerSentLastHour`
are its limit and use. `counters.attemptsInWindow` and `counters.failedInWindow` are the
replies of the last 10 minutes and how many failed to send, what the automatic pause looks
at. `followUp` is the [follow-up](#post-autofollow-up): `enabled` is
`WA_AUTOREPLY_FOLLOWUP_ENABLED`, `active` adds the mode being active, its limits, and the
follow-ups of the last hour and day (only those that delivered something) and the follow-ups
refused in the last hour; `maxUnanswered` is `WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED`.
`counters.sentLastHour` and `counters.sentLastDay` include the follow-ups;
`counters.refusedLastHour` counts only the refused replies, so a refused follow-up counts
once, in `followUp.refusedLastHour`, and a refused stage is only in the audit. `stages` is
`WA_AUTOREPLY_STAGES`, `[]` when empty; `hasLabel: false` means that the label has to be
created on the phone, unless `stagesSynced` is `false`: then the labels were not read from
WhatsApp yet, and nothing is known about them. `pausedChats` lists the chats paused by hand. `chat` is an `AutoReplyChatView`
(`{ chatJid, paused, reason, pausedUntil }`, `reason` being `manual`, `takeover` or `null`),
or `null` without `?chat=`.

### POST /auto/pause and /auto/resume

The global switch, with the API token. Both answer like `GET /auto` and leave an
`autoreply.paused` or `autoreply.resumed` audit event. Resuming a daemon that runs without
`WA_AUTOREPLY_ENABLED=true` is `409 AUTOREPLY_DISABLED`. Pausing always works.

The mode also pauses itself, with `pausedReason: "send_failures"`, when at least 5 replies
started in the last 10 minutes and more than 20% of them failed to send. Refusals do not
count. It stays paused until resumed.

### GET /auto/chats

The chats the mode is looking after, with the API token, for the dashboard's "Automatic
replies" section. A chat is listed when the mode delivered a message to it in the window,
when it is paused by hand, when the owner has an open consultation about it, or when the
person wrote within `WA_AUTOREPLY_INBOUND_WINDOW_SECONDS` (the mode may answer it now).
Only person chats; the owner's chat is left out. Newest first, at most 100.

```json
{
  "windowMs": 86400000,
  "conversationsLastDay": 14,
  "consults": { "lastDay": 2, "open": 1 },
  "counts": { "all": 8, "on": 4, "waiting": 1, "takeover": 2, "paused": 1 },
  "truncated": false,
  "chats": [
    {
      "chatJid": "333333333333333@lid",
      "phoneJid": "5511999998888@s.whatsapp.net",
      "name": "Ana",
      "state": "waiting",
      "pausedUntil": null,
      "consult": { "askedAt": 1765400000000 },
      "last": { "from": "bot", "ts": 1765399990000 },
      "messages": [
        { "id": "3EB0A1", "ts": 1765399900000, "from": "person", "type": "text", "text": "Can you refund December?", "deleted": false },
        { "id": "3EB0A2", "ts": 1765399990000, "from": "bot", "type": "text", "text": "Let me check and I will tell you", "deleted": false }
      ]
    }
  ]
}
```

`windowMs` is 24 hours, or `WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES` when longer.
`conversationsLastDay` counts the chats the mode delivered a message to in the last 24
hours. `consults.lastDay` counts the consultations of the owner (`consultForChat`) delivered
in the last 24 hours, and `consults.open` those not answered yet by a reply the owner
approved, within `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS`. `counts` covers every chat the
mode is looking after, even past the first 100 (`truncated: true`); the order is by the
latest message of the chat that is not a reaction, and only the first 100 carry their name
and messages.

Each chat has:

- `chatJid`, the canonical chat, and `phoneJid`, the real phone behind a LID when known
  (`null` otherwise). Both are raw, like `GET /chats`: the dashboard masks the number.
- `name`, the chat or contact name, or `null`.
- `state`: `paused` (by hand, `pausedUntil` set or `null` until resumed), `takeover` (a
  human answered; `pausedUntil` is when the mode comes back by itself), `waiting` (the owner
  has an open consultation about the chat) or `on`. A manual pause wins over a takeover,
  which wins over a consultation. The mode's own global pause is in `GET /auto`.
- `consult.askedAt`, when the open consultation was delivered to the owner, or `null`.
- `messages`, the latest 3 messages, oldest first, without reactions. `from` is `person`,
  `bot` (sent by the mode) or `you` (sent by the account outside the mode: the phone, the
  dashboard or an agent). `text` is the text or the caption, `null` for media without one
  and for a deleted message (`deleted: true`). `last` is the latest of them.

A takeover in a chat the mode did not write to in the window is not listed: the mode was
not looking after it.

### POST /auto/chats/:jid/pause and /auto/chats/:jid/resume

Pauses or resumes the mode in one chat, with the API token. The pause takes an optional
`{ "minutes": 60 }` (1 to 525600); without it the chat stays paused until resumed. Resuming
also ends a takeover: only messages from a human after the resume pause the chat again. Both
answer `{ "chat": AutoReplyChatView }` and leave an `autoreply.paused` or
`autoreply.resumed` audit event with `detail.scope: "chat"`. A group or other non person
chat is `400 AUTOREPLY_NOT_DIRECT_CHAT`.

### Audit events of the mode

| Action | When | `detail` |
|---|---|---|
| `autoreply.sent` | a reply or a follow-up was confirmed | `sendId`, `draftId`, `bubbles`, `replyToMessageId`, `owner: true` for a message to the owner's chat, and `consultFor` for a consultation, and `ownerApproval: true` with `ownerApprovalMessageId` for a reply the owner released, `kind: "followup"` for a follow-up |
| `autoreply.refused` | a reply, a follow-up, a stage or a reaction was refused | `code`, `scope` for `RATE_LIMITED`, `reason` when the refusal has one, `kind: "followup"` for a follow-up, `kind: "stage"` for a stage, `kind: "reaction"` for a reaction |
| `autoreply.stage` | a chat changed stage | `stage`, `removed` |
| `autoreply.reacted` | the mode reacted to a message | `messageId`, `emoji` |
| `autoreply.labels_created` | the labels of stages were created on the account | `labels` |
| `autoreply.paused` | the mode or a chat was paused | `scope` (`global` or `chat`), `reason`, and `pausedUntil` or the failure counts |
| `autoreply.resumed` | the mode or a chat was resumed | `scope` |
| `autoreply.takeover` | a human started answering a chat | `messageId`, `source` (`whatsapp` for the phone or another device, `gate` for the dashboard or an agent), `agent`, `pausedUntil` |

The text of a reply is never logged; the gate's own `draft.created` and `send.*` events are
recorded for each reply as for any send.

## Metrics and status

### Metrics

Each API call is recorded in `metrics_calls` with the agent, the tool (from `X-WA-Tool`) or
the route, the duration and a status: `denied` for 401, 403 and 429, `error` for other 4xx
and 5xx, `ok` otherwise. A request that matches no route is recorded as `unmatched`, never
with its URL. Not recorded:

- calls from the agent `dashboard` (it polls every 10 seconds), except its calls to
  `/send/*` and `/gate/drafts/*`, which are recorded like any other agent's;
- static files under `/dashboard`;
- `/health`;
- `/events` (a long connection would look like a slow call);
- requests without a valid token to a route that does not exist.

### GET /metrics/summary

`window` is in milliseconds, default `86400000` (24 hours).

```json
{
  "windowMs": 86400000,
  "generatedAt": 1765400000000,
  "totals": {
    "calls": 120, "errors": 3, "sends": 4, "cancels": 0,
    "blocked": 1, "mediaProcessed": 6, "messagesRead": 40
  },
  "previousTotals": {
    "calls": 90, "errors": 1, "sends": 2, "cancels": 1,
    "blocked": 0, "mediaProcessed": 2, "messagesRead": 30
  },
  "byAgent": [
    { "agent": "my-agent", "calls": 110, "errors": 3, "sends": 4,
      "p50Ms": 12, "p95Ms": 480, "lastCallAt": 1765399000000 }
  ],
  "byTool": [
    { "tool": "wa_read_messages", "calls": 40, "errors": 0, "p95Ms": 35 }
  ],
  "timeline": [
    { "bucketTs": 1765396800000, "calls": 12, "sends": 1, "errors": 0 }
  ],
  "session": { "state": "open", "me": { "jid": "...", "name": "..." },
               "qrDataUrl": null, "since": 1765300000000, "lastError": null }
}
```

`previousTotals` covers the window right before this one, for trends. `lastCallAt` is
`null` when an agent only appears in the audit.

### GET /metrics/calls

`limit` defaults to 100. Newest first.

With `errors=true`, only calls with status `error` from the last `window` milliseconds
(default `86400000`) are listed: the same calls `totals.errors` of
`GET /metrics/summary?window=<same window>` counts. `denied` calls are not included.
`window` is ignored without `errors=true`.

```json
{
  "calls": [
    { "id": 812, "ts": 1765400000000, "traceId": "2f6c...", "agent": "my-agent",
      "tool": "wa_send_text", "durationMs": 41, "status": "ok", "error": null }
  ]
}
```

### GET /metrics/audit

`limit` defaults to 100. The audit is append only.

```json
{
  "events": [
    { "id": 301, "ts": 1765400000000, "traceId": "2f6c...", "agent": "my-agent",
      "action": "send.confirmed", "chatJid": "5511999998888@s.whatsapp.net",
      "outcome": "ok", "detail": { "sendId": "Zr1k0c8fQ2mW" } }
  ]
}
```

`action` is one of `draft.created`, `draft.expired`, `send.confirmed`, `send.completed`,
`send.cancelled`, `send.failed`, `send.blocked`, `message.edited`, `message.deleted`,
`media.materialized`, `session.paired`, `session.lost`, `alias.set`, `profile.changed`,
`chat.organized`, `chat.labeled`, `chat.forgotten`, or one of the
[autoreply mode](#audit-events-of-the-mode). `outcome` is `ok`,
`error` or `denied`.

### GET /status

Health of the installation. Nothing in it is a secret.

```json
{
  "version": "0.1.0",
  "pid": 41233,
  "node": "go1.26.0",
  "startedAt": 1765300000000,
  "service": "launchd (local.whats-bridge)",
  "schemaVersion": 6,
  "dbBytes": 48211968,
  "media": { "bytes": 912334112, "files": 1840, "measuredAt": 1765400000000 },
  "retention": {
    "messagesDays": 0,
    "mediaDays": 30,
    "metricsDays": 30,
    "last": { "at": 1765390000000, "result": { "messages": 0, "mediaFiles": 12, "calls": 300, "drafts": 4 } }
  },
  "historyDays": 7,
  "mediaQueue": { "running": 1, "queued": 0, "max": 10 },
  "eventStreams": 1,
  "whisperModel": { "name": "ggml-large-v3-turbo.bin", "present": true },
  "stateDirMode": "700",
  "whatsappQuota": "ok"
}
```

- `node` keeps its original field name for compatibility with existing clients and carries
  the runtime version.
- `service` is `launchd (<label>)`, `systemd`, `docker` or `null`.
- `media` is measured at most once a minute.
- `retention.last` is `null` until the first run.
- `stateDirMode` is the octal mode of the state directory (`700` expected), or `null`.
- `whatsappQuota` is the result of the last new conversation quota check, `unknown` when
  the last query failed. It is new in whats-bridge.

### GET /instances

The accounts on this machine, for the dashboard account selector, in the order of
`WA_BRIDGE_INSTANCES`. Without that variable, only this instance.

```json
{
  "instances": [
    { "port": 7790, "publicPort": null, "label": "Personal", "color": "#22c55e",
      "state": "open", "self": true },
    { "port": 7791, "publicPort": 8445, "label": "Business", "color": "#f59e0b",
      "state": "offline", "self": false }
  ]
}
```

`state` is a session state, `offline` or `unknown`. Other instances are queried through
their `/health` and their answers are validated before being shown.

## Real phone behind a LID (`phoneJid` and `senderPhoneJid`)

When a contact replies, the chat may arrive addressed by LID (`<id>@lid`), separate from the
chat addressed by phone (`<digits>@s.whatsapp.net`). So that an HTTP consumer can join the
two, the API returns the real phone number when it is known:

- `GET /chats`: each `ChatSummary` has `phoneJid`, set only when `jid` ends in `@lid` and
  the phone is known, otherwise `null`.
- `GET /messages`: each `StoredMessage` has `senderPhoneJid`, set only when `senderJid` ends
  in `@lid` and the phone is known, otherwise `null`. Your own messages have
  `senderJid: null`, so `senderPhoneJid: null`.

The format is a phone JID, `"5511999998888@s.whatsapp.net"`; the E.164 digits are the part
before the `@`.

**This is a deliberate exception, and only in the HTTP API.** The project convention is that
derived numbers leave the daemon masked (`ContactMatch`, `GroupMember`, gate previews).
These two fields are the exception for integrations: the HTTP API requires the Bearer token
and listens only on `127.0.0.1`. The MCP tools (`wa_list_chats`, `wa_read_messages`)
**remove** `phoneJid` and `senderPhoneJid` before returning results to the agent, because
the agent reads untrusted content and does not need full numbers.
