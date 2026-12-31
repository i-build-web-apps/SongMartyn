# SongMartyn — End-to-End Flow

**Created:** 2026-04-24 | **Last updated:** 2026-04-25

This document traces the **actual** code paths for the two flows that matter at a home karaoke night:

1. A guest adding a song to the queue.
2. The admin starting and running a playlist.

It is written for both (a) the operator running a party and (b) anyone debugging playback stalls or gaps. Every backend step has a `file:line` reference.

---

## 1. Flow Overview (one-page mental model)

```
┌──────────── Guest ────────────┐            ┌──────────── Admin ───────────┐
│  Home.tsx                     │            │  Admin.tsx                    │
│   └─ Search overlay           │            │   └─ Player control bar       │
│       └─ picks song           │            │       └─ Mode (Singer/Admin/   │
│           └─ ConfirmSongModal │            │          Autoplay) + Countdown │
│               └─ ws queue_add │            │           └─ ws admin_play_*   │
└───────────────┬───────────────┘            └───────────────┬───────────────┘
                │                                            │
                ▼                                            ▼
        main.go OnQueueAdd                       main.go OnAdminPlayNext /
        (1144–1238)                              OnAdminStartNow (1652–1664)
         │                                               │
         │ starts yt-dlp immediately                     │ schedules countdown
         │ queue.Add() → broadcast                       │ when 0 → playNextSongNow
         ▼                                               ▼
  ytdl.StartDownload(videoID)               playCurrentSong() (2426–2586)
  (ytdl.go:118)                             │
                                            ├─ yt-dlp file ready? → mpv.LoadFile
                                            │                       (mpv.go:557)
                                            │
                                            └─ not ready → holding screen +
                                               500ms poll (up to 10min) (2488)
                                                                         │
                                               ready → recursive         │
                                               playCurrentSong ◄─────────┘

  Song ends naturally:
    mpv playback monitor → OnTrackEnd (1779) → queue.Skip() →
      Singer:  startCountdown   (singer presses Start)
      Autoplay: startAutoplayDelay (server starts)
      Admin:    hold + BGM, admin presses Play
```

---

## 2. Guest: Adding a Song

### 2.1 UI path (frontend)

| Step | Component | File:line |
|------|-----------|-----------|
| Lands on `/`, scans QR or opens URL | `Home.tsx` | `frontend/src/pages/Home.tsx:79-121` |
| Sends `handshake` with stored `martyn_key` | `useWebSocket.ts` | `frontend/src/hooks/useWebSocket.ts:67-75` |
| Taps "Search for Songs" → full-screen overlay | `Search.tsx` | `frontend/src/components/Search.tsx:312` |
| Types query (300ms debounce) → library or YouTube | `Search.tsx` | `frontend/src/components/Search.tsx:221-245` |
| Picks a song → `ConfirmSongModal` (vocal assist picker) | `Search.tsx` | `frontend/src/components/Search.tsx:84-162` |
| Confirms → `addToQueue()` → `queue_add` WS message | `searchStore.ts` | `frontend/src/stores/searchStore.ts:260-309` |
| Receives `state_update`, sees song with singer badge and, for YouTube, a download progress bar | `Queue.tsx` | `frontend/src/components/Queue.tsx:56-85` |

### 2.2 Backend path

| Step | Code | File:line |
|------|------|-----------|
| `queue_add` hub message → `OnQueueAdd` handler | — | `backend/cmd/songmartyn/main.go:1144-1238` |
| YouTube branch: check cache via `ytDownloader.GetFilePath(videoID)` | — | `main.go:1180` |
| If **not** cached → `ytDownloader.StartDownload(videoID)` kicked off **immediately** (download begins before song reaches top of queue) | — | `main.go:1187` |
| `queue.Add(song)` → persists + triggers `onChange` | — | `backend/internal/queue/queue.go` |
| `onChange` callback → `broadcastState()` | — | `main.go:1774-1775` |
| First-song-in-queue + autoplay mode → 2s later calls `playCurrentSong()` | — | `main.go:1227-1232` |

### 2.3 What the guest sees

- **Queued for download…** (grey) → **progress bar 0–100%** → clear indicator when ready. (`Queue.tsx:56-85`)
- **Already in queue** → warning toast, no duplicate add. (`searchStore.ts:269-272`)
- **Download failed** → red "Download failed — will skip" label. (`Queue.tsx:60-64`)

### 2.4 Caveats / gotchas

- Downloads **always** start at queue-add time — they do **not** wait for the song to reach the top. This is the right design; if the queue is moving fast, only short songs risk arriving-before-ready.
- There is **no lookahead pre-download** of the *next* song by the server — the system relies on the per-song download having finished by the time the queue advances.
- Song IDs with prefix `youtube:VIDEO_ID` are the trigger for the entire yt-dlp pipeline. Library songs skip all of it.

