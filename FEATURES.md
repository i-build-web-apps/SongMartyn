# SongMartyn Feature List

**Created:** 2026-02-06 | **Last updated:** 2026-12-31

Living document. Mark items `[x]` when done, add new items freely.

---

## Shipped

### Guest Experience
- [x] QR code join — scan to connect, no app install
- [x] Song search — full-text search across local library
- [x] Queue songs — add to shared queue with one tap
- [x] Vocal assist levels — OFF / LOW / MED / HIGH per song
- [x] Pitch control — adjust key +/- 12 semitones
- [x] Tempo control — adjust speed 0.5x - 2.0x
- [x] Volume control
- [x] Favorites — save/remove favorite songs per session
- [x] Custom avatars — Multiavatar with 6 customizable parts + color picker
- [x] Display name — set and update username
- [x] Session persistence — "The Martyn Handshake" survives refresh/WiFi drops
- [x] AFK detection — modal to return, songs bumped to end of queue
- [x] Connection status indicator

### Admin Panel
- [x] PIN-protected access (local auto-auth, remote requires PIN)
- [x] **Clients tab** — view all connected users, device info, IP, status
- [x] Promote/demote admins
- [x] Kick users
- [x] Block users (5min / 15min / 1hr / 24hr / 1week / permanent)
- [x] Lock/unlock display names
- [x] Set AFK status on behalf of users
- [x] **Queue tab** — reorder, shuffle, skip, clear, remove individual songs
- [x] Play / pause / stop / skip controls
- [x] Auto-play toggle
- [x] Countdown timer between songs ("The Swish")
- [x] **Library tab** — add/remove folder locations, rescan, per-location stats
- [x] Library statistics (total songs, format breakdown, popular songs)
- [x] Directory browser for adding library paths
- [x] **Search logs tab** — query history, not-found tracking, search stats
- [x] **Network tab** — interface selection, QR code, connection URL, mDNS
- [x] **Diagnostics tab** — port checks, display detection, player health, system info
- [x] **Settings tab** — feature toggles, YouTube API, mpv path, TLS certs, display, BGM, holding screen
- [x] Help modals for complex features (network, YouTube API, certs, PIN, mpv, library, yt-dlp)

### Playback & Media
- [x] mpv integration via IPC (cross-platform sockets/named pipes)
- [x] Supported formats: MP4, MKV, WebM, AVI, MP3, M4A, WAV, FLAC, OGG, CDG+MP3
- [x] Dual-audio mixing for vocal assist (lavfi-complex)
- [x] Background music — "The Dawnsong" (YouTube or Icecast sources)
- [x] Crossfade from BGM to karaoke
- [x] Holding screen with custom message
- [x] Scrolling ticker — upcoming singers on screen
- [x] Singer name overlay
- [x] Multi-monitor support — target display selection
- [x] Auto-fullscreen
- [x] Orphan mpv process recovery
- [x] YouTube playback — yt-dlp download with progress, cache reuse, waiting-for-download with timeout

### Networking & Security
- [x] HTTPS with self-signed or custom certificates
- [x] mDNS local discovery (karaoke.local)
- [x] Network interface enumeration and selection
- [x] QR code generation for guest access
- [x] WebSocket real-time communication
- [x] Token-based admin sessions

### Data & Persistence
- [x] SQLite databases (sessions, queue, library)
- [x] Library metadata from filenames and ID3 tags
- [x] MD5 deduplication on library scan
- [x] Song play history and popularity tracking
- [x] Search log analytics
- [x] Database export/import

---

## Backlog

### High Priority
- [x] YouTube search & queue — search via Data API or yt-dlp (no key needed), download via yt-dlp with phase/ETA progress, 2-at-a-time scheduler prioritising the next song, cancel on skip, stale yt-dlp detection, guest notified on failure
- [ ] Persist runtime settings — save config changes to disk so they survive restart

### Medium Priority
- [ ] Audio separation — strip vocals from any track using Demucs/UVR5 (needs help modal: GPU reqs, install steps)
- [ ] Lyrics display overlay — show synced lyrics on screen (needs help modal: timing file formats)
- [ ] Custom venue branding — logo, colors, theme customization
- [ ] Duet mode — two singers, split vocal channels
- [ ] Song request system — guests can request songs not in library

### Low Priority
- [ ] Chromecast / AirPlay output (needs help modal: discovery, pairing)
- [ ] Multi-room support — multiple queues on one server (needs help modal: networking)
- [ ] Analytics dashboard — play counts, popular times, singer stats
- [ ] PipeWire integration — low-latency audio routing
- [ ] Mobile app (PWA) — installable home screen app

### Polish & QA
- [ ] Comprehensive test suite (see TESTING_PLAN.md)
- [ ] Accessibility audit — screen reader, keyboard nav, contrast
- [ ] Offline resilience — graceful handling when server unreachable
- [ ] Rate limiting on WebSocket messages

---

## Ideas (Unscored)

_Drop raw ideas here. Move to Backlog once they have a clear scope._

-       MEDIUM: No validation on display name content
  -  2. Double-close panic on countdownStop channel — If admin presses "Start Now" while a countdown goroutine is finishing, the channel can be closed twice, causing a panic.
       CRITICAL: No recovery from mpv IPC disconnect (detection added 2026-12-31; auto-restart still manual via Playback Health)
-        HIGH: SQLite writes without WAL mode
-        HIGH: Unchecked errors from mpv IPC calls throughout
-        MEDIUM: handleSettings overwrites entire .env file
       MEDIUM: library.ClearSongHistory references non-existent column
       HIGH: Goroutine leak in YouTube download wait loop (fixed 2026-12-31)
-        HIGH: No cache cleanup for YouTube downloads
       MEDIUM: Hub broadcast channel can fill up
       MEDIUM: mpv process orphaning on unclean shutdown
       HIGH: Excessive re-renders from broadcastState
-        MEDIUM: No debouncing on search
       MEDIUM: MartynKey stored in localStorage without encryption
       HIGH: No graceful HTTP server shutdown
       HIGH: Settings POST overwrites .env (mentioned above, but operational impact)
       HIGH: No song deduplication in queue (persistence of duplicates fixed 2026-12-31; dedupe itself still open)
       MEDIUM: No audio normalization

       MEDIUM: No way to cancel a YouTube download (fixed 2026-12-31: cancelled on skip/remove/clear)
