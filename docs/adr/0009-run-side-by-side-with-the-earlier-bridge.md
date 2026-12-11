# 9. Run side by side with the earlier bridge

Status: Accepted

Date: 2026-12-11

## Context

People moving from an earlier Node.js bridge built on Baileys want to compare the two
before switching: read the same chats, run the same searches, check media and transcripts,
send a test message. Doing that safely requires both daemons running on the same machine
at the same time, possibly linked to the same WhatsApp account.

The failure mode to avoid is two processes driving one linked device. When two clients
use the same credentials, WhatsApp replaces one stream with the other and may unlink the
device (`device_removed`). A daemon that opens its session before discovering that its
port is busy has already done the damage.

## Decision

whats-bridge is built to coexist with the Node.js bridge, and with other instances of
itself:

- **Its own defaults.** State in `~/.whats-bridge`, port `7790`, `WA_BRIDGE_URL`
  `http://127.0.0.1:7790`, device name `whats-bridge`. It pairs as a separate linked
  device; it never reuses the earlier bridge's session.
- **One daemon per state directory.** The daemon takes an exclusive `flock` on
  `$WA_BRIDGE_HOME/.lock` at boot and exits if it is held.
- **Listen before connect.** The HTTP listener is opened before the WhatsApp connection,
  so a busy port fails the boot before any session is touched.
- **Refuse Baileys state.** A state directory containing a Baileys `auth/` directory
  belongs to the earlier bridge and is refused, so a misconfigured `WA_BRIDGE_HOME` cannot
  make both daemons manage the same files.
- **`StreamReplaced` is fatal.** If WhatsApp reports that another client replaced this
  stream, the daemon logs it, does not reconnect, and shows the reason in its status.
  Reconnecting would start a loop of two clients replacing each other.
- **Both daemons may send.** We do not try to detect or block the other daemon. When both
  are linked to the same account, each enforces its own volume limits, so the effective
  limit on the account is the sum. This is documented in the installation and operations
  guides, which recommend using one daemon at a time for sending.

## Consequences

- A side by side trial is safe by construction against the double session failure, and
  the migration path is: install next to the earlier bridge, import its database
  ([ADR 0010](0010-import-baileys-based-databases.md)), pair, compare, then stop the earlier
  bridge and unlink its device from the phone.
- The account shows two linked devices during the trial.
- Rate limits are per daemon, not per account. The risk is mitigated only by documentation,
  by choice: coordinating two different programs would add a cross-project protocol for a
  temporary situation.
- The same mechanisms (lock, separate state directories and ports, listen before connect)
  make several whats-bridge instances for different accounts safe on one machine.
