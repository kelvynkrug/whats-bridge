# Operations

Everything here applies to one instance. For another instance, put
`WA_BRIDGE_HOME=<its folder>` in front of each command (see
[`installation.md`](installation.md#multiple-accounts)).

## The golden rule: one daemon per state folder

A WhatsApp session must be owned by exactly one process. Two processes using the same
credentials get the session dropped by WhatsApp and you have to pair again. The daemon
takes a lock on `$WA_BRIDGE_HOME/.lock` at boot and exits if it is already held, and it
binds the HTTP port before touching the session, so a second process fails early. Still:
pick one way of running each instance (manual `start`, service, or Docker) and never mix
them.

## Lifecycle

| Command | What it does |
|---|---|
| `whats-bridge start` | starts the daemon in the background, or starts the service if one is installed |
| `whats-bridge stop` | stops it (with a service installed, unloads it until the next login or `start`) |
| `whats-bridge restart` | stops and starts again; required after changing the `.env` or upgrading the binary |
| `whats-bridge status` | process, port and WhatsApp session state |
| `whats-bridge logs` | follows the daemon log |
| `whats-bridge token` | prints the API token (`-copy` copies it to the clipboard instead) |
| `whats-bridge auto on\|off\|status` | resumes, pauses or shows the [autoreply mode](#autoreply-mode); `auto pause -chat <jid>` and `auto resume -chat <jid>` act on one chat; `auto create-labels` creates the labels of the [stages](#autoreply-mode) that are missing |
| `whats-bridge open` | opens the dashboard, already authenticated |
| `whats-bridge pair` | shows a QR code to link the device; on a linked account it asks first, because relinking unlinks the current device (`-yes` skips the question) |
| `whats-bridge doctor` | full health check of the installation |
| `whats-bridge service install\|status\|uninstall` | manages the launchd or systemd user service |
| `whats-bridge import --from <dir>` | imports the state folder of a Baileys-based bridge (daemon must be stopped) |
| `whats-bridge daemon` | runs the daemon in the foreground; this is what services and Docker run |
| `whats-bridge mcp` | stdio MCP server, started by each agent |

While the daemon is running, `pair`, `status` and `doctor` talk to it only over HTTP and
never open the database or the session themselves.

`stop` and `restart` signal the pid in `daemon.pid` only after proving it is this
instance's daemon: the instance lock must be held, and when `lsof` is available the pid
must be the one listening on the port. A pid file left behind by a crash is removed
without signalling anything, so a reused pid never gets killed.

`open` passes the token to `open` (macOS) or `xdg-open` in the URL fragment. The fragment
never reaches the server and the dashboard removes it from the address bar, but for a
moment the full URL is visible to other local users in the process list. On a shared
machine, open the dashboard by hand and paste the token instead
(`whats-bridge token -copy`).

Shutdown on `SIGTERM` or `SIGINT` closes the API and the event stream, cancels sends that
are still waiting and media jobs in progress (killing ffmpeg and whisper-cli), disconnects
from WhatsApp without logging out, and closes the databases. If that takes more than 8
seconds the process exits with status 1.

## Logs

The main log is `$WA_BRIDGE_HOME/logs/daemon.log`, in JSON Lines, one event per line,
with a `traceId` per HTTP request and secrets redacted.

```bash
whats-bridge logs                                              # follow
jq 'select(.level == "ERROR")' ~/.whats-bridge/logs/daemon.log | tail -n 50
jq 'select(.traceId == "<trace-id>")' ~/.whats-bridge/logs/daemon.log
```

On macOS the service also writes launchd stdout and stderr files in the same folder. On
Linux, `journalctl --user -u whats-bridge -f` shows what systemd captured.

`LOG_LEVEL=debug` turns on the daemon's debug logs and raises whatsmeow from `warn` to
`info`. whatsmeow protocol logs (raw nodes) need `WA_PROTOCOL_DEBUG=true` (default `false`)
on top of `LOG_LEVEL=debug`. Protocol logs can contain session secrets: do not share them,
and turn the flag off when you are done.

## Status and doctor

`whats-bridge status` shows whether the process is up, which port it uses, whether it runs
under a service, and the session state (connected, waiting for pairing, logged out, or a
fatal reason such as a replaced stream).

`whats-bridge doctor` goes further: binary and state folder permissions, ffmpeg,
`whisper-cli` and model file, database schema version, service configuration, port, and
whether the state folder or daemon of a Baileys-based bridge is in the way. Run it first
when something looks wrong, and include its output (it contains no secrets) when you open
an issue.

The dashboard shows the same information plus pending drafts (which you can approve or
discard), sends in progress (which you can cancel), live incoming messages, metrics per
agent and per tool, and the audit trail. Its unread inbox lets you read a conversation and
reply: the reply shows the same preview an agent gets and only goes out after you confirm
it. Sends made from the dashboard appear in the audit trail under the agent `dashboard`.

## State folder and backups

```
~/.whats-bridge/
├── session.db     whatsmeow session store (SECRET), plus session.db-wal and -shm
├── token          local API token, chmod 600 (SECRET)
├── wa.db          chats, messages, contacts, drafts, sends, audit, metrics
├── media/         downloaded media, transcripts and keyframes
├── models/        whisper model
├── logs/          daemon.log
├── .env           optional, settings for this instance
├── account.json   optional, label, description and color of this instance
└── blocklist.json optional, JIDs to never send to
```

The daemon reapplies `chmod 700` to the folder and `600` to `session.db` at every boot.

**Backing up `wa.db`.** This works with the daemon running:

```bash
sqlite3 ~/.whats-bridge/wa.db ".backup $HOME/.whats-bridge/wa.db.bak"
```

**Backing up `session.db`.** Stop the daemon first and copy `session.db` together with its
`-wal` and `-shm` files. Treat the copy exactly like the original: it is a full credential
for your WhatsApp account. Store it encrypted or not at all. Restoring an old session
copy after the device has been used elsewhere may not work; pairing again is always an
option.

**Safe to delete:** `media/` (files can be downloaded again while WhatsApp still keeps
them; transcripts stay in the database) and `logs/`.

**Deleting `session.db`** unlinks the daemon from your account: you will need to pair
again.

Make a backup of `wa.db` before upgrading. The daemon migrates the schema on boot, and you
can check the current version with `sqlite3 ~/.whats-bridge/wa.db "PRAGMA user_version;"`.

## History and retention

When you pair, the phone sends recent history once; the daemon keeps the last
`WA_HISTORY_DAYS` days (default 7). Messages that arrive while the daemon is stopped are
delivered when it reconnects.

Retention runs at boot and every 6 hours. `0` disables an item.

| Variable | Default | What it removes |
|---|---|---|
| `WA_RETENTION_MESSAGES_DAYS` | `0` (never) | messages older than N days, and their media |
| `WA_RETENTION_MEDIA_DAYS` | `30` | media files and profile photos on disk; transcripts stay in the database |
| `WA_RETENTION_METRICS_DAYS` | `30` | per call metrics and expired drafts |

The audit log is never deleted, and retention never touches files outside the media
folder.

To delete the conversation with one person now, for example when they ask for it:

```bash
curl -X POST -H "Authorization: Bearer $(whats-bridge token)" \
  "http://127.0.0.1:7790/chats/5511999998888@s.whatsapp.net/forget"
```

It cannot be undone, and it does not reach WhatsApp or your backups of `wa.db`. See
[`http-api.md`](http-api.md#post-chatsjidforget) for what stays.

Versions before this route left the text of deleted messages in the free space of `wa.db`.
Clear it once, with the daemon stopped and up to twice the size of the file in free disk:

```bash
sqlite3 ~/.whats-bridge/wa.db \
  "PRAGMA secure_delete=ON; VACUUM; INSERT INTO messages_fts(messages_fts) VALUES('rebuild'); INSERT INTO media_fts(media_fts) VALUES('rebuild');"
```

## Search index

Search uses SQLite FTS5 indexes kept up to date by triggers. The daemon never runs
`VACUUM`. If you run it by hand, rebuild the indexes afterwards, with the daemon stopped:

```bash
sqlite3 ~/.whats-bridge/wa.db \
  "INSERT INTO messages_fts(messages_fts) VALUES('rebuild'); INSERT INTO media_fts(media_fts) VALUES('rebuild');"
```

## Quiet hours and send limits

Every send goes through a gate. These limits are counted per daemon instance.

| Variable | Default | Meaning |
|---|---|---|
| `WA_QUIET_HOURS` | `23:00-07:00` | inside this window, confirming a send requires `urgent: true` |
| `WA_SENDS_PER_HOUR` | `10` | sends per hour, across all chats |
| `WA_SENDS_PER_DAY` | `40` | sends per rolling 24 hours |
| `WA_CHAT_MIN_INTERVAL_SECONDS` | `30` | minimum interval between sends to the same chat (`0` disables) |
| `WA_SEND_GAP_MIN_SECONDS` | `60` | sends go out one at a time; before a send to someone other than the last recipient, a random wait of at least this much after the last send ended (`0` with the max at `0` disables) |
| `WA_SEND_GAP_MAX_SECONDS` | `90` | upper bound of that random wait |
| `WA_NEW_CONTACTS_PER_DAY` | `3` | new conversations per 24 hours (`0` blocks them) |
| `WA_DRAFT_TTL_MS` | `300000` | how long a draft can wait for confirmation |
| `WA_SEND_MAX_DELAY_MS` | `45000` | cap on the simulated reading and typing delay of one send |
| `WA_SEND_TYPING` | `false` | show you online and "typing" while a send runs; your phone does not notify during that time |

Before confirming a first contact, the daemon also asks WhatsApp for the account's own
new conversation quota. If WhatsApp reports a temporary lock, the send is refused. If the
check fails, the gate falls back to the local limits and `status` shows the quota as
unknown.

Sends are paced like a person: text is split into a few message bubbles, with reading and
typing time between them, and a window to cancel before the last one goes out. By default
the daemon never shows "typing" and never marks itself as online, so your phone keeps
getting notifications. With `WA_SEND_TYPING=true` it shows "typing" during that time and
goes back offline when the send ends; your phone does not notify while a send runs.

None of this guarantees an account will not be restricted. WhatsApp's rules are not
public; the limits only avoid the most obvious automated patterns.

`blocklist.json` in the state folder lists who can never receive a message or a reaction:

```json
{ "jids": ["5511999998888@s.whatsapp.net", "+55 11 98888-7777", "120363000000000000@g.us"] }
```

Each entry is a JID or a plain phone number with country code; a bare array without the
`jids` key also works. Blocking a phone also blocks the LID address WhatsApp uses for the
same person, and the other way around. Blocked targets are refused both when drafting and
when confirming. The file is read again within 5 seconds of a change. If it cannot be
parsed, nobody in it is blocked and the daemon logs an error
(`blocklist.json is invalid and is being ignored`), so check the log after editing it.

## Autoreply mode

The autoreply mode lets a local program you trust, such as a support bot, answer people
through `POST /auto/reply` without you approving each message
([ADR 0013](adr/0013-autoreply-mode-for-a-trusted-executor.md)). It is the opposite of the
send gate's promise, so it is off unless you turn it on, per daemon.

**Turning it on.** Put `WA_AUTOREPLY_ENABLED=true` in the instance `.env`
(`$WA_BRIDGE_HOME/.env`) and restart that daemon. On the first boot with the mode on, the
daemon creates the mode's token in `$WA_BRIDGE_HOME/autoreply-token` (mode `600`), separate
from the API token in `token`, and logs a warning that the mode is on (with the path of the
token, never the token). If the file has a mode other than `600`, the daemon fixes it at
boot and logs a warning; `whats-bridge doctor` checks it too. Give that file to the program
that answers, and only to it. The token works only on `POST /auto/reply`,
`POST /auto/follow-up`, `POST /auto/stage` and `POST /auto/react`, and those routes take no other token. Never
paste it into a prompt, an MCP configuration or a chat: the language model that writes the
replies must not hold it. To change the token, stop the daemon, delete the file and start it
again with the mode on.

| Variable | Default | Meaning |
|---|---|---|
| `WA_AUTOREPLY_ENABLED` | `false` | turns the mode on for this daemon |
| `WA_AUTOREPLY_PER_HOUR` | `60` | replies in the last hour, across all chats |
| `WA_AUTOREPLY_PER_DAY` | `300` | replies in the last 24 hours (at least the hourly limit) |
| `WA_AUTOREPLY_CHAT_MIN_INTERVAL_SECONDS` | `20` | minimum interval between two replies in the same chat (`0` disables) |
| `WA_AUTOREPLY_INBOUND_WINDOW_SECONDS` | `600` | the latest message of the chat must be from the other person and at most this old |
| `WA_AUTOREPLY_MAX_CHARS` | `1500` | longest reply, in characters |
| `WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES` | `720` | how long the mode stays out of a chat after a human answers in it |
| `WA_AUTOREPLY_OWNER_JID` | empty | your own number (`<digits>@s.whatsapp.net` or `<digits>@lid`), which the mode may write to without a message to answer |
| `WA_AUTOREPLY_OWNER_PER_HOUR` | `20` | messages to that chat per hour, also counted in the limits above |
| `WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES` | `30` | how long your `/admin` message can release a reply |
| `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS` | `24` | a released reply only goes to someone who wrote and was answered by the mode in this time |
| `WA_AUTOREPLY_FOLLOWUP_ENABLED` | `false` | turns on follow-ups (`POST /auto/follow-up`), on top of `WA_AUTOREPLY_ENABLED` |
| `WA_AUTOREPLY_FOLLOWUP_PER_DAY` | `20` | follow-ups in the last 24 hours, also counted in the limits above |
| `WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS` | `72` | at most one follow-up per chat in this time |
| `WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS` | `30` | a follow-up only goes to someone who wrote in this time |
| `WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED` | `2` | follow-ups in a row to the same chat without the person writing back |
| `WA_AUTOREPLY_STAGES` | empty | labels the program may put on a chat to mark its stage, separated by commas (`Novo,Proposta,Fechado`) |

These limits are separate from the gate's: replies do not count in `WA_SENDS_PER_HOUR` and
`WA_SENDS_PER_DAY`, and the gate's sends do not count in these. Everything else of the gate
still applies to each reply: the blocklist, the bubbles and the human delay, one send at a
time with `WA_SEND_GAP_MIN_SECONDS` to `WA_SEND_GAP_MAX_SECONDS` between recipients, and
`WA_CHAT_MIN_INTERVAL_SECONDS` (30 s by default) per chat, so the gap between two replies in
one chat is the larger of the two intervals. The mode never starts a conversation and never
answers in `WA_QUIET_HOURS`. It answers each message from the other person once: while a
reply to a chat is on its way, or after it was delivered, another one for the same chat is
refused with `AUTOREPLY_ALREADY_ANSWERED` until the person writes again. The daemon logs a
warning at boot when `WA_AUTOREPLY_PER_HOUR` is above 600 or `WA_AUTOREPLY_PER_DAY` above
5000.

**Your own chat.** So the program can ask you when it cannot solve something, set
`WA_AUTOREPLY_OWNER_JID` to your personal number as the account sees it, in the instance
`.env`, and restart. Copy the JID from the chat list (`GET /chats`, or `wa_list_chats` with
the API token) instead of typing the number: the account may know you by a LID, and the
mode decides who the owner is by the chat the message really goes to, so a typed phone JID
that the account maps to another address does not count as the owner. Your number must have talked to the account before (otherwise
`NEVER_CONTACTED` refuses it). For that chat alone the mode does not wait for a message to
answer; pauses, takeover, the blocklist, quiet hours and the limits still apply, plus
`WA_AUTOREPLY_OWNER_PER_HOUR`. That limit counts every message of the mode to your chat,
under both of your addresses, whatever it was about. Those messages also use up
`WA_AUTOREPLY_PER_HOUR`, `WA_AUTOREPLY_PER_DAY` and the per chat intervals: when the general
limits are reached, the program cannot ask you anything either until they free up. Your answers there are ordinary messages to the account,
never a takeover. Answering from the account's phone in that chat is a takeover, as
anywhere. `whats-bridge auto status` shows the owner, masked, and how many messages went to
it in the last hour.

**Releasing a reply.** When the program asked you about someone (it sends that question with
`consultForChat`, the person's chat), answer in your chat with a message that starts with
`/admin` (for example `/admin #1 you can tell them we will fix it`). The program then sends
its answer to that person with the id of your message, and the daemon lets it through even
though the person did not write again. Your message must be at most
`WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES` old, come after the question, and releases one reply
only, to the person the question was about, who must be someone the mode is already talking
to (they wrote and got an answer in the last `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS`).
Deleting or editing your `/admin` voids it: send a new one. Pauses, takeover, the blocklist,
quiet hours and the limits still apply to that reply; if one of them refuses it, your
message stays valid for another try. The approval is spent only together with the send
itself, so a restart in the middle never burns it. `whats-bridge auto status` shows how many replies `/admin` released
in the last hour.

**Follow-ups.** With `WA_AUTOREPLY_FOLLOWUP_ENABLED=true` too (and a restart), the program
can also write again to someone who went quiet, through `POST /auto/follow-up`
([ADR 0014](adr/0014-follow-up-messages-in-the-autoreply-mode.md)): a lead that did not
answer for days, a date the person asked to be called back on. The program decides when;
the daemon only lets it through to a person who wrote to the account in the last
`WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS`, was answered (by the mode or by you) and did not write
after that answer, never to your own chat, at most once per chat in
`WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS` and `WA_AUTOREPLY_FOLLOWUP_PER_DAY` in all, and
at most `WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED` (2) in a row while the person does not write
back (`AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT`; a reaction does not count as writing back).
Pauses, takeover, the blocklist and the mode's limits apply as to a reply. In quiet hours it
is refused with `AUTOREPLY_FOLLOWUP_QUIET_HOURS` and how long until they end, so the program
can try again later. `whats-bridge auto status` shows the follow-ups of the last hour and
day and how many were refused. Messages nobody asked for are what most often gets an
account restricted: keep the limits low.

**Stages.** With `WA_AUTOREPLY_STAGES=Novo,Proposta,Fechado`, the program can mark where each
conversation is with one of those labels, through `POST /auto/stage`
([ADR 0016](adr/0016-organize-chats-and-label-their-stage.md)). The daemon logs a warning with
the labels it did not find, and `whats-bridge auto status` shows them too: run
`whats-bridge auto create-labels` to create them
([ADR 0017](adr/0017-create-the-labels-of-the-stages-from-the-command-line.md)), or do it on
the phone with the same names (case does not matter). The program cannot create one. A chat has
one stage at a time, and your other labels are never touched. The program cannot change the
stage of a chat that is paused or that you took over.

**Taking over a chat.** Answer from the phone (or the dashboard, or any agent through the
gate) and the mode stays out of that chat for `WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES`, counted
from your last message there. Nothing to switch: the daemon tells its own replies from
yours. `whats-bridge auto status -chat <jid>` shows whether a chat is taken over.

**Pausing.**

```bash
whats-bridge auto off                                   # pause the whole mode; survives restarts
whats-bridge auto on                                    # resume it
whats-bridge auto status                                # state, limits and counters
whats-bridge auto create-labels                         # create the labels the stages miss
whats-bridge auto pause -chat 5511999998888@s.whatsapp.net -minutes 60
whats-bridge auto resume -chat 5511999998888@s.whatsapp.net
```

**What happens to replies in the queue.** A reply can wait a while before it goes out:
behind another send, in the gap between recipients and in its human delay. `auto off`, the
automatic pause, `auto pause -chat` and a takeover (your message in the chat) cancel the
replies of their scope that are still waiting or sending; a bubble already on its way
still arrives, nothing after it does. Every reply is also checked again right before its
first message, so a pause that slipped in meanwhile holds it back too. A held reply ends
`cancelled`, with `reason: "autoreply_held"` in its `send.cancelled` audit event, and is
never sent later: after `auto on`, the program has to ask again.

`auto pause -chat` without `-minutes` keeps the chat paused until `auto resume -chat`.
Resuming a chat also ends a takeover. The commands use the API token and talk to the
running daemon (`GET /auto`, `POST /auto/pause`, `POST /auto/resume` and
`POST /auto/chats/:jid/pause|resume` in [`http-api.md`](http-api.md#autoreply)). To turn
the mode off for good, remove `WA_AUTOREPLY_ENABLED` and restart. To stop only the
follow-ups, remove `WA_AUTOREPLY_FOLLOWUP_ENABLED` and restart; `auto off` stops them with
the rest of the mode.

**On the dashboard.** With the mode enabled, the dashboard has an "Automatic replies"
section: the switch of the whole mode (turning it off asks first, like `auto off`), the
replies and chats of the last 24 hours, the consultations to you, and each chat the mode is
looking after with its latest messages, its state and a switch for that chat (like
`auto pause -chat` and `auto resume -chat`, with no time limit). Turning a chat taken over
back on ends the takeover. "Waiting for you" is a chat with a consultation (`consultForChat`)
you did not answer with `/admin` yet; a consultation the program closes another way stays
open there until `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS` pass. Data from `GET /auto` and
`GET /auto/chats`.

**Automatic pause.** When at least 5 replies started in the last 10 minutes and more than
20% of them failed to send, the mode pauses itself, writes an `autoreply.paused` audit event
with `reason: "send_failures"` and logs an error (`autoreply paused: too many replies failed to send`).
Refusals by the mode's rules do not count. Check the session (`whats-bridge status`) and the
log, then run `whats-bridge auto on`.

**Watching it.** Every reply and refusal is in the audit (`GET /metrics/audit`):
`autoreply.sent`, `autoreply.stage`, `autoreply.labels_created`, `autoreply.refused` with the code, `autoreply.paused`,
`autoreply.resumed` and `autoreply.takeover`. The calls show up in the metrics under the agent `autoreply`. The
text of a reply is never logged.

## Troubleshooting

Start with `whats-bridge status`, then `whats-bridge doctor`, then the log.

**Logged out.** The device was unlinked on the phone, or WhatsApp ended the session. The
status shows the session as logged out and the daemon waits for a new pairing. Run
`whats-bridge pair` and scan the new QR code.

**Stream replaced.** Another client connected with the same credentials. This is treated
as fatal: the daemon logs it, does not reconnect, and `status` shows the reason. Find and
stop the other process (a second daemon, a Docker container, a service and a manual start
running together) before restarting. If the phone shows the device as removed, pair
again.

**Client outdated.** WhatsApp rejected the whatsmeow version this build uses. This is
fatal too: the daemon stops reconnecting and `status` asks you to update whats-bridge.
Install a newer release and restart.

**Port in use.** The daemon binds `127.0.0.1:<port>` before connecting to WhatsApp, so it
fails without touching the session. Check what is using the port
(`lsof -iTCP:7790 -sTCP:LISTEN`). If it is another whats-bridge instance, you probably
forgot `WA_BRIDGE_HOME` or gave two instances the same port.

**Lock held.** Another daemon already owns this state folder. Use `whats-bridge status` or
`service status` to find it, and stop it before starting a new one. Do not delete the
lock file while a daemon is running.

**QR code expired.** QR codes last well under a minute. Run `whats-bridge pair` again and
scan quickly, or keep the dashboard open, which refreshes the code on its own.

**Transcription fails.** `wa_media` returns the file path with an error such as a missing
whisper model or an ffmpeg failure. `doctor` tells you which binary or model is missing.

**Media expired.** WhatsApp servers discard old media. The daemon then asks the phone to
upload the file again and waits up to 30 seconds. If it still answers `MEDIA_EXPIRED`, check
that the phone is on, online and still has the file, and try again.

## Remote dashboard access

The daemon only listens on `127.0.0.1`, and it must stay that way. Never bind it to
`0.0.0.0` and never publish the port on a public interface: that would expose your
messages and the send API to everyone on the same network.

To open the dashboard from another device, use a private tunnel or VPN that forwards to
the local port and is reachable only by your own devices, for example `tailscale serve`
limited to your tailnet. Never use a public tunnel such as `tailscale funnel`. Serve the
dashboard on a port of its own, at the root path, since it builds API URLs from the root.
The dashboard still asks for the API token once per browser (`whats-bridge token -copy` copies
it). It refuses to be framed by other pages (`X-Frame-Options` and a CSP), so keep it at
the root of its own origin rather than embedding it elsewhere.
