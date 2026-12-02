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

Code: `dlna/dms/snapcast.go` (the negotiation) and `dlna/dms/snapcast_feeder.go` (the
`SessionFeeder` interface and `ProcessFeeder`, the helper process).

## Options

| Option | Meaning |
|---|---|
| `-snapcastStream <uri>` | The session URI offered to renderers. `{host}` is this machine (its IPv4 address if it has one), and `{stream}` is the item's stream. Repeatable, once per Snapcast transport (`snapcast-tcp://`, later `snapcast-ws://`), most preferred first |
| `-snapcastFeeder "<command> <options>"` | The helper and its options, **quoted as one argument**. dms appends `--paused <file> <stream>`. Default: `gst-snapcast-session`, if it is on `PATH` and `-snapcastStream` has `{stream}` |

Without `{stream}`, every item points at one fixed stream that something else feeds,
and `-snapcastFeeder` isn't used. That's useful for testing renderers.

Example:

```sh
dms -path ~/Music -friendlyName "dms snapcast" \
    -snapcastStream 'snapcast-tcp://{host}:1704/{stream}?control=1705'
```

With `gst-snapcast-session` on `PATH` (after `make install` in gstreamer-snapcast-rs),
that's all: its defaults are what dms needs.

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
- **Where it must be:** on `PATH` for the default. Otherwise name it in
  `-snapcastFeeder`: an absolute path, or one relative to the directory dms was
  started in (not `-path`). If dms can't find it, it warns at startup, and
  renderers get the media instead of sessions.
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
  stderr is free text. dms keeps the helper's stdin open and never writes to it;
  when dms exits, stdin closes and the helper ends.
- **What the helper needs at runtime:**
  - **`snapsink`** is built into it, so no installed plugin is needed.
  - **`gst-snapcast-daemon`** (from gstreamer-snapcast-rs), on `PATH` or named in
    `GST_SNAPCAST_DAEMON`. The helper starts it if it
    isn't running.
  - **`XDG_RUNTIME_DIR`** must be short enough for a Unix socket path (normally
    `/run/user/<uid>`); otherwise the helper fails with a message saying so.
  - **GStreamer's** usual elements (`uridecodebin`, `audioconvert`,
    `audioresample`) and decoders.

  The helper inherits dms's environment.

## Logs

dms logs, per session:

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
| The helper logs `error: … shared Snapcast server: cannot start …` | The daemon wasn't found | Put `gst-snapcast-daemon` on `PATH` or set `GST_SNAPCAST_DAEMON` |
| `… socket path … is N bytes, but Unix sockets allow at most 107` | `XDG_RUNTIME_DIR` is too long | Use the normal `/run/user/<uid>` |
| The renderer plays the plain file instead of a session | The renderer doesn't ask (gmrender without `--snapcast-sessions`, or without `snapsrc` installed), or the session didn't open (see dms's log) | Check gmrender's startup line `Asking servers for Snapcast sessions`, and dms's `snapcast session …` lines |

## Status

Proof of concept, not meant for upstream as it is. A possible second `SessionFeeder`
would run ffmpeg into the Snapcast daemon's socket, without GStreamer.
