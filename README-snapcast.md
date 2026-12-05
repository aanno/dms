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
   through the Snapcast server). It pauses the session when no room has listened
   for 5 s (all left or moved on: "unheard"), and it exits when the session has
   been idle for a while.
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
  - **`--unheard-pause SECS`** (default 5, `0`: never): when no room has listened
    for that long, the session pauses and closes after `--idle-exit` (not
    `--pause-exit`). A room that comes back, or a `play`, ends it. The helper
    learns the number of listeners from the daemon (through `snapsink`'s
    `snapcast-stream-listeners` message).
  - **`--port`, `--control-port`** (1704, port + 1): the Snapcast stream port and the
    JSON-RPC port. They must match `-snapcastStream`.
  - dms adds `--paused`: the renderer's play starts the session, and
    `--item-url URL`: the item's URL, published as the stream's metadata `url`, so
    that a room moved onto the stream in Snapweb can show its control point the
    item.
  - All sessions go to the per-user Snapcast server (`gst-snapcast-daemon`), on one
    port. There is no `--mode` any more.
- **The protocol** (version 1): stdout carries only lines `<word>[ <text>]`, first
  `snapcast-session 1`, then `ready <stream>`, `ended`, `unheard`, `closing
  <reason>`, `error <text>`; dms ignores words it doesn't know and refuses another version.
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

## Before a pull request upstream

Proof of concept, on the branch `aanno/fixes`; not ready for upstream as it is. The
maintainer is interested (2026-12-02). The fork touches upstream's code in two
places only (two `Server` fields, and one call in the `/res` handler); the rest is
in new files (`snapcast*.go`, about 600 lines and 220 lines of tests, plus the flags
in `main.go`). What has to be done:

1. **An extension interface for other representations.** Today the `/res` handler
   calls `serveSnapcastSession`, and `Server` has two Snapcast fields. Instead, a
   general interface, with Snapcast as one implementation:

   ```go
   // A Representation offers an item in another form than its media, to
   // renderers that ask for one of its MIME types in their Accept header.
   type Representation interface {
       MimeTypes() []string // e.g. "audio/x-snapcast-tcp", most preferred first
       // Offer answers the request with the representation: the chosen type
       // and a body (for Snapcast, the session's URI). ok=false: serve the media.
       Offer(ctx context.Context, filePath, mimeType string, r *http.Request) (body []byte, ok bool, err error)
   }
   ```

   `Server` gets `Representations []Representation`. dms's core does the
   negotiation once for all of them (`Accept` with q values, `Vary: Accept`, `HEAD`
   and `GET`, the fallback to the media), and knows no Snapcast word. The Snapcast
   part (`snapcast*.go`: the URI templates, a stream per item, the daemon client)
   moves into a package of its own (e.g. `dlna/dms/snapcast`), registered from
   `main.go` when `-snapcastStream` is given. Another use of the same interface: a
   live transcode or a stream URL from an external tool.

   **Built (2026-12-05)** on the branch `aanno/representation`, one commit on
   upstream's master at v1.9.1 (`9472fa7`), without a Snapcast word: the PR
   candidate. The interface as built is `MimeTypes()` and
   `Offer(r *http.Request, item RepresentationItem, mimeType string) (body []byte, ok bool, err error)`;
   the item carries its path in `Server.FS`, its real path (upstream's
   `realFilePath`, for external tools) and its media type. Only regular files under
   the media root qualify, as for upstream's transcodes since v1.9.0. A failing or
   non-applying representation passes on to the next, then to the media. Seven tests
   with a fake representation (`representation_test.go`), and a CHANGELOG entry.
2. **Decided (2026-12-05): `-snapcastFeeder` stays out of the PR.** Was: decide on `-snapcastFeeder` (`ProcessFeeder`: dms runs the helper itself).
   It was the PoC's first way and is now only an option for testing. Leave it out
   of the PR (smaller, one way to do it), or keep it as the general form ("run
   this command per item, and offer what it prints").
3. **Where users get the daemon:** with the default, dms needs `gst-snapcast-daemon`
   and `gst-snapcast-session` from gstreamer-snapcast-rs. Today only `make install`
   or its tarball (`make dist`); distribution packages would help. Without them,
   dms works as before (it serves the media).
4. **Done (2026-12-05): the daemon's protocol is a stable contract**
   (gstreamer-snapcast-rs `docs/shared-server.md`, "Stability"). Was: `Hello` (version 2) and
   `OpenSession` are documented in gstreamer-snapcast-rs (`docs/shared-server.md`,
   "IPC protocol"). Before upstream depends on them, name them stable there, with
   the rule for changes (new fields are optional; incompatible changes raise the
   version).
5. **Split into PRs,** rebased on upstream's current master: the interface with
   the negotiation first (with a test representation), then the Snapcast
   representation. The flags get their final names with the maintainer
   (`-snapcastStream` may stay; "PoC" goes from the help texts).
6. **Tests and style:** the Go tests exist (`snapcast_test.go`,
   `snapcast_daemon_test.go`); add tests for the general negotiation. `gofmt` lists
   `dlna/dms/dms.go`, but upstream's own file does that too; leave it alone.
7. **Docs:** a section in upstream's `README.md` instead of this file, with the
   protocol in gstreamer-snapcast-rs (`docs/dlna-snapcast-protocol.md`).

**Why the renderer's fork has more code** (gmrender, about 1,240 lines of C): the
renderer is in the control path (every UPnP action has to go to the session, and
back), it keeps one volume per room in step with Snapweb and the desktop's mixer,
and it carries a PipeWire stopgap. dms only answers one request and hands the
session to the daemon. Details: `README-snapcast.md` in the gmrender fork.

Later, maybe: a second implementation that runs ffmpeg into the Snapcast daemon's
socket, without GStreamer.