---

## 3. Admin: Starting & Running a Playlist

### 3.1 Auth + dashboard

| Step | File:line |
|------|-----------|
| `/admin` → PIN form → `/api/admin/auth` | `frontend/src/pages/Admin.tsx:33-76` |
| Header, player control bar, tabs (Clients / Queue / Library / Logs / Network / Diagnostics / Settings) | `Admin.tsx:3960-4279` |

### 3.2 Playback modes (set once, then forget)

Choose the mode that matches your party style. Set from the Admin control bar (`Admin.tsx:4162-4218`).

| Mode | How the next song starts | Best for |
|------|--------------------------|----------|
| **Singer** | The next singer taps a big "Start Your Song!" button on their phone. Admin never needs to touch the playlist. | Confident crowd, hands-off host |
| **Admin** | The host taps **Play** for each song. Full control. | Small group, host wants control |
| **Autoplay** | Server starts the next song automatically after `countdown_timer + autoplay_delay` seconds. | Background-style / continuous play |

Set the **countdown timer** (5/10/15/20/30s) and, for autoplay, the **delay** (0/3/5/10/15s). Countdown is the "singer, get ready" window before audio begins.

### 3.3 The moment of "start the playlist"

**Admin presses Play (or `admin_start_now`)**

```
admin_play_next / admin_start_now
        │
        ▼
startPlayCountdown(seconds)    main.go:2299-2403
        │
        ├─ seconds==0 → playNextSongNow()         main.go:2415
        └─ seconds>0  → 1s ticker loop; at 0 → playNextSongNow()
        │
        ▼
playCurrentSong()              main.go:2426-2586
        │
        ├─ song is library file → mpv.LoadFile      mpv.go:557
        ├─ song is CDG pair    → mpv.LoadCDG        mpv.go:759
        ├─ song has stems      → mpv.SetVocalMix    mpv.go:1082
        │
        └─ song is YouTube:
              cached?  yes → LoadFile
                       no  → show holding screen, start yt-dlp,
                             poll every 500ms, recursive call when ready
                             (10-minute hard timeout)      main.go:2488-2522
```

### 3.4 Song → song transition (the seamlessness path)

**Natural end (mpv duration reached)**:

1. `StartPlaybackMonitor` polls mpv position every 500ms (`mpv.go:1171-1322`).
2. When within 500ms of duration → fires `OnTrackEnd`.
3. `OnTrackEnd` (`main.go:1779-1828`):
   - `setIdle(true)` — prevents premature "Now Playing" flash.
   - `queue.Skip()` → broadcasts new queue.
   - If there's a next song, branch on playback mode:
     - **Autoplay** → `startAutoplayDelay(singerKey)`.
     - **Singer** → `startCountdown(singerKey)` + show "Start Your Song!" button.
     - **Admin** → show holding screen + BGM, wait for admin Play.
   - If no next song → BGM or holding screen.

**Manual skip** (admin or natural song end via the skip button):

- `OnSkip` (`main.go:1312-1329`) → `mpv.StopPlayback()` → `setIdle(true)` → `queue.Next()` → `startCountdown()`.
- Flows into the same countdown → `playCurrentSong()` path.

### 3.5 Queue management (admin)

| Action | Where | WS message |
|--------|-------|------------|
| Drag-reorder | Queue tab | `queue_move(from, to)` |
| Remove | X on card | `queue_remove(songId)` |
| Clear all | Confirm dialog | `queue_clear` |
| Shuffle (upcoming only) | Button, ≥2 songs | `queue_shuffle` |
| Skip current | Skip button on Now Playing | `skip` |
| Key / tempo shift (while playing) | Slider ±12 semitones, 50–200% | `set_key_change`, `set_tempo_change` |

---

## 4. Hosting a Home Karaoke Night — Practical Guide

1. **Launch the server** on the host machine (SongMartyn binary). It serves both the admin app and the guest app on the LAN.
2. **Open `/admin`**, enter PIN.
3. **Pick a playback mode** (see 3.2). For most home parties: **Autoplay** with 10s countdown and 3s delay gives a smooth, hands-off experience; **Singer** mode is the most fun with a confident group.
4. **Show the QR code** (Header → QR button). Guests scan → land on `/` → pick a display name → can start queueing immediately.
5. **First song**: as soon as anyone adds a song in autoplay mode, playback auto-starts after 2s (`main.go:1227-1232`).
6. **During the party**:
   - Keep the admin screen visible so you can see the download badge on any queued YouTube song — red "Download failed" means remove it.
   - The key/tempo controls only affect the *currently playing* song. Change them mid-song to help the singer.
   - Background music (BGM) fills gaps automatically when the queue is empty.

