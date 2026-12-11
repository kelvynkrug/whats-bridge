# 6. Store raw messages as WebMessageInfo protojson

Status: Accepted

Date: 2026-12-11

## Context

`messages.raw_json` keeps the original message next to the normalized columns. It is used
to download media later, to rebuild reactions and read receipts with the full message key
(in groups the `participant` is required), to reapply edits and revokes, to answer retries
as a fallback, and by SQL in migrations 3 and 5, which match JSON paths such as
`$.message.protocolMessage.type`,
`$.message.messageContextInfo.messageAssociation.associationType` and `$.key`.

The earlier Node.js bridge built on Baileys stored what Baileys produces: a
`WebMessageInfo`-like object serialized with `JSON.stringify`, with lowerCamel field names,
numeric enums, timestamps sometimes as `Long` objects and bytes as
`{ "type": "Buffer", "data": [...] }`.

whatsmeow delivers a message as an `events.Message` with an `Info` struct and a protobuf
`Message`, which is a different shape. Storing a whatsmeow specific format would break the
SQL above and make imported rows from the earlier bridge a second format to support
forever.

## Decision

`raw_json` holds the `protojson` encoding of a `waWeb.WebMessageInfo` built from the
event's `Info` and its `RawMessage`, still wrapped (so view-once stays detectable), encoded
with lowerCamel JSON names and `UseEnumNumbers: true`.

The importer ([ADR 0010](0010-import-baileys-based-databases.md)) normalizes imported rows
into the same encoding: `messageTimestamp` from integer, string or `Long`, bytes from
`{type:'Buffer',data}` or base64, parsed with `DiscardUnknown`. It does not use
whatsmeow's `ParseWebMessage`, which requires a logged in session.

## Consequences

- One format for new and imported rows. The JSON path SQL keeps working unchanged.
- Reading a stored message back is `protojson.Unmarshal` into `WebMessageInfo`, which
  gives whatsmeow everything it needs to download media or rebuild a key.
- Bytes are base64 in protojson rather than Baileys' Buffer objects, so `raw_json` is not
  byte identical to the earlier bridge's. Nothing in the contract exposes it.
- A codec with golden fixtures (Baileys JSON in, protojson out) is part of the store and is
  tested from the first phase.
- When a message is deleted for everyone, `raw_json` is reduced to the `key` only, as
  before.
