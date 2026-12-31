import { useState } from 'react';

// Help content definitions for complex admin features
export const HELP_CONTENT = {
  network: {
    title: 'Network Configuration',
    sections: [
      {
        heading: 'What is this?',
        content: `SongMartyn needs to know which network address to advertise to guests. When guests scan the QR code, they'll be directed to this address to join the karaoke session.`,
      },
      {
        heading: 'Choosing the Right Interface',
        content: `
- **Wi-Fi**: Best for most home setups. Guests connect to the same Wi-Fi network as the server.
- **Ethernet**: More reliable for wired setups. Use if your karaoke machine is connected via cable.
- **VPN**: Only use if guests are connecting through a VPN tunnel.

The interface marked "Active" with a green badge is currently connected and working.`,
      },
      {
        heading: 'Troubleshooting',
        content: `
- **Guests can't connect?** Make sure they're on the same network (Wi-Fi or LAN).
- **Multiple IPs shown?** Choose the one in your local network range (usually 192.168.x.x or 10.x.x.x).
- **Behind a router?** Port forwarding may be needed for external access (advanced).`,
      },
    ],
  },

  youtubeApi: {
    title: 'YouTube API Setup',
    sections: [
      {
        heading: 'What is this?',
        content: `The YouTube Data API lets your guests search for karaoke videos directly from YouTube. Without an API key, YouTube search still works through yt-dlp but takes a few seconds longer; the key makes it near-instant.`,
      },
      {
        heading: 'Getting an API Key',
        content: `
1. Open the **YouTube Data API** page and click **Enable**
2. Go to the **Credentials** page
3. Click **Create Credentials** > **API Key**
4. Copy the key and paste it into the field above

That's it! The free tier gives you 10,000 quota units per day (roughly 100 searches).`,
        links: [
          { label: 'Enable YouTube Data API', url: 'https://console.cloud.google.com/marketplace/product/google/youtube.googleapis.com' },
          { label: 'Create Credentials', url: 'https://console.cloud.google.com/apis/credentials' },
        ],
      },
      {
        heading: 'Security Tips',
        content: `
- Restrict your API key to the **YouTube Data API v3** only (under "API restrictions")
- Optionally restrict by IP address if your server has a fixed IP
- YouTube API keys are free but have daily quotas
- The key is stored locally in your songmartyn.config file`,
      },
    ],
  },

  certificates: {
    title: 'TLS/HTTPS Certificates',
    sections: [
      {
        heading: 'Why HTTPS?',
        content: `Modern browsers require HTTPS for many features SongMartyn uses, including:
- WebSocket connections (secure real-time updates)
- Camera/microphone access (for future features)
- Service workers (offline support)

Without HTTPS, guests may see security warnings or features may not work.`,
      },
      {
        heading: 'Self-Signed Certificates',
        content: `SongMartyn automatically generates self-signed certificates on first run. These are stored in:

\`backend/certs/cert.pem\` and \`backend/certs/key.pem\`

Guests will see a browser warning the first time they connect - this is normal for self-signed certificates. They can click "Advanced" > "Proceed" to continue.`,
      },
      {
        heading: 'Using Real Certificates (Advanced)',
        content: `For production use without warnings, you can use certificates from:
- **Let's Encrypt** (free, requires domain name)
- **Your organization's CA**

Replace the files in \`backend/certs/\` with your certificate and key.`,
        links: [
          { label: "Let's Encrypt", url: 'https://letsencrypt.org/' },
          { label: 'Certbot (Easy Let\'s Encrypt)', url: 'https://certbot.eff.org/' },
        ],
      },
    ],
  },

  adminPin: {
    title: 'Admin PIN & Remote Access',
    sections: [
      {
        heading: 'How it Works',
        content: `The admin PIN controls who can access the admin panel remotely:

- **No PIN set**: Only localhost (this computer) can access admin features
- **PIN set**: Anyone with the PIN can access admin from any device on the network`,
      },
      {
        heading: 'Security Recommendations',
        content: `
- Use a strong PIN (at least 6 characters)
- Change the PIN if you suspect it's been shared
- Changing the PIN immediately logs out all remote admin sessions
- Local access (from this computer) never requires a PIN`,
      },
      {
        heading: 'When to Use Remote Admin',
        content: `Enable remote admin access when you need to:
- Control the karaoke system from your phone
- Let a co-host manage the queue
- Administer from a different room

Keep it disabled if you only manage from the server computer.`,
      },
    ],
  },

  videoPlayer: {
    title: 'Video Player (mpv)',
    sections: [
      {
        heading: 'What is this?',
        content: `mpv is the free, open-source media player SongMartyn launches to show karaoke videos on the TV. SongMartyn starts it with its own flags (fullscreen on the chosen display, hardware decoding, no on-screen controls) and drives it over a local control socket. It plays everything in your library including CDG+MP3 pairs.

mpv must be installed on the computer running SongMartyn. Nothing is needed on guests' phones.`,
      },
      {
        heading: 'Install: macOS',
        content: `**Recommended (Homebrew):**
\`brew install mpv\`

Alternatives:
- MacPorts: \`sudo port install mpv\`
- Pre-built mpv.app from stolendata. If you use the .app bundle, set Video Player Path to \`/Applications/mpv.app/Contents/MacOS/mpv\`.

No Homebrew yet? Install it from brew.sh first (one command, shown on that page).`,
        links: [
          { label: 'Homebrew', url: 'https://brew.sh' },
          { label: 'mpv.app builds (stolendata)', url: 'https://laboratory.stolendata.net/~djinn/mpv_osx/' },
        ],
      },
      {
        heading: 'Install: Debian / Ubuntu Linux',
        content: `**Recommended (apt):**
\`sudo apt install mpv\`

Other distros: Fedora \`sudo dnf install mpv\`, Arch \`sudo pacman -S mpv\`.

The distro package is fine for mpv (unlike yt-dlp, it does not go stale).`,
      },
      {
        heading: 'Install: Windows',
        content: `**Recommended (winget, built into Windows 10/11):**
\`winget install shinchiro.mpv\`

Alternatives:
- Scoop: \`scoop bucket add extras\` then \`scoop install mpv\`
- Chocolatey: \`choco install mpv\`
- Manual: download the latest \`mpv-x86_64-*.7z\` from shinchiro's releases, extract to \`C:\\mpv\`, and add that folder to PATH (or set Video Player Path to \`C:\\mpv\\mpv.exe\`).

Open a new terminal after installing so PATH changes take effect.`,
        links: [
          { label: 'shinchiro Windows builds', url: 'https://github.com/shinchiro/mpv-winbuild-cmake/releases' },
          { label: 'mpv on Chocolatey', url: 'https://community.chocolatey.org/packages/mpv' },
        ],
      },
      {
        heading: 'Verify it works',
        content: `1. In a terminal run \`mpv --version\` – the first line should read \`mpv 0.3x.x\` or newer.
2. In SongMartyn click **Install mpv** next to Video Player Path. A green banner with the version and path means SongMartyn can launch it.
3. The Diagnostics tab also shows mpv status; use **Refresh** after installing.`,
      },
      {
        heading: 'Not found even though installed?',
        content: `SongMartyn only sees programs on its own PATH. Apps launched from Finder, the Dock or a desktop shortcut do NOT inherit your shell PATH, so Homebrew (\`/opt/homebrew/bin\`), MacPorts (\`/opt/local/bin\`) and Scoop installs can be invisible.

Fixes, pick one:
- Start SongMartyn from a terminal so it inherits your PATH.
- Set **Video Player Path** above to the full path of the binary, e.g. \`/opt/homebrew/bin/mpv\`, \`/opt/local/bin/mpv\`, \`/usr/bin/mpv\` or \`C:\\mpv\\mpv.exe\`, then Save.
- Or edit \`VIDEO_PLAYER=\` in \`songmartyn.config\` (created on first launch in the folder you run SongMartyn from, next to the binary) and restart. The admin field and the config key are the same setting.`,
      },
      {
        heading: 'Troubleshooting',
        content: `- **Black window, audio plays**: usually a GPU/driver problem with hardware decoding. Test outside SongMartyn with \`mpv --hwdec=no yourfile.mp4\`; if that works, update your graphics drivers. On Windows prefer a current shinchiro build over old copies.
- **No audio**: SongMartyn starts mpv with \`--ao=coreaudio\` (macOS), \`--ao=wasapi\` (Windows) or \`--ao=pipewire,pulse,alsa\` (Linux). Set the TV/HDMI as the system default output device, then restart playback. \`mpv --ao=help\` lists what your build supports.
- **Window on the wrong screen**: pick the display in Settings > Display; SongMartyn passes \`--screen\`/\`--fs-screen\` to mpv.
- **Stuttering**: check hardware decoding works (see black window above) and avoid 4K sources.
- **CDG files not working**: your mpv must include the CDG demuxer (all package-manager builds listed here do).`,
        links: [
          { label: 'mpv installation page', url: 'https://mpv.io/installation/' },
          { label: 'mpv manual', url: 'https://mpv.io/manual/stable/' },
        ],
      },
    ],
  },

  ytdlp: {
    title: 'YouTube Downloads (yt-dlp)',
    sections: [
      {
        heading: 'What is this?',
        content: `yt-dlp is a free, open-source downloader. SongMartyn uses it to search YouTube (when no YouTube API key is set) and to download songs so they play through mpv. Without it the YouTube tab is hidden from guests.

For YouTube to work reliably you need **three** tools on the SongMartyn computer:
- **yt-dlp** – must be recent (under ~90 days old) or every download fails with HTTP 403.
- **ffmpeg** – yt-dlp downloads video and audio separately (720p H.264 + M4A) and needs ffmpeg to merge them into one MP4.
- **A JavaScript runtime** – yt-dlp runs small scripts to solve YouTube's signature challenges. Deno is recommended and enabled by default; Node 22+ also works.

Install all three with the commands for your OS below, then verify.`,
      },
      {
        heading: 'Install: macOS',
        content: `**Recommended (Homebrew):**
\`brew install yt-dlp ffmpeg deno\`

Alternatives:
- MacPorts: \`sudo port install yt-dlp ffmpeg\` plus Deno via \`curl -fsSL https://deno.land/install.sh | sh\`
- Standalone yt-dlp: download \`yt-dlp_macos\` from the latest release, \`chmod a+rx\` it and put it in \`/usr/local/bin\`. You still need ffmpeg and deno.`,
        links: [
          { label: 'Homebrew', url: 'https://brew.sh' },
          { label: 'yt-dlp releases', url: 'https://github.com/yt-dlp/yt-dlp/releases/latest' },
        ],
      },
      {
        heading: 'Install: Debian / Ubuntu Linux',
        content: `Do **not** use \`apt install yt-dlp\` – Debian ships yt-dlp from 2023 (bookworm) / early 2025 (trixie), both far too old for YouTube.

**Recommended:**
1. \`sudo apt install ffmpeg pipx\`
2. \`pipx install "yt-dlp[default]"\` then \`pipx ensurepath\` (the \`[default]\` extra includes the yt-dlp-ejs challenge scripts)
3. \`curl -fsSL https://deno.land/install.sh | sh\` then open a new terminal.

Alternatives:
- Standalone yt-dlp binary (self-updating with \`yt-dlp -U\`): \`sudo curl -L https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp -o /usr/local/bin/yt-dlp && sudo chmod a+rx /usr/local/bin/yt-dlp\`
- Node instead of Deno: Debian/Ubuntu \`apt install nodejs\` gives Node 18 or 20, which yt-dlp does not support (needs 22+). Use NodeSource's Node 22 repo if you prefer Node, then add \`--js-runtimes node\` to your yt-dlp config file.`,
        links: [
          { label: 'pipx install guide', url: 'https://pipx.pypa.io/stable/how-to/install-pipx.html' },
          { label: 'Deno install', url: 'https://docs.deno.com/runtime/getting_started/installation/' },
          { label: 'NodeSource (Node 22 for Debian)', url: 'https://github.com/nodesource/distributions#installation-instructions' },
        ],
      },
      {
        heading: 'Install: Windows',
        content: `**Recommended (winget, built into Windows 10/11):**
\`winget install yt-dlp.yt-dlp Gyan.FFmpeg DenoLand.Deno\`

Alternatives:
- Scoop: \`scoop install yt-dlp ffmpeg deno\`
- Chocolatey: \`choco install yt-dlp ffmpeg deno\`
- Manual: download \`yt-dlp.exe\` from the latest release and an ffmpeg build from yt-dlp/FFmpeg-Builds; put \`yt-dlp.exe\`, \`ffmpeg.exe\`, \`ffprobe.exe\` and \`deno.exe\` in one folder that is on PATH.

Open a new terminal after installing so PATH changes take effect.`,
        links: [
          { label: 'yt-dlp releases', url: 'https://github.com/yt-dlp/yt-dlp/releases/latest' },
          { label: 'ffmpeg builds for yt-dlp', url: 'https://github.com/yt-dlp/FFmpeg-Builds/releases' },
          { label: 'Scoop', url: 'https://scoop.sh' },
        ],
      },
      {
        heading: 'Keep yt-dlp updated',
        content: `YouTube changes its site every few weeks. A yt-dlp build older than about 90 days typically fails every download with \`HTTP Error 403: Forbidden\`. The Diagnostics tab shows an amber warning when your copy looks stale.

Update with the same method you installed with:
- **Homebrew**: \`brew upgrade yt-dlp\`
- **pipx**: \`pipx upgrade yt-dlp\`
- **winget**: \`winget upgrade yt-dlp.yt-dlp\`
- **Scoop / Chocolatey**: \`scoop update yt-dlp\` / \`choco upgrade yt-dlp\`
- **MacPorts**: \`sudo port selfupdate && sudo port upgrade yt-dlp\`
- **Standalone binary only**: \`yt-dlp -U\` (the built-in updater does nothing for package-manager installs)

Make a habit of updating before each party.`,
        links: [
          { label: 'yt-dlp installation wiki', url: 'https://github.com/yt-dlp/yt-dlp/wiki/Installation' },
          { label: 'Latest release', url: 'https://github.com/yt-dlp/yt-dlp/releases/latest' },
        ],
      },
      {
        heading: 'Verify it works',
        content: `In a terminal:
1. \`yt-dlp --version\` – prints a date like \`2026.12.12\`; it should be within the last ~90 days.
2. \`ffmpeg -version\` – any recent version is fine.
3. \`deno --version\` – needs 2.3 or newer. (Using Node instead: \`node --version\` must be 22+.)

In SongMartyn: Settings > YouTube > **Install yt-dlp** / **How to update** opens a checker that shows the detected version, path and whether it is stale. The Diagnostics tab shows the same status; press **Refresh** after installing.`,
      },
      {
        heading: 'Not found even though installed?',
        content: `SongMartyn only sees programs on its own PATH. Apps launched from Finder, the Dock or a desktop shortcut do NOT inherit your shell PATH, so Homebrew (\`/opt/homebrew/bin\`, \`/usr/local/bin\`), MacPorts (\`/opt/local/bin\`), pipx (\`~/.local/bin\`) and Deno (\`~/.deno/bin\`) installs can be invisible.

Fixes, pick one:
- Start SongMartyn from a terminal so it inherits your PATH (simplest).
- Set \`YTDLP_PATH=\` in \`songmartyn.config\` to the full path of yt-dlp (e.g. \`/opt/homebrew/bin/yt-dlp\`) and restart. The config file is created on first launch in the folder you run SongMartyn from, next to the binary.
- yt-dlp also has to find ffmpeg and deno. If they are off PATH too, add \`--ffmpeg-location /opt/homebrew/bin\` and \`--js-runtimes deno:/opt/homebrew/bin/deno\` to yt-dlp's own config file (\`~/.config/yt-dlp/config\` on macOS/Linux, \`%APPDATA%\\yt-dlp\\config\` on Windows).`,
      },
      {
        heading: 'How downloads work',
        content: `1. Queueing a YouTube song starts the download immediately in the background.
2. Progress shows on the queue entry; the song plays when the download completes.
3. Files are cached in \`youtube-cache\` inside your data directory, so re-queuing the same video is instant. Delete files there to free disk space.`,
      },
      {
        heading: 'Troubleshooting',
        content: `- **HTTP Error 403 on every download**: yt-dlp is out of date. Update it (see above) and retry.
- **403 only on some videos, or "n challenge" / "signature" warnings**: no JavaScript runtime found. Install Deno (\`deno --version\` must work) and make sure it is on PATH.
- **"ffmpeg not found" / "requested merging of multiple formats" / stuck at "merging"**: install ffmpeg. yt-dlp needs the ffmpeg binary, not the Python package of the same name.
- **"EJS scripts not found" / "yt-dlp-ejs"**: your package manager shipped yt-dlp without its challenge scripts. With pipx reinstall as \`pipx install "yt-dlp[default]"\`; otherwise add \`--remote-components ejs:github\` to yt-dlp's config file.
- **"yt-dlp not installed" but it is**: see "Not found even though installed?" above.
- **Slow downloads**: depends on your internet connection; downloads start as soon as a song is queued, so queue ahead.`,
        links: [
          { label: 'yt-dlp JS runtime (EJS) wiki', url: 'https://github.com/yt-dlp/yt-dlp/wiki/EJS' },
          { label: 'yt-dlp dependencies', url: 'https://github.com/yt-dlp/yt-dlp#dependencies' },
          { label: 'ffmpeg downloads', url: 'https://ffmpeg.org/download.html' },
          { label: 'Deno install', url: 'https://docs.deno.com/runtime/getting_started/installation/' },
        ],
      },
    ],
  },

  playbackMode: {
    title: 'Playback Modes',
    sections: [
      {
        heading: 'Singer Mode',
        content: `In Singer mode, when it's someone's turn, a "Start Your Song!" button appears on their phone in the Queue screen. Pressing it starts the song immediately. If they don't press it, the countdown runs anyway and the song starts automatically when it reaches zero.

This is great for parties where singers want a moment to get ready before their song begins.`,
      },
      {
        heading: 'Admin Mode',
        content: `In Admin mode, only the admin can start songs. When a song finishes, the system waits on the holding screen until the admin presses Play.

This gives the admin full control over pacing — useful for organized events or when you want to make announcements between songs.`,
      },
      {
        heading: 'Autoplay Mode',
        content: `In Autoplay mode, songs play back-to-back automatically. When one song finishes, the next one starts after the countdown timer expires.

You can add an extra delay before the countdown begins using the Delay setting — this creates breathing room between songs.`,
      },
      {
        heading: 'Countdown Timer',
        content: `The countdown timer controls how many seconds the "starting soon" countdown lasts before a song begins. This applies to all modes.

- Singer mode: The singer can press Start during the countdown, or wait for it to expire
- Autoplay mode: The countdown runs automatically after any delay
- Admin mode: The countdown starts when the admin presses Play`,
      },
      {
        heading: 'Autoplay Delay',
        content: `Only available in Autoplay mode. This adds extra seconds of pause between songs BEFORE the countdown begins.

For example, with a 5s delay and 10s timer: song ends → 5 seconds of holding screen → 10 second countdown → next song plays.`,
      },
    ],
  },

  playbackPresets: {
    title: 'Playback Presets',
    sections: [
      {
        heading: 'What is this?',
        content: `The preset bar is a one-click way to set up how the night runs. Each preset sets the playback mode, countdown length, background music volume, singer name overlay and fair rotation together. If you change any one of those by hand the bar shows **Custom**.`,
      },
      {
        heading: 'Party',
        content: `Hands-off. Songs autoplay back-to-back with a short 5 second countdown, singer names are not announced on screen, background music sits at 40% between songs and fair rotation is off, so whoever queues first sings first.`,
      },
      {
        heading: 'KJ (Karaoke Jockey: host controls every start)',
        content: `Ceremony mode for a hosted show. Playback mode is set to Admin so the host presses Play for every song, the countdown is 15 seconds to give the singer time to walk up, singer names are shown on the TV at song start, background music is quieter at 30% and fair rotation is on so everyone gets a turn.`,
      },
      {
        heading: 'Custom',
        content: `Shown automatically when the live settings don't exactly match Party or KJ. Open **Options** to adjust each setting individually:

- **Playback mode and Countdown**: see the help button next to "Playback mode" for how Singer, Admin and Autoplay differ
- **BGM volume**: how loud background music plays on the holding screen (0 to 100%). Saved when you release the slider
- **Singer name overlay**: shows the singer's display name on the TV when their song starts
- **Fair rotation**: orders the queue round-robin across singers so one person can't queue ten songs in a row

Toggles and the volume slider save immediately. If a change fails you'll see a red notification under the header.`,
      },
    ],
  },

  playbackHealth: {
    title: 'Playback Health',
    sections: [
      {
        heading: 'What is this?',
        content: `A live view of the backend playback watchdog. Every 5 seconds the server checks a set of invariants (things that should always be true) and, if one fails, applies the smallest fix that should get the show moving again. This panel shows those checks, the recent automatic actions, and gives you manual recovery buttons for when the automatic fix isn't enough.

A green **Healthy** badge means every check passed on the last tick. **Issue detected** means at least one failed; the failing row is highlighted red and the watchdog is already trying to fix it.`,
      },
      {
        heading: 'The invariants',
        content: `
- **mpv process running**: the video player process is alive. If not, the watchdog restarts it and re-loads the current song (or the holding screen)
- **No playback stall**: a song is current and the player isn't idle, but nothing is actually playing and no countdown or YouTube download is in progress. The watchdog re-loads the current song
- **Countdown is progressing**: the "starting soon" countdown is ticking down. If the same number is seen for more than 15 seconds the watchdog cancels it and starts the song
- **BGM playing when it should**: background music is enabled, the player is on the holding screen, but nothing is playing. The watchdog starts BGM
- **Idle state matches queue**: the queue is empty but the player still thinks a song is active. The watchdog resets to the holding screen

The small grey text under each row is the raw diagnostic snapshot (for example \`current=true idle=false playing=false\`). It's there for troubleshooting and is safe to ignore when everything is green.`,
      },
      {
        heading: 'Manual recovery',
        content: `Use these in order, least drastic first:

1. **Retry current song**: re-loads the current song into mpv. Nothing is skipped and nobody loses their turn. Try this first if the screen is frozen or silent.
2. **Restart mpv**: kills and relaunches the video player, then shows the holding screen and starts background music. Whatever was playing stops; press Play to continue from the current queue position.
3. **Full reset (stop everything)**: cancels any countdown or pending download, skips the current song, stops mpv playback and returns to the holding screen with background music. Use this only when the player is wedged and the other two didn't help. The skipped singer will need to re-queue.

Each action logs an event in the "Recent watchdog events" list so you can see what the system did and when. Events tagged **soft** were gentle fixes, **hard** restarted mpv or cancelled a countdown, and **nuclear** reset the whole player.`,
      },
    ],
  },

  backgroundMusic: {
    title: 'Background Music',
    sections: [
      {
        heading: 'What is this?',
        content: `Background music (BGM) plays on the holding screen whenever the queue is empty or between songs, so the room is never silent. It streams from an internet radio (Icecast / SHOUTcast style) URL, so the server computer needs an internet connection for it to work.`,
      },
      {
        heading: 'Setting it up',
        content: `
1. Turn on **Enable Background Music**
2. Either paste a stream URL (usually ending in \`.mp3\`, \`.aac\` or \`/stream\`) or press **Find Streams** to pick from a list of popular free stations such as SomaFM and Radio Paradise
3. Set the **BGM Volume**. 30 to 40% is a good starting point so it sits under conversation
4. Press **Save BGM Settings**

The volume can also be changed quickly from the preset bar at the top of the admin page. The music note button in the player controls starts or stops BGM while the player is idle.`,
        links: [
          { label: 'SomaFM', url: 'https://somafm.com/' },
          { label: 'Radio Paradise', url: 'https://radioparadise.com/' },
        ],
      },
      {
        heading: 'Troubleshooting',
        content: `
- **No sound on the holding screen**: check the server has internet access and the stream URL plays in a normal browser or media player
- **"BGM playing when it should" is red in Diagnostics**: the watchdog could not start the stream; try a different station
- **Music keeps playing over a song**: BGM is stopped automatically when a countdown or song begins. If it isn't, use Restart mpv in the Diagnostics tab`,
      },
    ],
  },

  library: {
    title: 'Song Library Management',
    sections: [
      {
        heading: 'Adding Songs',
        content: `Point SongMartyn to folders containing your karaoke files. Supported formats include:
- Video: MP4, MKV, AVI, WebM
- Audio: MP3, FLAC, WAV, OGG

The scanner will extract metadata (title, artist) from filenames and ID3 tags.`,
      },
      {
        heading: 'Folder Structure',
        content: `For best results, organize your files like:
\`\`\`
/Karaoke/
  Artist - Song Title.mp4
  Another Artist - Another Song.mkv
\`\`\`

Or in artist folders:
\`\`\`
/Karaoke/
  Artist Name/
    Song Title.mp4
\`\`\``,
      },
      {
        heading: 'Rescanning',
        content: `Use "Rescan" when you've added new files to a folder. The scanner will:
- Find new files
- Update metadata for changed files
- Remove entries for deleted files`,
      },
    ],
  },
};