---

## 5. Known failure modes (and what the user sees)

| Failure | Guest sees | Admin sees | Current behaviour |
|---------|-----------|-----------|-------------------|
| yt-dlp binary missing / failing to launch | Song sits on "Queued for download…" | Same | **No verification** that download actually starts. Wait up to **10 minutes** on holding screen if song reaches top of queue. |
| Slow network / large video | Progress crawls | Progress crawls | No in-player "downloading X%" overlay. Can't skip during the wait. |
| Cached file deleted externally | n/a | n/a | `GetFilePath` returns a path, `mpv.LoadFile` fails → `handleSongLoadError` → song skipped. Works, but no cache re-validation. |
| mpv IPC hang | Nothing happens | Nothing happens | No timeout on `conn.Call` — theoretically can block indefinitely. Low probability. |
| Download wins race between add and top-of-queue | — | — | Normal path; works. |
| Song reaches top of queue before download finishes | Holding screen, no indication why | Same | Polls every 500ms until ready; seamless **if** download is close to done; **stall** if far from done. |

The three **likely** culprits for the "sometimes stalls and doesn't play" symptom are the first two rows, plus any long wait for an in-progress download. See the diagnosis notes in §6.

---

## 6. Diagnosis notes for the observed stall

Paths reviewed:

- `playCurrentSong` — `main.go:2426-2586`
- yt-dlp wait goroutine — `main.go:2488-2522`
- `OnTrackEnd` handoff — `main.go:1779-1828`
- `queue.Skip` / `queue.Next` — `backend/internal/queue/queue.go:289-333`
- `mpv.LoadFile` / `LoadCDG` / `SetVocalMix` — no timeouts on `conn.Call`

Primary finding: **there is no lookahead pre-download of the *next* song.** Every song is downloaded on queue-add, which works for long queues but fails when:

- A short song runs out before its successor has finished downloading, or
- yt-dlp has failed silently (binary crash, rate limit) and the download state is stuck in "pending" with 0% progress.

In both cases `playCurrentSong` parks on the holding screen in a 500ms-polling goroutine with a **10-minute** timeout and **no user-facing indication** of why nothing is happening.

Secondary findings:

- Cached file is not re-validated with `os.Stat` before being passed to mpv.
- mpv IPC calls do not have a per-call timeout.
- `StartDownload` is not checked for "did it actually transition to StatusDownloading within N seconds" — so a dead yt-dlp is indistinguishable from a slow one.

---

## 7a. Defaults, presets, BGM coverage, and watchdog (2026-04-25)

A second batch of changes hardens the playback flow further and turns the loose mode toggles into named presets:

**BGM defaults baked in.** A fresh install now defaults to `BGM_ENABLED=true`, `BGM_SOURCE=icecast`, `BGM_URL=https://ice1.somafm.com/groovesalad-128-mp3`, `BGM_VOLUME=40`. SomaFM Groove Salad (ambient/downtempo, listener-supported, no ads) plays out of the box — first-time hosts get audio without configuring anything. `main.go` BGM defaults block.

**First song never auto-starts.** The 2-second auto-start-on-first-queue-add path is removed. The first song always requires an explicit Play (admin) or Start-Your-Song (singer mode). When the queue is empty and someone queues the first song, BGM continues playing on the holding screen instead. Aligns with streaming-platform convention; gives the host a deliberate "the party begins now" moment.

**BGM is the universal filler.** `ensureBGMPlaying()` is called from every "holding screen" code path: startup, queue-add to empty queue, between-song countdown (`startCountdown`), autoplay delay (`startAutoplayDelay`), admin-initiated countdown (`startPlayCountdown`), yt-dlp wait (`playCurrentSong` wait branch). BGM is faded out (800ms) when a karaoke song actually starts, and faded back in (2s) when it gives way to the holding screen.

**Party / KJ / Custom presets.** Three named modes accessible from a single button in the admin control bar:
- **Party** — autoplay, 5s countdown, 0s delay, BGM 40%, no singer name overlay, no fair rotation. Hands-off momentum for friend groups.
- **KJ** — admin mode, 15s countdown, BGM 30%, singer name overlay on, fair rotation on. Ceremony for "real" karaoke nights.
- **Custom** — derived label that appears whenever the values diverge from both named presets.

Backend authoritative values live in `playbackPresets` (`main.go`). Frontend matches against the same constants. `POST /api/admin/preset` with `{"name": "party"|"kj"}` applies all six values atomically: playback config, BGM volume, singer overlay, fair rotation. Settings persist to the config file.

