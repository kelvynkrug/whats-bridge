# 17. Create the labels of the stages from the command line

Status: Accepted

Date: 2026-12-21

## Context

[ADR 0016](0016-organize-chats-and-label-their-stage.md) left the creation of labels to the
owner, on the phone. The stages of the autoreply mode need labels with the exact names of
`WA_AUTOREPLY_STAGES`, on each account, and typing them again by hand is where they go wrong.

WhatsApp identifies a label by a small number chosen by the device that creates it. A number
already in use changes that label instead of creating one. WhatsApp Business comes with
labels that are not in the app state until the owner uses them.

## Decision

- `whats-bridge auto create-labels` creates the labels of the configured stages that the
  account does not have, through `POST /auto/stages/labels`. This changes one point of ADR
  0016; the rest of it stands.
- The route takes the API token and no name, so it cannot create anything outside
  `WA_AUTOREPLY_STAGES`. The autoreply token does not reach it and no MCP tool offers it.
- The daemon reads the labels from WhatsApp right before it creates one, and picks a number
  from 100 up, above every number the account ever used, deleted labels included.
- It never renames or deletes a label.

## Consequences

- The contract grows by one additive route
  ([ADR 0004](0004-keep-a-stable-http-and-mcp-contract.md)).
- Running the command again creates nothing.
- The color is chosen by the daemon; the owner changes it on the phone.
