# 5. Two SQLite databases with modernc

Status: Accepted

Date: 2026-12-11

## Context

whats-bridge has two kinds of persistent state with very different properties:

- **Application data**: chats, messages, contacts, media metadata, drafts, sends, audit,
  metrics. Its schema is ours, it has versioned migrations inherited from the earlier
  Node.js bridge built on Baileys, and it is useful to back up, inspect and import.
- **Session data**: device identity keys, Signal sessions, pre-keys, app state keys, the
  LID map. whatsmeow owns its schema through `sqlstore`. Anyone holding it can impersonate
  the linked device. In the Node.js bridge this was the Baileys `auth/` directory.

whatsmeow needs a `database/sql` driver for SQLite. The two common choices are
`github.com/mattn/go-sqlite3`, which wraps the C library through cgo, and
`modernc.org/sqlite`, a pure Go translation of SQLite that includes FTS5.

## Decision

Two database files in the state directory:

- `wa.db`: the application database, with the original schema and migrations 1 to 6,
  including the FTS5 indexes. Writes are serialized with `SetMaxOpenConns(1)` or
  `_txlock=immediate`.
- `session.db`: the whatsmeow `sqlstore`, opened with `sqlstore.New(ctx, "sqlite", dsn)`
  and the DSN pragmas
  `_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)`. It is a
  secret, together with its `-wal` and `-shm` files, and is chmod `600` at boot.

Both are opened with `modernc.org/sqlite`.

We do not use the mattn driver because it requires cgo, which breaks the static,
cross-compiled single binary ([ADR 0003](0003-single-go-binary-with-subcommands.md)) and
requires a C toolchain for every target. We do not use a single database because mixing
the secret session tables with the application data would make every backup, import,
inspection or bug report of `wa.db` a potential credential leak, and would tie our
migrations to whatsmeow's.

## Consequences

- `CGO_ENABLED=0` builds for every platform from one machine.
- The `_foreign_keys=on` parameter shown in whatsmeow's documentation is specific to mattn
  and is silently ignored by modernc. Using the `_pragma=` form is required; a test checks
  that foreign keys are actually enabled on `session.db`.
- `wa.db` can be backed up, copied and attached to bug reports after a privacy review;
  `session.db` never.
- modernc is slower than the C library on heavy workloads. For a single account the
  difference is not measurable in practice.
- Two files means two `Close` calls at shutdown and two places to check permissions.
