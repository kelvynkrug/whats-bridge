# 7. Serialize the send gate

Status: Accepted

Date: 2026-12-11

## Context

The send gate is the security boundary of the project: no message leaves without a draft,
a human looking at the preview, and a single use confirm token. It enforces one active
draft per chat and volume limits (per hour, per day, per chat interval, new contacts per
day, WhatsApp's own quota), checked at draft and again at confirm.

In the earlier Node.js bridge built on Baileys, the daemon ran on Node's single threaded
event loop, and the gate's checks used synchronous SQLite calls. Between "count the sends
in the last hour" and "insert the send", no other request could run. The token itself was
consumed with an atomic `UPDATE ... WHERE status = 'pending'`, but the limits relied on that
implicit serialization.

Go's `net/http` serves each request on its own goroutine. Without explicit coordination, N
confirms arriving together can each count N-1 recent sends, each pass the limit, and each
send. The same race applies to the one draft per chat rule.

## Decision

Each gate has one `sync.Mutex` that covers **validating, consuming the token in SQLite and
recording the send**, in `draft` (one active draft per chat) and in `confirm`.

- The human delay runs outside the mutex. Holding a lock for up to 45 seconds would
  serialize unrelated chats for no reason.
- The WhatsApp quota query ([ADR 0008](0008-message-capping-via-mex-query.md)) is a network
  call; it runs before taking the mutex and its result feeds the validation.
- The token is still consumed atomically in SQLite, as a second line of defense.
- The nine gate invariants of the original design hold unchanged.

A test runs N parallel confirms under `go test -race` with the hourly limit set to N-1 and
expects exactly one `RATE_LIMITED`.

## Consequences

- Limits mean what they say under concurrency.
- Draft and confirm calls are serialized per daemon. They are short (local SQLite and in
  memory checks), so the throughput cost is negligible for a single account.
- The mutex protects one daemon only. Two daemons linked to the same account, such as the
  earlier bridge and whats-bridge side by side, still count separately
  ([ADR 0009](0009-run-side-by-side-with-the-earlier-bridge.md)).
- Any new validation added to the gate must run inside the critical section, and any new
  network call must run before it. Reviewers should check both.
