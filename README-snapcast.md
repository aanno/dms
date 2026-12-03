# Snapcast sessions in dms (proof of concept)

This fork of dms can offer **synchronized multiroom playback**: renderers that play
the same item join one [Snapcast](https://github.com/badaix/snapcast) session and
play in sync. Pause, seek and the end of the track act on every room in the session.

It is a proof of concept of
[gstreamer-snapcast-rs](https://github.com/aanno/gstreamer-snapcast-rs), which also
has the design (`docs/dlna.md`), the protocol (`docs/dlna-snapcast-protocol.md`) and
the tests (`docs/dlna-tests.md`). The matching renderer is the
[gmrender-resurrect fork](https://github.com/aanno/gmrender-resurrect) with
`--snapcast-sessions`. Control points (e.g. BubbleUPnP) need no changes.

## How it works

1. The listing is unchanged: each item has its ordinary `/res?path=…` resource.
2. A renderer that can play Snapcast sessions asks for that URL with
   `Accept: audio/x-snapcast-tcp`, first with `HEAD`, then with `GET`.
3. dms answers that `GET` with the session's URI instead of the media, e.g.
   `snapcast-tcp://192.168.1.2:1704/dms-2b5de2b3edd9?control=1705`.
4. Before answering, dms opens the session: it starts a **helper process** that plays
   the file into that Snapcast stream. Each item has its own stream, named
   `dms-<hash of its path>`. A second request for the same item reuses the running
   session; that's how a second room joins.
5. The helper obeys the session's play, pause and seek itself (they reach it
   through the Snapcast server), and it exits when the session has been idle for a
   while.
6. Any other request gets the media as before. If the helper can't start, the
   renderer gets the media too.

Code: `dlna/dms/snapcast.go` (the negotiation), `dlna/dms/snapcast_daemon.go`
(`DaemonFeeder`, the default: the Snapcast daemon runs the helpers) and
`dlna/dms/snapcast_feeder.go` (the `SessionFeeder` interface, and `ProcessFeeder`:
dms runs the helper itself, with `-snapcastFeeder`).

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

1. **Offer the session** on its existing resource handler (`snapcast.go`). A `GET`
   or `HEAD` whose `Accept` header names `audio/x-snapcast-tcp` gets the session's
   URI as the body (one line, `Content-Type: audio/x-snapcast-tcp`) instead of the
   media. The URI comes from the `-snapcastStream` template.
2. **Give each item a stream of its own** (`dms-<hash of its path>`), so that
   renderers that play the same item meet in one session.
3. **Open the session before answering the `GET`** (`snapcast_daemon.go`, about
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
and `docs/dlna-snapcast-protocol.md` (the negotiation).

**What has to be done to run it:**

1. In gstreamer-snapcast-rs, run `make install`. It installs the daemon, the helper
   and `snapsrc` for your user (`~/.local`). Optionally, run
   `scripts/fetch-snapweb.sh` for Snapweb.
2. Start dms with `-snapcastStream 'snapcast-tcp://{host}:1704/{stream}?control=1705'`
   (the example below).
3. On each renderer machine, install `snapsrc` (`make install` again) and start the
   gmrender fork with `--snapcast-sessions`.

The control points (e.g. BubbleUPnP) need nothing. While a session plays, Snapweb is
at `http://<dms host>:1780`.

## Options

| Option | Meaning |
|---|---|
| `-snapcastStream <uri>` | The session URI offered to renderers. `{host}` is this machine (its IPv4 address if it has one), and `{stream}` is the item's stream. Repeatable, once per Snapcast transport (`snapcast-tcp://`, later `snapcast-ws://`), most preferred first |
| `-snapcastFeeder "<command> <options>"` | Optional: dms runs this helper itself, per session, with its options **quoted as one argument**; dms appends `--paused <file> <stream> --item-url <the item's URL>`. Default (if `-snapcastStream` has `{stream}`): dms asks the Snapcast daemon, which runs `gst-snapcast-session` |

Without `{stream}`, every item points at one fixed stream that something else feeds,
and `-snapcastFeeder` isn't used. That's useful for testing renderers.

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
  daemon; `make dlna-build` links it as `target/dlna/gst-snapcast-session`. By hand:
  `cargo build --release -p gst-snapcast-session` (then
  `target/release/gst-snapcast-session`).
- **Where it must be:** for the default, next to `gst-snapcast-daemon` (`make
  install` puts both into `~/.local/bin`), or named in `GST_SNAPCAST_SESSION` (the
  daemon's environment). With `-snapcastFeeder`, the path given there: absolute, or
  relative to the directory dms was started in (not `-path`).
- **Its options** (the defaults fit dms):
  - **`--idle-exit SECS`** (default 120, `0`: never): the session closes after not
    playing for that long (at the end of the track, or never started).
  - **`--pause-exit SECS`** (default 1800, 30 minutes): a paused session closes after
    that long, so a listener can pause and resume.
  - **`--port`, `--control-port`** (1704, port + 1): the Snapcast stream port and the
    JSON-RPC port. They must match `-snapcastStream`.
  - dms adds `--paused`: the renderer's play starts the session.
  - All sessions go to the per-user Snapcast server (`gst-snapcast-daemon`), on one
    port. There is no `--mode` any more.
- **The protocol** (version 1): stdout carries only lines `<word>[ <text>]`, first
  `snapcast-session 1`, then `ready <stream>`, `ended`, `closing <reason>`,
  `error <text>`; dms ignores words it doesn't know and refuses another version.
  stderr is free text. The helper's parent (the daemon, or dms with
  `-snapcastFeeder`) keeps its stdin open and never writes to it; when the parent
  exits, stdin closes and the helper ends.
- **What the helper needs at runtime:**
  - **`snapsink`** is built into it, so no installed plugin is needed.
  - **`gst-snapcast-daemon`** (from gstreamer-snapcast-rs), on `PATH` or named in
    `GST_SNAPCAST_DAEMON`. dms (or, with `-snapcastFeeder`, the helper) starts it if
    it isn't running.
  - **`XDG_RUNTIME_DIR`** must be short enough for a Unix socket path (normally
    `/run/user/<uid>`); otherwise the helper fails with a message saying so.
  - **GStreamer's** usual elements (`uridecodebin`, `audioconvert`,
    `audioresample`) and decoders.

  The helper inherits its parent's environment: the daemon's, or dms's with
  `-snapcastFeeder`.

## Logs

dms logs, per session, by default (the daemon runs the helpers):

- `snapcast sessions through the daemon port=… control=…`: at startup;
- `started the Snapcast daemon pid=…`: no daemon ran, dms started one;
- `snapcast session ready stream=… pid=… reused=…`: the daemon answered;
- `snapcast session requested … method=HEAD|GET`: a renderer asked;
- `snapcast session not opened; serving the media … err=…`: the daemon's error.

The helpers' lines are in the daemon's log (`$XDG_RUNTIME_DIR/gst-snapcast/daemon.log`
when dms started it): `Session opening`, `Session ready`, `Session stream=…
helper="…"` (stderr), `Session stream=… event="…"`, `Session reused`, `Session
closed … status=…`.

With `-snapcastFeeder`, dms logs the helper itself:

- `snapcast session opening stream=dms-… path=…`: the helper started;
- `snapcast session ready stream=…`: the stream exists, the renderer gets its URI;
- `snapcast session stream=… event="…"`: the helper's other protocol lines
  (`ended`, `closing idle`, …), and `snapcast session failed … error=…`;
- `snapcast session stream=… feeder="…"`: the helper's free text (stderr), e.g.
  `command pause`, `seek to …`, warnings;
- `snapcast session requested … method=HEAD|GET`: a renderer asked;
- `snapcast session closed stream=… exit=…`: the helper ended;
- `snapcast session not opened; serving the media`: the helper didn't get ready.

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `flag provided but not defined: -idle-exit` | The helper's options weren't quoted together with it | `-snapcastFeeder "path/gst-snapcast-session --idle-exit 600"` |
| `… the feeder says "Session ready: …", not "snapcast-session 1"` | An old helper (`session-sender`, before the line protocol) | Use `gst-snapcast-session` |
| The helper logs `error … unknown option --mode` | Options for the old `session-sender` | Drop `--mode`: the helper always uses the shared server |
| The helper logs `error: … shared Snapcast server: cannot start …`, or dms `cannot start gst-snapcast-daemon` | The daemon wasn't found | Put `gst-snapcast-daemon` on `PATH` or set `GST_SNAPCAST_DAEMON` |
| dms: `… cannot start gst-snapcast-session …; install it next to the daemon, or set GST_SNAPCAST_SESSION` | The daemon can't find the helper | `make install` (both into `~/.local/bin`), or set `GST_SNAPCAST_SESSION` where the daemon starts |
| dms: `… expected Acquire … (a daemon without sessions: update gst-snapcast-daemon)` | An older daemon still runs | Stop it (`pkill -x gst-snapcast-da`, once nothing plays), `make install` |
| `… socket path … is N bytes, but Unix sockets allow at most 107` | `XDG_RUNTIME_DIR` is too long | Use the normal `/run/user/<uid>` |
| The renderer plays the plain file instead of a session | The renderer doesn't ask (gmrender without `--snapcast-sessions`, or without `snapsrc` installed), or the session didn't open (see dms's log) | Check gmrender's startup line `Asking servers for Snapcast sessions`, and dms's `snapcast session …` lines |

## Status

Proof of concept, not meant for upstream as it is. A possible second `SessionFeeder`
would run ffmpeg into the Snapcast daemon's socket, without GStreamer.
