# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added
- `Representations` option on `dms.Server`: other forms of an item, such as a stream URL that an external tool opens for it, which a renderer asks for by naming their MIME type in the `Accept` header of its request for the item's resource URL. Other requests, including those that accept only by wildcard, get the media as before, now with `Vary: Accept`.
- `-snapcastStream` option: audio items as Snapcast sessions, for synchronized multiroom playback (package `dlna/dms/snapcast`). A renderer that asks for `audio/x-snapcast-tcp` gets the session URI; with `{stream}` in the URI, each item gets a session of its own, opened by the Snapcast daemon from [gstreamer-snapcast-rs](https://github.com/aanno/gstreamer-snapcast-rs). If no session can open (the daemon can't be started and none runs, or a malformed URI), dms exits at startup with status 78.
- Once `-browseCacheTTL` has passed, a folder is answered at once from what was kept, and read again in the background (at most 4 folders at once); only the first browse of a folder after dms starts waits for the file system. A change found that way also refreshes the folders above it, whose child counts depend on it.
- `-browseCacheTTL` (default 5 minutes, `0` disables): browsing keeps what it found in a folder's file system for that long, its entries, child counts and whether it has anything playable. A control point that pages through a folder, or comes back to it, then waits only for the first request; changes in the folders show after that time. A request for a folder that is still being read waits for that read instead of starting another one, so a control point that gave up and asks again gets the result as soon as it is there.

### Changed
- A Browse request with `StartingIndex` and `RequestedCount` probes only the items of the requested page with ffprobe, instead of every item in the folder. Files are judged without making their objects, so `TotalMatches` is still the number of all entries.
- Browsing a folder of folders makes far fewer file system calls, which counts on network mounts: the search for a playable item in each subfolder no longer stats every regular file, as the directory listing has its type. A root of 800 artist folders (1,200 albums, 12,000 tracks) took about 20,400 calls per Browse request, now 7,200.

### Fixed
- Video items show their probed resolution again, in the original resource and in the transcoded ones. The probe's result was assigned to a shadowed variable, so the resolution was always empty.

---

## [v1.9.1] — 2026-12-02

### Fixed
- Symlinked files and directories in the media root are listed again, so the FAQ's way of serving multiple directories works. This broke in v1.8.0 (#191). The search for playable items stops at symlinks back to an ancestor directory, which could otherwise make browsing hang (#203).

---

## [v1.9.0] — 2026-11-29

### Security
- Fix path traversal in the `/res` transcode endpoint and `/icon` ([GHSA-h5jq-gj49-prj7](https://github.com/anacrolix/dms/security/advisories/GHSA-h5jq-gj49-prj7)). Since v1.8.0, a `?path=` containing `..` was not confined to the media root, and ffmpeg and ffmpegthumbnailer read the real filesystem. Any client that could reach the HTTP port could stream a transcoded media file from anywhere the dms process can read (for example `/res?path=../private/clip.mp4&transcode=web`), and error messages showed whether arbitrary files exist. Client paths are now clamped to the media root, and transcodes only run on regular files that exist under it (#200). Only v1.8.0 is affected.

### Added
- `InterfaceAddrs` option on `ssdp.Server` and `dms.Server` to override how interface addresses are looked up, so SSDP works where `net.Interface.Addrs` is denied (e.g. Android 11+) (#195)
- `.ts` files are registered as `video/mp2t`, so MPEG-TS files stay browsable (#192)

### Fixed
- Thumbnails (`/icon`) are resolved against the media root, not the working directory (#200)
- External subtitles are served when the working directory differs from `-path` (#193)
- `.dms.json` dynamic streams are found when the working directory differs from the media path (#188)
- ffprobe works with IPv6-only HTTP listener addresses (#186)
- SSDP no longer panics when interface addresses can't be read while answering an M-SEARCH
- SSDP M-SEARCH responses skip link-local IPv6 addresses, which clients such as VLC can't use without a zone (#198)
- SSDP sets the multicast TTL on IPv4 sockets (#196)
- Build on OpenBSD (#185)

### Changed
- CI moved from CircleCI to GitHub Actions (#189, #190)

---

## [v1.8.0] — 2026-07-28

### Added
- IPv6 support for SSDP
- Samsung TV fast-forward/rewind support (#169)
- CHANGELOG and FAQ documents
- Justfile with `run` and `browse-root` recipes for development convenience

### Changed
- Content directory is now served through the `fs.FS` interface, allowing any `fs.FS` implementation as the browse root (#167)
- Migrated logging from `anacrolix/log` to standard library `log/slog`
- HTTP listener now uses `net.ParseIP` to correctly select `tcp4` or `tcp6` network
- Subtitle `ProtocolInfo` MIME type changed from `text/plain` to `text/srt` (#183)
- Minimum Go version bumped to 1.25, dependencies and GitHub Actions updated (#177)
- Docker image improvements, including native multi-platform builds with CGO enabled (#168, #177)

### Fixed
- Transcoding is now given an absolute path for ffmpeg, fixing all transcoding when `-path` points outside the working directory (#184)
- Build on platforms other than Linux, macOS and Windows (e.g. FreeBSD), broken by the `fs.FS` migration
- `allowedIps` config file parsing bug (#178)
- `::` in `-http` argument now correctly produces an IPv6 socket (#171)
- goreleaser release workflow (#166)

---

## [v1.7.2] — 2025-06-21

### Added
- `deviceIconSizes` flag for configuring device icon sizes (e.g. `"48:512,128:512"`) (#146)
- Example JSON config file

### Fixed
- Memory leak from `time.After` — replaced with proper timer management
- Slow browse performance on large directories caused by directory walk and ffprobe during `childCount` calculation
- `ssdp.Server.Serve` not returning when closed

---

## [v1.7.1] — 2024-07-04

### Fixed
- Concurrent map read/write race condition

### Changed
- Config file is now loaded before config vars are dumped to logs (#145)

---

## [v1.7.0] — 2024-06-16

### Added
- `-ignore` flag to skip named directories during browsing (#139)
- Dynamic audio streams support (#137)

### Fixed
- SSDP panic with `Int63n` when delay time calculation overflowed (#136)
- SSDP panic when client reports `MX` value of 0 (#124)
- Security fix: bump `golang.org/x/net` to address CVE (#141)

### Changed
- Empty directories are no longer shown in browse results
- Confirmed compatibility with Apple TV 4K and iOS VLC (#127)

---

## [v1.6.0] — 2023-05-10

### Added
- Live streams generated on the fly via `.dms.json` config files (#112)
- Docker image and corresponding GitHub Action (#113)
- Thumbnail parameters configurable via environment variables (#114)
- `content-disposition` header on media responses (#115)
- `-transcodeLogPattern` flag to customize transcode log location (#117)
- Samsung Frame TV compatibility (#110)

### Fixed
- Log level for ignored media files reduced to debug, reducing noise (#121)

---

## [v1.5.0] — 2022-07-06

### Added
- Docker image published via GitHub Actions
- `OnBrowseDirectChildren` and `OnBrowseMetadata` optional interfaces for custom browse handling (#95)
- IP filter callback for SSDP (#96)
- Subtitle support (#79)

### Fixed
- Uninitialized logger on SSDP error (#94)

---

## [v1.4.0] — 2022-01-26

### Added
- Required `connectionManagerService` and `mediaReceiverRegistrarService` UPnP service implementations (#86)
- `audio/ogg` MIME type support (#87)
- Default device icon embedded via `go:embed`
- goreleaser-based release workflow

### Fixed
- Race condition when serving device icons
- Multicast loopback disabled to prevent duplicate SSDP packets
- Skip notifying on link-local unicast addresses

---

## [v1.3.0] — 2021-09-09

### Fixed
- Correct `childCount` reported for containers (affected browse performance on some clients)
- SOAP response elements sorted for spec compliance
- `dc:title` marshalled first in DIDL-Lite responses

---

## [v1.2.2] — 2021-03-22

### Fixed
- Support IPv6 host names with the `address&zone` form

---

## [v1.2.1] — 2021-03-22

### Fixed
- Build constraints for Unix targets

---

## [v1.2.0] — 2020-12-21

### Added
- Initial Dockerfile
- Sample systemd `.service` file
- Web browser compatible transcoding scheme
- Logging of the browse root path

### Fixed
- Images no longer transcoded when transcoding is forced to a specific format
- `SoapAction` header validation tightened

---

## [v1.1.0] — 2019-11-07

### Added
- IPv6 support
- `-force-transcode-to` CLI flag
- CIDR notation support for IP allowlists (#59)
- IP whitelisting mechanism
- Configurable device icon via `-deviceIcon` flag

### Fixed
- Chromecast transcode (#61)
- Race condition in server `Close`

---

## [v1.0.0] — 2019-04-16

### Added
- Go modules support
- Initial tagged release

[Unreleased]: https://github.com/anacrolix/dms/compare/v1.9.1...HEAD
[v1.9.1]: https://github.com/anacrolix/dms/compare/v1.9.0...v1.9.1
[v1.9.0]: https://github.com/anacrolix/dms/compare/v1.8.0...v1.9.0
[v1.8.0]: https://github.com/anacrolix/dms/compare/v1.7.2...v1.8.0
[v1.7.2]: https://github.com/anacrolix/dms/compare/v1.7.1...v1.7.2
[v1.7.1]: https://github.com/anacrolix/dms/compare/v1.7.0...v1.7.1
[v1.7.0]: https://github.com/anacrolix/dms/compare/v1.6.0...v1.7.0
[v1.6.0]: https://github.com/anacrolix/dms/compare/v1.5.0...v1.6.0
[v1.5.0]: https://github.com/anacrolix/dms/compare/v1.4.0...v1.5.0
[v1.4.0]: https://github.com/anacrolix/dms/compare/v1.3.0...v1.4.0
[v1.3.0]: https://github.com/anacrolix/dms/compare/v1.2.2...v1.3.0
[v1.2.2]: https://github.com/anacrolix/dms/compare/v1.2.1...v1.2.2
[v1.2.1]: https://github.com/anacrolix/dms/compare/v1.2.0...v1.2.1
[v1.2.0]: https://github.com/anacrolix/dms/compare/v1.1.0...v1.2.0
[v1.1.0]: https://github.com/anacrolix/dms/compare/v1.0.0...v1.1.0
[v1.0.0]: https://github.com/anacrolix/dms/releases/tag/v1.0.0
