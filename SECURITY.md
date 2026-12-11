# Security Policy

whats-bridge has access to a personal WhatsApp account and can send messages on its
owner's behalf. We take security reports seriously and appreciate the time you spend on
them.

## Supported versions

The project is pre-1.0. Only the **latest release** receives security fixes. If you are
running an older version, please upgrade before reporting, and check whether the problem
still happens.

| Version        | Supported |
| -------------- | --------- |
| Latest release | Yes       |
| Older releases | No        |

## Reporting a vulnerability

Please **do not open a public issue** for security problems.

Report privately through GitHub's private vulnerability reporting:

<https://github.com/kelvynkrug/whats-bridge/security/advisories/new>

A good report includes:

- the whats-bridge version and operating system
- a description of the issue and its impact
- steps to reproduce, or a proof of concept
- any suggested fix, if you have one

Please redact phone numbers, message content, tokens and session data from anything you
send.

## Scope

We are especially interested in:

- **Send gate bypass:** any way to send a message, reaction, edit, deletion or media
  without the two-step human confirmation.
- **Token leaks:** the local API token or other credentials exposed through logs, error
  messages, files with loose permissions, or API responses.
- **Authentication bypass on the local API:** reaching protected endpoints without a valid
  token, or from outside the loopback interface when the daemon is configured not to allow
  it.
- **Path traversal in media handling:** reading or writing files outside the media
  directory through crafted file names, message IDs or API parameters.
- **Injection from incoming message content:** paths where text, captions, contact names
  or other data sent by third parties can trigger actions, alter tool output in a way that
  escalates privileges, or otherwise be treated as instructions instead of data.
- **Session secret exposure:** leaking the WhatsApp session keys or the device store.

## Out of scope

- WhatsApp account bans or restrictions caused by misuse, such as bulk messaging, spam or
  running two sessions with the same credentials.
- Vulnerabilities in [whatsmeow](https://github.com/tulir/whatsmeow) itself. Please report
  those upstream. If the issue affects whats-bridge in a specific way, you can still tell
  us so we can update or mitigate.
- Issues that require an attacker who already has full access to the user's machine or
  account.

## What to expect

This is a small project maintained on a best effort basis. We aim to:

- acknowledge your report within **7 days**
- keep you informed while we investigate and work on a fix
- credit you in the release notes, unless you prefer to stay anonymous

Please give us a reasonable amount of time to release a fix before disclosing the issue
publicly.
