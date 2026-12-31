<p align="center">
  <img src="landing/logo.jpeg" alt="SongMartyn Logo" width="300">
</p>

<h1 align="center">SongMartyn</h1>

<p align="center">
  <strong>The ultimate self-hosted karaoke party system</strong><br>
  Let guests queue songs from their phones while you focus on the fun.
</p>

<p align="center">
  <a href="#features">Features</a> •
  <a href="#how-it-works">How It Works</a> •
  <a href="#quick-start">Quick Start</a> •
  <a href="#requirements">Requirements</a>
</p>

---

## Why SongMartyn?

**No more passing around song books.** No more waiting in line at a machine. No more expensive per-song fees.

SongMartyn transforms any computer with a TV into a professional karaoke setup. Guests scan a QR code to browse your library and queue songs from their own phones — no app download required.

**Your music. Your network. Your control.**

---

## Features

### For Your Guests

- **Instant Access** — Scan QR code to join, no app needed
- **Browse & Search** — Find songs by title or artist
- **Queue Songs** — Add to the shared queue with one tap
- **Personal Avatars** — Customize your identity with unique avatars
- **Vocal Assist Levels** — Choose how much backing vocal support you want

### For Hosts & DJs

- **Real-Time Admin Panel** — Control everything from any device
- **User Management** — Promote admins, kick trolls, block repeat offenders
- **Queue Control** — Reorder, shuffle, skip, or clear the queue
- **Background Music** — Auto-play music when the queue is empty
- **Fair Rotation** — Ensure everyone gets a turn
- **AFK Detection** — Bump absent singers to the end

### Technical Highlights

- **Bring Your Own Library** — MP4, MKV, MP3, CDG+MP3, and more
- **YouTube Integration** — Search and queue YouTube karaoke videos (needs yt-dlp; a YouTube Data API key is optional and makes search faster)
- **Secure by Default** — HTTPS encryption, PIN-protected admin access
- **Pitch & Tempo Control** — Adjust key and speed on the fly
- **Scrolling Ticker** — Show upcoming singers on screen
- **Custom Holding Screen** — Display your message between songs

---

## How It Works

```
┌─────────────────────────────────────────────────────────────┐
│                      YOUR LOCAL NETWORK                      │
│                                                              │
│    📱 Guests              📱 Admin              🖥️ Server    │
│    scan QR code           controls              runs         │
│    queue songs            the show              SongMartyn   │
│         │                    │                      │        │
│         └────────────────────┴──────────────────────┘        │
│                              │                               │
│                              ▼                               │
│                     📺 TV / Projector                        │
│                     displays karaoke                         │
│                                                              │
└─────────────────────────────────────────────────────────────┘
```

1. **Start SongMartyn** on a computer connected to your TV
2. **Guests scan the QR code** shown on screen
3. **Everyone browses and queues** songs from their phones
4. **Songs play automatically** with countdown timers between singers
5. **You control the party** from the admin panel

---

---

## Quick Start

### 1. Install the supporting tools

SongMartyn is a single binary, but it shells out to **mpv** for playback and, for YouTube, to **yt-dlp** plus its two dependencies **ffmpeg** (merges video + audio) and a **JavaScript runtime** (deno recommended; Node 22+ also works). yt-dlp must be recent: builds older than ~90 days fail every YouTube download with HTTP 403.