**Playback watchdog with graduated recovery.** A background goroutine ticks every 5s and inspects five invariants:

| Invariant | Trigger | Recovery |
|-----------|---------|----------|
| `mpv_running` | mpv process down | **hard** — restart mpv, re-kick playback or BGM |
| `no_playback_stall` | song set, not idle, not playing, no countdown, no yt wait | **soft** — re-invoke `playCurrentSong` |
| `countdown_progressing` | seconds value unchanged for >15s while active | **hard** — cancel countdown, force `playNextSongNow` |
| `bgm_matches_state` | should-play but isn't | **soft** — `ensureBGMPlaying` |
| `idle_matches_queue` | queue empty but not idle | **soft** — `setIdle(true)`, BGM, holding screen |

Every event lands in a 50-entry ring buffer. Events kind/action/message are surfaced via `GET /api/admin/playback-health` along with the current invariant pass/fail set.

**Manual recovery from the admin UI.** New `Playback Health` panel at the top of the Diagnostics tab. Shows live invariant ticks (refreshes every 3s), recent watchdog events with colour-coded action level, and three buttons:
- **Kick playback** — `POST /api/admin/playback-recover {"action":"kick"}` → re-invokes `playCurrentSong`.
- **Restart mpv** — kills and restarts the mpv process, then resyncs playback or BGM.
- **Nuclear reset** — cancels any pending download wait, cancels any countdown, skips the current song, stops mpv playback, resets to idle, restarts BGM. The "I just want it unstuck right now" button.

Every manual recovery is logged to the same ring buffer the watchdog uses, so the admin sees their own intervention alongside automatic ones.

---

## 7. Reliability fixes applied (2026-04-24)

The diagnosis in §6 drove four targeted changes — the flow trace above is still accurate, but the failure modes in §5 behave differently now:

1. **Lookahead pre-download.** `playCurrentSong` now calls `prefetchUpcomingDownloads(2)` (`main.go`), which kicks off `yt-dlp` for the next two YouTube songs after the current position. Downloads for song N+1 and N+2 start as soon as song N starts playing, so by the time the queue advances, they are (usually) already cached.
2. **Fail-fast on stuck `yt-dlp`.** The wait goroutine now checks whether the downloader's state has transitioned out of `StatusPending` within 15 seconds. If not — yt-dlp is missing, crashed, or rate-limited — the song is skipped immediately via `handleSongLoadError` instead of parking on the holding screen for 10 minutes.
3. **Cache re-validation.** Before using `GetFilePath`, the path is `os.Stat`ed. If the file was deleted externally, the cache entry is ignored and the download re-kicks automatically.
4. **Visible download progress.** While the server is parked waiting, state is rebroadcast every 500 ms and `NowPlaying.tsx` renders a "Downloading 42%" pill and progress bar in place of the silent "Paused" state, so the crowd sees the system is working rather than hung.

Not yet addressed (future work if symptoms persist): per-call timeouts on `mpv.conn.Call`, and a user-facing "Skip this download" action during the wait.

---

## 8. File reference index

| Area | File | Key lines |
|------|------|-----------|
| Add song (backend) | `backend/cmd/songmartyn/main.go` | 1144-1238 |
| Skip | `backend/cmd/songmartyn/main.go` | 1312-1329 |
| Track ended | `backend/cmd/songmartyn/main.go` | 1779-1828 |
| Admin start (countdown) | `backend/cmd/songmartyn/main.go` | 2299-2403 |
| playCurrentSong | `backend/cmd/songmartyn/main.go` | 2426-2586 |
| Song load error | `backend/cmd/songmartyn/main.go` | 2588-2611 |
| mpv LoadFile / LoadCDG / SetVocalMix | `backend/internal/mpv/mpv.go` | 557, 759, 1082 |
| Playback monitor | `backend/internal/mpv/mpv.go` | 1171-1322 |
| mpv end-file event | `backend/internal/mpv/mpv.go` | 1344-1398 |
| Queue Next / Skip | `backend/internal/queue/queue.go` | 289-333 |
| yt-dlp StartDownload | `backend/internal/ytdl/ytdl.go` | 118-156 |
| Search overlay | `frontend/src/components/Search.tsx` | 84-415 |
| Queue card | `frontend/src/components/Queue.tsx` | 56-290 |
| Now Playing / holding | `frontend/src/components/NowPlaying.tsx` | 69-202 |
| Admin control bar | `frontend/src/pages/Admin.tsx` | 3960-4279 |
| useWebSocket | `frontend/src/hooks/useWebSocket.ts` | 11-110 |
| WS service | `frontend/src/services/websocket.ts` | 25-340 |
