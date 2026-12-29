# Snapcast sessions in dms

This fork of dms can offer **synchronized multiroom playback**: renderers that play
the same item join one [Snapcast](https://github.com/badaix/snapcast) session and
play in sync. Pause, seek and the end of the track act on every room in the session.

It is built with
[gstreamer-snapcast-rs](https://github.com/aanno/gstreamer-snapcast-rs), which also
has the design (`docs/dlna/dlna-design.md`), the protocol (`docs/dlna/dlna-snapcast-protocol.md`) and
the tests (`docs/dlna/dlna-tests.md`). The matching renderer is the
[gmrender-resurrect fork](https://github.com/aanno/gmrender-resurrect) (branch
`aanno/snapcast-on-representation`) with `--snapcast-sessions`. Control points (e.g. BubbleUPnP) need no changes.

## How it works

1. The listing is unchanged: each item has its ordinary `/res?path=…` resource.
2. A renderer that can play Snapcast sessions asks for that URL with
   `Accept: audio/x-snapcast-tcp`, first with `HEAD`, then with `GET`.
3. dms answers that `GET` with the session's URI instead of the media, e.g.
   `snapcast-tcp://192.168.1.2:1704/dms-2b5de2b3edd9?control=1705`.
4. Before answering, dms opens the session: it asks the Snapcast daemon, which
   starts a **helper process** that plays the file into that Snapcast stream. Each item has its own stream, named
   `dms-<hash of its path>`. A second request for the same item reuses the running
   session; that's how a second room joins.
5. The helper obeys the session's play, pause and seek itself (they reach it
   through the Snapcast server). It pauses the session when no room has listened
   for 5 s (all left or moved on: "unheard"), and it exits when the session has
   been idle for a while.
6. Any other request gets the media as before. If the session can't be opened, the
   renderer gets the media too.

Code: the package `dlna/dms/snapcast`, a `dms.Representation` (dms's core does the
content negotiation for all representations, `dlna/dms/representation.go`):
`snapcast.go` (the session URI, a stream per item) and `daemon.go` (the Snapcast
daemon's client). `main.go` registers it with `-snapcastStream`.

## How dms plugs into gstreamer-snapcast-rs

**dms contains no GStreamer, no cgo and no Rust.** It stays a plain Go program. All
the Snapcast and GStreamer work happens in two programs of gstreamer-snapcast-rs that
dms reaches over a Unix socket:

| Piece | From | What it does |
|---|---|---|
| `gst-snapcast-daemon` | gstreamer-snapcast-rs; no GStreamer in it | The per-user Snapcast server: the stream port (1704) for the renderers, JSON-RPC (1705), and Snapweb (1780, if installed). It starts and supervises one helper per session |
| `gst-snapcast-session` | gstreamer-snapcast-rs | Decodes the file with GStreamer into `snapsink`. It obeys play, pause and seek, and publishes the position, duration, state, the file's tags and the item's URL |
| `snapsrc` and the gmrender fork | gstreamer-snapcast-rs, and the fork | The renderer's side: they play `snapcast-tcp://` URIs and map UPnP actions to the session |

**What dms itself does**, and so what any media server has to do to plug in:

1. **Offer the session** on its existing resource handler (`snapcast/snapcast.go`,
   through dms's representations). A `GET`
   or `HEAD` whose `Accept` header names `audio/x-snapcast-tcp` gets the session's
   URI as the body (one line, `Content-Type: audio/x-snapcast-tcp`) instead of the
   media. The URI comes from the `-snapcastStream` template.
2. **Give each item a stream of its own** (`dms-<hash of its path>`), so that
   renderers that play the same item meet in one session.
3. **Open the session before answering the `GET`** (`snapcast/daemon.go`, about
   200 lines). That takes one connection to
   `$XDG_RUNTIME_DIR/gst-snapcast/daemon.sock` and two exchanges. Each frame is a
   type byte, a little-endian `u32` length, and a JSON payload:
   - `Hello {version: 2, pid, log_id}` → `Welcome`;
   - `OpenSession {stream, path, port, control_tcp_port, url}` →
     `SessionOpened {stream, pid, reused}`, or `Error {kind, message}`.

   If nothing answers on the socket, dms starts `gst-snapcast-daemon`. On an error
   or after 10 s, it serves the media as before.
4. **Nothing else.** dms is not in the control path: play, pause, seek, the end of
   the track and the volume go between the renderers, the Snapcast server and the
   helper. dms doesn't track rooms either. Sessions close by themselves when idle,
   and they outlive dms.

Steps 1–3 fit any media server in any language. The daemon is the integration point
for programs without GStreamer. The full protocol is in gstreamer-snapcast-rs:
`docs/shared-server.md` ("IPC protocol"), `docs/session-sender.md` (the sessions)
and `docs/dlna/dlna-snapcast-protocol.md` (the negotiation).

**What has to be done to run it:**

1. In gstreamer-snapcast-rs, run `make install`. It installs the daemon, the helper,
   `snapsrc` and Snapweb for your user (`~/.local`).
2. Start dms with `-snapcastStream 'snapcast-tcp://{host}:1704/{stream}?control=1705'`
   (the example below), or with a config file and as a systemd service
   ([below](#config-file-and-systemd)).
3. On each renderer machine, install `snapsrc` (`make install` again) and start the
   gmrender fork with `--snapcast-sessions`.

The control points (e.g. BubbleUPnP) need nothing. While a session plays, Snapweb is
at `http://<dms host>:1780`.

## Options

| Option | Meaning |
|---|---|
| `-snapcastStream <uri>` | The session URI offered to renderers. `{host}` is this machine (its IPv4 address if it has one), and `{stream}` is the item's stream, opened by the Snapcast daemon. Repeatable, once per Snapcast transport (`snapcast-tcp://`, later `snapcast-ws://`), most preferred first. In the config file: `SnapcastStreams` |

Without `{stream}`, every item points at one fixed stream that something else feeds,
and dms opens no sessions. That's useful for testing renderers.

(`-snapcastFeeder`, where dms ran the helper itself, was the proof of concept's
first way; it is gone since 2026-12-14. The daemon runs the helpers, and sessions
outlive dms.)

Example:

```sh
dms -path ~/Music -friendlyName "dms snapcast" \
    -snapcastStream 'snapcast-tcp://{host}:1704/{stream}?control=1705'
```

After `make install` in gstreamer-snapcast-rs, that's all. For each session, dms asks
the per-user Snapcast daemon (`gst-snapcast-daemon`, started by dms if none runs) over
its Unix socket; the daemon starts the helper `gst-snapcast-session` (next to the
daemon's binary, or `GST_SNAPCAST_SESSION`), waits until it is ready, and supervises
it. **Sessions outlive dms:** a restarted dms asks again and gets the running session
(`reused=true`), so rooms keep playing. The stream and control ports come from the
first `snapcast-tcp://` `-snapcastStream`.

## Config file and systemd

[`contrib/dms-snapcast.json`](contrib/dms-snapcast.json) is an example config file
(`dms -config <file>`). The session URIs are the key `snapcastStreams`, a **list**,
plural unlike the flag. dms warns about keys it doesn't know (`unknown key in the
config file, ignored`): a misspelled key would otherwise leave its option at the
default, here dms without Snapcast.

[`contrib/dms-snapcast.service`](contrib/dms-snapcast.service) is a systemd user unit
for it; the comments at its top say how to install it. It sets
`GST_SNAPCAST_DAEMON=%h/.local/bin/gst-snapcast-daemon`, because a user service's
`PATH` doesn't have `~/.local/bin`.

**dms checks at startup** that sessions can open: `GST_SNAPCAST_DAEMON` must name an
executable, or else `gst-snapcast-daemon` must be on `PATH` or a daemon must already
listen on its socket (`$XDG_RUNTIME_DIR/gst-snapcast/daemon.sock`). If not, dms logs
`snapcast sessions not possible` with the reason and exits with status 78
(`EX_CONFIG`), as for a malformed session URI. The unit doesn't restart on it
(`RestartPreventExitStatus=78`); `systemctl --user status dms-snapcast` shows it
failed. Whether the daemon finds the helper `gst-snapcast-session` is the daemon's
to check: it warns in its log at startup.

**The daemon stops with dms.** The daemon dms starts runs in the dms service's
cgroup, so stopping or restarting the service (also `Restart=always` after a crash)
stops the daemon, and every session ends. An option to keep sessions across dms
restarts is to run the daemon as its own service: gstreamer-snapcast-rs's `make install`
installs `gst-snapcast-daemon.service`. Enable it
(`systemctl --user enable --now gst-snapcast-daemon`), and add to dms's unit
(`systemctl --user edit dms-snapcast`):

```ini
[Unit]
Wants=gst-snapcast-daemon.service
After=gst-snapcast-daemon.service
```

dms then finds the running daemon on its socket and starts none. Then dms needs no
`GST_SNAPCAST_DAEMON`; without it, though, a daemon that has stopped isn't started
again, and dms's startup check fails if the daemon isn't up yet.

## The helper: `gst-snapcast-session`

The main documentation of the helper is `docs/session-sender.md` in
gstreamer-snapcast-rs (from here: `../../docs/session-sender.md`). It covers what
the helper is (a Rust program with `snapsink` built in), its interface with dms
(arguments in, a versioned line protocol out, exit when its stdin closes), how
play, pause and seek reach it through the Snapcast server, and how it could be
replaced. The rest of this section is the practical part.

- **Code:** `crates/gst-snapcast-session` in gstreamer-snapcast-rs. It plays a file
  with GStreamer into `snapsink mode=shared`.
- **Building and installing it**, in the root of gstreamer-snapcast-rs (this dms is
  its submodule `dlna/dms`): `make install` puts it into `~/.local/bin` with the
  daemon. By hand:
  `cargo build --release -p gst-snapcast-session` (then
  `target/release/gst-snapcast-session`).
- **Where it must be:** next to `gst-snapcast-daemon` (`make install` puts both
  into `~/.local/bin`), or named in `GST_SNAPCAST_SESSION` (the daemon's
  environment).
- **Its options** (the defaults fit dms):
  - **`--idle-exit SECS`** (default 120, `0`: never): the session closes after not
    playing for that long (at the end of the track, or never started).
  - **`--pause-exit SECS`** (default 1800, 30 minutes): a paused session closes after
    that long, so a listener can pause and resume.
  - **`--unheard-pause SECS`** (default 5, `0`: never): when no room has listened
    for that long, the session pauses and closes after `--idle-exit` (not
    `--pause-exit`). A room that comes back, or a `play`, ends it. The helper
    learns the number of listeners from the daemon (through `snapsink`'s
    `snapcast-stream-listeners` message).
  - **`--port`, `--control-port`** (1704, port + 1): the Snapcast stream port and the
    JSON-RPC port. They must match `-snapcastStream`.
  - The daemon adds `--paused`: the renderer's play starts the session, and
    `--item-url URL`: the item's URL, published as the stream's metadata `url`, so
    that a room moved onto the stream in Snapweb can show its control point the
    item.
  - All sessions go to the per-user Snapcast server (`gst-snapcast-daemon`), on one
    port. There is no `--mode` any more.
- **The protocol** (version 1): stdout carries only lines `<word>[ <text>]`, first
  `snapcast-session 1`, then `ready <stream>`, `ended`, `unheard`, `closing
  <reason>`, `error <text>`; the daemon ignores words it doesn't know and refuses another
  version. stderr is free text. The helper's parent, the daemon, keeps its stdin open and never writes to it; when the parent
  exits, stdin closes and the helper ends.
- **What the helper needs at runtime:**
  - **`snapsink`** is built into it, so no installed plugin is needed.
  - **`gst-snapcast-daemon`** (from gstreamer-snapcast-rs), on `PATH` or named in
    `GST_SNAPCAST_DAEMON`. dms starts it if it isn't running.
  - **`XDG_RUNTIME_DIR`** must be short enough for a Unix socket path (normally
    `/run/user/<uid>`); otherwise the helper fails with a message saying so.
  - **GStreamer's** usual elements (`uridecodebin`, `audioconvert`,
    `audioresample`) and decoders.

  The helper inherits the daemon's environment (dms's, if dms started the daemon).

## Logs

dms logs, per session:

- `snapcast sessions through the daemon port=… control=…`: at startup;
- `started the Snapcast daemon pid=…`: no daemon ran, dms started one;
- `snapcast session ready stream=… pid=… reused=…`: the daemon answered;
- `snapcast session offered … method=HEAD|GET uri=…`, then dms's
  `serving representation … type=audio/x-snapcast-tcp`: a renderer asked;
- `representation failed … err="snapcast session … not opened: …"`: the daemon's
  error; the renderer gets the media.

The helpers' lines are in the daemon's log (`$XDG_RUNTIME_DIR/gst-snapcast/daemon.log`
when dms started it): `Session opening`, `Session ready`, `Session stream=…
helper="…"` (stderr), `Session stream=… event="…"`, `Session reused`, `Session
closed … status=…`.

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| dms exits at startup: `snapcast sessions not possible …` | The daemon can't be started (`GST_SNAPCAST_DAEMON` names no executable; or it isn't on `PATH` and no daemon runs), or `XDG_RUNTIME_DIR` isn't set, or a session URI is malformed | What the message names: set `GST_SNAPCAST_DAEMON` to the installed daemon, or start the daemon first |
| The helper logs `error: … shared Snapcast server: cannot start …`, or dms `cannot start gst-snapcast-daemon` | The daemon wasn't found | Put `gst-snapcast-daemon` on `PATH` or set `GST_SNAPCAST_DAEMON` |
| dms: `… cannot start gst-snapcast-session …; install it next to the daemon, or set GST_SNAPCAST_SESSION` | The daemon can't find the helper | `make install` (both into `~/.local/bin`), or set `GST_SNAPCAST_SESSION` where the daemon starts |
| dms: `… expected Acquire … (a daemon without sessions: update gst-snapcast-daemon)` | An older daemon still runs | Stop it (`pkill -x gst-snapcast-da`, once nothing plays), `make install` |
| `… socket path … is N bytes, but Unix sockets allow at most 107` | `XDG_RUNTIME_DIR` is too long | Use the normal `/run/user/<uid>` |
| The renderer plays the plain file instead of a session | The renderer doesn't ask (gmrender without `--snapcast-sessions`; without `snapsrc`, gmrender exits at startup), or the session didn't open (see dms's log) | Check gmrender's startup line `Asking media servers for representations: Accept: audio/x-snapcast-tcp`, and dms's `snapcast session …` lines |

## Before a pull request upstream

The branch `aanno/snapcast-on-representation` is the second pull request's
candidate, on top of the first one, `aanno/representation` (dms PR #205,
representations: content negotiation, no Snapcast word). The maintainer is
interested (2026-12-02). The proof of concept's first branch, `aanno/fixes`, is
frozen (2026-12-14). This branch touches dms's core nowhere beyond PR #205: the
Snapcast part is the package `dlna/dms/snapcast` (about 450 lines and 230 lines of
tests), registered from `main.go` with `-snapcastStream`, plus a CHANGELOG entry.

Done:

1. **The extension interface** (`dms.Representation`, PR #205), with Snapcast as one
   implementation. dms's core does the negotiation (`Accept` with q values,
   `Vary: Accept`, `HEAD` and `GET`, the fallback to the media) and knows no
   Snapcast word.
2. **One way to run sessions:** the Snapcast daemon. `-snapcastFeeder` (dms ran the
   helper itself) is gone (2026-12-14).
3. **The daemon's protocol is a stable contract** (gstreamer-snapcast-rs
   `docs/shared-server.md`, "Stability", 2026-12-05): new fields are optional;
   incompatible changes raise the version.
4. **Tests:** `dlna/dms/snapcast` has unit tests for the representation (HEAD only
   answers, GET opens the session, audio only, a failed session leaves the media) and
   for the daemon's client against a fake daemon.

Open:

1. **PR #205 first.** If the maintainer changes the interface, this branch is
   rebased onto it.
2. **Where users get the daemon:** dms needs `gst-snapcast-daemon` and
   `gst-snapcast-session` from gstreamer-snapcast-rs. Today only `make install` or
   its tarball (`make dist`); distribution packages would help. Without them, dms
   with `-snapcastStream` exits at startup; without the flag, it works as before.
3. **The flag's final name** with the maintainer (`-snapcastStream` may stay).
4. **Docs:** a section in upstream's `README.md` instead of this file, with the
   protocol in gstreamer-snapcast-rs (`docs/dlna/dlna-snapcast-protocol.md`).

**Why the renderer's fork has more code** (gmrender, about 1,240 lines of C): the
renderer is in the control path (every UPnP action has to go to the session, and
back), it keeps one volume per room in step with Snapweb and the desktop's mixer,
and it carries a PipeWire stopgap. dms only answers one request and hands the
session to the daemon. Details: `README-snapcast.md` in the gmrender fork.

Later, maybe: a second implementation that runs ffmpeg into the Snapcast daemon's
socket, without GStreamer.