export type HelpTopic = keyof typeof HELP_CONTENT;

// Renders `inline code` and **bold** segments within a single line of help text.
function renderInline(text: string) {
  const parts = text.split(/(`[^`]+`|\*\*[^*]+\*\*)/g);
  return parts.map((part, idx) => {
    if (part.length > 2 && part.startsWith('`') && part.endsWith('`')) {
      return (
        <code key={idx} className="px-1.5 py-0.5 bg-matte-black rounded text-yellow-neon font-mono text-sm break-all">
          {part.slice(1, -1)}
        </code>
      );
    }
    if (part.length > 4 && part.startsWith('**') && part.endsWith('**')) {
      return (
        <span key={idx} className="text-white font-medium">
          {part.slice(2, -2)}
        </span>
      );
    }
    return <span key={idx}>{part}</span>;
  });
}

interface HelpModalProps {
  topic: HelpTopic;
  isOpen: boolean;
  onClose: () => void;
}

export function HelpModal({ topic, isOpen, onClose }: HelpModalProps) {
  const content = HELP_CONTENT[topic];

  if (!isOpen || !content) return null;

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
      <div className="absolute inset-0 bg-black/70" onClick={onClose} />
      <div className="relative bg-matte-gray rounded-2xl w-full max-w-2xl max-h-[85vh] overflow-hidden flex flex-col animate-slide-up">
        {/* Header */}
        <div className="flex items-center justify-between px-6 py-4 border-b border-white/10">
          <div className="flex items-center gap-3">
            <div className="p-2 bg-blue-500/20 rounded-lg">
              <svg className="w-5 h-5 text-blue-400" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M13 16h-1v-4h-1m1-4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z" />
              </svg>
            </div>
            <h2 className="text-xl font-bold text-white">{content.title}</h2>
          </div>
          <button
            onClick={onClose}
            className="p-2 text-gray-400 hover:text-white transition-colors rounded-lg hover:bg-white/5"
          >
            <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
            </svg>
          </button>
        </div>

        {/* Content */}
        <div className="flex-1 overflow-y-auto p-6 space-y-6">
          {content.sections.map((section, idx) => (
            <div key={idx}>
              <h3 className="text-lg font-semibold text-yellow-neon mb-3">{section.heading}</h3>
              <div className="text-gray-300 space-y-2 whitespace-pre-line leading-relaxed">
                {section.content.split('\n').map((line, lineIdx) => {
                  const trimmed = line.trim();
                  // Fenced code markers are not rendered
                  if (trimmed.startsWith('```')) {
                    return null;
                  }
                  // Bullet with a bold label: "- **Label**: text" (no dot, label stands in for it)
                  if (trimmed.startsWith('- **')) {
                    return (
                      <p key={lineIdx} className="pl-4">{renderInline(trimmed.substring(2))}</p>
                    );
                  }
                  // Plain bullet
                  if (trimmed.startsWith('- ')) {
                    return (
                      <p key={lineIdx} className="pl-4">
                        <span className="text-gray-500 mr-2">•</span>
                        {renderInline(trimmed.substring(2))}
                      </p>
                    );
                  }
                  // Numbered list
                  if (/^\d+\./.test(trimmed)) {
                    return (
                      <p key={lineIdx} className="pl-4">{renderInline(trimmed)}</p>
                    );
                  }
                  // Regular text
                  if (trimmed) {
                    return <p key={lineIdx}>{renderInline(line)}</p>;
                  }
                  return null;
                })}
              </div>

              {/* Links */}
              {'links' in section && section.links && section.links.length > 0 && (
                <div className="mt-3 flex flex-wrap gap-2">
                  {section.links.map((link, linkIdx) => (
                    <a
                      key={linkIdx}
                      href={link.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="inline-flex items-center gap-1.5 px-3 py-1.5 bg-blue-500/20 text-blue-400 rounded-lg text-sm font-medium hover:bg-blue-500/30 transition-colors"
                    >
                      <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M10 6H6a2 2 0 00-2 2v10a2 2 0 002 2h10a2 2 0 002-2v-4M14 4h6m0 0v6m0-6L10 14" />
                      </svg>
                      {link.label}
                    </a>
                  ))}
                </div>
              )}
            </div>
          ))}
        </div>

        {/* Footer */}
        <div className="px-6 py-4 border-t border-white/10 bg-matte-black/30">
          <button
            onClick={onClose}
            className="w-full py-3 bg-yellow-neon text-indigo-deep font-semibold rounded-xl hover:scale-[1.02] transition-transform"
          >
            Got it
          </button>
        </div>
      </div>
    </div>
  );
}

// Help button component for consistent styling
interface HelpButtonProps {
  onClick: () => void;
  className?: string;
}

export function HelpButton({ onClick, className = '' }: HelpButtonProps) {
  return (
    <button
      onClick={onClick}
      className={`p-1.5 text-gray-400 hover:text-blue-400 transition-colors rounded-lg hover:bg-blue-500/10 ${className}`}
      title="Learn more"
    >
      <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
        <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M8.228 9c.549-1.165 2.03-2 3.772-2 2.21 0 4 1.343 4 3 0 1.4-1.278 2.575-3.006 2.907-.542.104-.994.54-.994 1.093m0 3h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z" />
      </svg>
    </button>
  );
}

// Hook for managing help modal state
export function useHelpModal() {
  const [activeHelp, setActiveHelp] = useState<HelpTopic | null>(null);

  return {
    activeHelp,
    openHelp: (topic: HelpTopic) => setActiveHelp(topic),
    closeHelp: () => setActiveHelp(null),
    isOpen: activeHelp !== null,
  };
}