**macOS** ([Homebrew](https://brew.sh)):
```bash
brew install mpv yt-dlp ffmpeg deno
# later: brew upgrade yt-dlp
```

**Debian / Ubuntu** (do not use `apt install yt-dlp`, it is years out of date; `apt install nodejs` is Node 18/20, too old for yt-dlp):
```bash
sudo apt install mpv ffmpeg pipx
pipx install "yt-dlp[default]" && pipx ensurepath
curl -fsSL https://deno.land/install.sh | sh     # then open a new terminal
# later: pipx upgrade yt-dlp
```
Alternative for yt-dlp (self-updating with `yt-dlp -U`):
```bash
sudo curl -L https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp -o /usr/local/bin/yt-dlp && sudo chmod a+rx /usr/local/bin/yt-dlp
```

**Windows** (winget is built into Windows 10/11; open a new terminal afterwards):
```powershell
winget install shinchiro.mpv yt-dlp.yt-dlp Gyan.FFmpeg DenoLand.Deno
# later: winget upgrade yt-dlp.yt-dlp
```
Alternatives: `scoop bucket add extras && scoop install mpv yt-dlp ffmpeg deno` or `choco install mpv yt-dlp ffmpeg deno`.

**Verify:** `mpv --version`, `yt-dlp --version` (a date within the last ~90 days), `ffmpeg -version`, `deno --version` (2.3+). The admin panel's **Install mpv** / **Install yt-dlp** buttons and the Diagnostics tab run the same checks.

### 2. Download & Run

Grab the archive for your OS from the [latest release](https://github.com/i-build-web-apps/SongMartyn/releases/latest) (`songmartyn_<version>_<os>_<arch>.tar.gz` or `.zip`), extract it, and run the binary from a terminal:

```bash
./songmartyn            # Windows: songmartyn.exe
```

Starting from a terminal matters: apps launched from Finder/Dock or a desktop shortcut do not inherit your shell PATH, so Homebrew/MacPorts/pipx installs may not be found. If a tool still is not detected, set `YTDLP_PATH=` (yt-dlp) or `VIDEO_PLAYER=` (mpv) in `songmartyn.config`, which is created on first launch next to the binary.

<details>
<summary>Build from source instead</summary>

```bash
git clone https://github.com/i-build-web-apps/SongMartyn.git
cd SongMartyn

# Build frontend
cd frontend && npm install && npm run build
cp -r dist ../backend/

# Build backend
cd ../backend && go build -o songmartyn ./cmd/songmartyn

# Run! (a TLS certificate is generated on first launch if none exists)
./songmartyn
```
</details>

### 3. Open Admin Panel

Navigate to `https://localhost:8443/admin` and add your music folders.

---

## Requirements

| Component | Requirement | Install (see [Quick Start](#quick-start)) |
|-----------|-------------|------|
| **OS** | Windows 10+, macOS 10.15+, or Linux | |
| **Player** | [mpv](https://mpv.io/installation/) | `brew install mpv` / `sudo apt install mpv` / `winget install shinchiro.mpv` |
| **YouTube (optional)** | [yt-dlp](https://github.com/yt-dlp/yt-dlp/wiki/Installation), current (< 90 days old) | `brew install yt-dlp` / `pipx install "yt-dlp[default]"` / `winget install yt-dlp.yt-dlp` |
| | [ffmpeg](https://ffmpeg.org/download.html) (merges video + audio) | `brew install ffmpeg` / `sudo apt install ffmpeg` / `winget install Gyan.FFmpeg` |
| | JavaScript runtime: [Deno](https://docs.deno.com/runtime/getting_started/installation/) 2.3+ (recommended) or [Node](https://nodejs.org/en/download) 22+, see [yt-dlp EJS wiki](https://github.com/yt-dlp/yt-dlp/wiki/EJS) | `brew install deno` / `curl -fsSL https://deno.land/install.sh \| sh` / `winget install DenoLand.Deno` |
| **Network** | All devices on same WiFi network | |
| **Display** | Computer + TV/Projector | |

### Supported Formats

**Video:** MP4, MKV, WebM, AVI
**Audio:** MP3, M4A, WAV, FLAC, OGG
**Karaoke:** CDG+MP3 pairs

---

## Configuration

On first launch SongMartyn writes `songmartyn.config` in the directory it was started from, with every option documented inline. Edit it and restart, or change most settings from the admin panel's Settings tab. Environment variables with the same names override the file.

```ini
HTTPS_PORT=8443          # HTTPS port (default: 8443)
ADMIN_PIN=               # Set for remote admin access (localhost needs no PIN)
YOUTUBE_API_KEY=         # Optional: faster YouTube search (yt-dlp search is used without it)
YTDLP_PATH=              # Optional: full path to yt-dlp if it is not on PATH
VIDEO_PLAYER=mpv         # Path to mpv if it is not on PATH
BGM_ENABLED=true         # Background music when idle
```

---

## Roadmap

- [ ] Custom venue branding (logo, colors)
- [ ] Lyrics display overlay
- [ ] Audio separation (remove vocals from any song)
- [ ] Analytics dashboard
- [ ] Chromecast support

---

## Support

- **Issues:** [GitHub Issues](https://github.com/i-build-web-apps/SongMartyn/issues)
- **Discussions:** [GitHub Discussions](https://github.com/i-build-web-apps/SongMartyn/discussions)

---

## License

Source Available — See [LICENSE](LICENSE) for details.

Personal use permitted. Commercial use requires a license.

---

<p align="center">
  <strong>SongMartyn</strong> — Making karaoke nights unforgettable.
</p>
