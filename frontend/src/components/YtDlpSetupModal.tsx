import { useState, useEffect, type ReactNode } from 'react';
import { useAdminStore } from '../stores/adminStore';

interface YtDlpStatus {
  installed: boolean;
  version?: string;
  path?: string;
  error?: string;
  platform: string;
  install_command: string;
  install_method: string;
  download_url: string;
  alternative_note?: string;
  stale?: boolean;   // installed but older than ~90 days
  warning?: string;  // why it's considered stale
}

const RELEASES_URL = 'https://github.com/yt-dlp/yt-dlp/releases/latest';
const INSTALL_WIKI_URL = 'https://github.com/yt-dlp/yt-dlp/wiki/Installation';
const EJS_WIKI_URL = 'https://github.com/yt-dlp/yt-dlp/wiki/EJS';
const FFMPEG_URL = 'https://ffmpeg.org/download.html';
const DENO_URL = 'https://docs.deno.com/runtime/getting_started/installation/';

interface CommandGroup {
  label: string;
  commands: string[];
  note?: string;
}

// Recommended install per OS. These override the backend-supplied command where
// we know better (e.g. Debian's apt yt-dlp is years out of date). First entry is
// the recommended route; the rest are alternatives.
const INSTALL_COMMANDS: Record<string, CommandGroup[]> = {
  darwin: [
    { label: 'Homebrew (recommended)', commands: ['brew install yt-dlp ffmpeg deno'] },
    {
      label: 'MacPorts',
      commands: ['sudo port install yt-dlp ffmpeg', 'curl -fsSL https://deno.land/install.sh | sh'],
    },
    {
      label: 'Standalone binary',
      commands: ['curl -L https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_macos -o /usr/local/bin/yt-dlp && chmod a+rx /usr/local/bin/yt-dlp'],
      note: 'You still need ffmpeg and deno (see below).',
    },
  ],
  linux: [
    {
      label: 'pipx (recommended on Debian/Ubuntu)',
      commands: ['sudo apt install ffmpeg pipx', 'pipx install "yt-dlp[default]" && pipx ensurepath'],
      note: 'Do not use "apt install yt-dlp": Debian/Ubuntu ship versions from 2023-2025 that fail with HTTP 403. The [default] extra includes the yt-dlp-ejs challenge scripts.',
    },
    {
      label: 'Standalone binary (self-updates with yt-dlp -U)',
      commands: ['sudo curl -L https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp -o /usr/local/bin/yt-dlp && sudo chmod a+rx /usr/local/bin/yt-dlp'],
    },
    { label: 'Fedora / Arch', commands: ['sudo dnf install yt-dlp ffmpeg', 'sudo pacman -S yt-dlp ffmpeg'] },
  ],
  windows: [
    { label: 'winget (recommended, built into Windows 10/11)', commands: ['winget install yt-dlp.yt-dlp Gyan.FFmpeg DenoLand.Deno'] },
    { label: 'Scoop', commands: ['scoop install yt-dlp ffmpeg deno'] },
    { label: 'Chocolatey', commands: ['choco install yt-dlp ffmpeg deno'] },
    {
      label: 'Manual',
      commands: ['Download yt-dlp.exe from the latest release; put it with ffmpeg.exe, ffprobe.exe and deno.exe in one folder on PATH'],
    },
  ],
};

// ffmpeg (merges video+audio) and a JavaScript runtime (solves YouTube's
// signature challenges) are required by current yt-dlp. Deno is the runtime
// yt-dlp recommends and enables by default; Node 22+ also works.
const DEPENDENCY_COMMANDS: Record<string, CommandGroup[]> = {
  darwin: [
    { label: 'ffmpeg + Deno via Homebrew', commands: ['brew install ffmpeg deno'] },
  ],
  linux: [
    { label: 'ffmpeg via apt', commands: ['sudo apt install ffmpeg'] },
    {
      label: 'Deno (recommended runtime)',
      commands: ['curl -fsSL https://deno.land/install.sh | sh'],
      note: 'Open a new terminal afterwards. "apt install nodejs" gives Node 18/20 which yt-dlp does not support (needs 22+); if you prefer Node, use the NodeSource Node 22 repo and add "--js-runtimes node" to your yt-dlp config.',
    },
  ],
  windows: [
    { label: 'ffmpeg + Deno via winget', commands: ['winget install Gyan.FFmpeg DenoLand.Deno'] },
    { label: 'Scoop / Chocolatey', commands: ['scoop install ffmpeg deno', 'choco install ffmpeg deno'] },
  ],
};

const DEFAULT_DEPENDENCY_COMMANDS: CommandGroup[] = [
  { label: 'ffmpeg', commands: ['Install the ffmpeg binary from ffmpeg.org (not the Python package)'] },
  { label: 'Deno', commands: ['curl -fsSL https://deno.land/install.sh | sh'] },
];

const VERIFY_COMMANDS: { cmd: string; expect: string }[] = [
  { cmd: 'yt-dlp --version', expect: 'a date like 2026.12.12, within the last ~90 days' },
  { cmd: 'ffmpeg -version', expect: 'any recent version' },
  { cmd: 'deno --version', expect: '2.3 or newer (or node --version: 22 or newer)' },
];

// Update commands per install method. Users often have a different method than
// the one we'd suggest for a fresh install, so list them all.
const UPDATE_COMMANDS: Record<string, CommandGroup[]> = {
  darwin: [
    { label: 'Homebrew', commands: ['brew upgrade yt-dlp'] },
    { label: 'MacPorts', commands: ['sudo port selfupdate && sudo port upgrade yt-dlp'] },
    { label: 'pipx', commands: ['pipx upgrade yt-dlp'] },
    { label: 'Standalone binary only', commands: ['yt-dlp -U'], note: 'The built-in updater does nothing for package-manager installs.' },
  ],
  linux: [
    {
      label: 'pipx (recommended)',
      commands: ['pipx upgrade yt-dlp'],
      note: 'Debian/Ubuntu apt packages lag far behind upstream: prefer pipx or the GitHub release binary.',
    },
    { label: 'Standalone binary only', commands: ['yt-dlp -U'], note: 'The built-in updater does nothing for package-manager installs.' },
    { label: 'Fedora / Arch', commands: ['sudo dnf upgrade yt-dlp', 'sudo pacman -Syu yt-dlp'] },
  ],
  windows: [
    { label: 'winget', commands: ['winget upgrade yt-dlp.yt-dlp'] },
    { label: 'Scoop / Chocolatey', commands: ['scoop update yt-dlp', 'choco upgrade yt-dlp'] },
    { label: 'Standalone yt-dlp.exe only', commands: ['yt-dlp -U'], note: 'The built-in updater does nothing for package-manager installs.' },
  ],
};

const DEFAULT_UPDATE_COMMANDS: CommandGroup[] = [
  { label: 'pipx', commands: ['pipx upgrade yt-dlp'] },
  { label: 'Standalone binary only', commands: ['yt-dlp -U'] },
];

function CommandList({ groups }: { groups: CommandGroup[] }) {
  return (
    <div className="space-y-2">
      {groups.map((m) => (
        <div key={m.label} className="bg-matte-black rounded-xl p-3">
          <span className="text-gray-400 text-xs">{m.label}</span>
          {m.commands.map((c) => (
            <code key={c} className="text-yellow-neon font-mono text-sm block mt-1 break-all">{c}</code>
          ))}
          {m.note && <p className="text-gray-500 text-xs mt-2">{m.note}</p>}
        </div>
      ))}
    </div>
  );
}

function ExternalLink({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className="inline-flex items-center gap-1.5 text-blue-400 text-sm hover:underline"
    >
      {children}
      <svg className="w-3.5 h-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
        <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M10 6H6a2 2 0 00-2 2v10a2 2 0 002 2h10a2 2 0 002-2v-4M14 4h6m0 0v6m0-6L10 14" />
      </svg>
    </a>
  );
}

interface YtDlpSetupModalProps {
  isOpen: boolean;
  onClose: () => void;
}

const PLATFORM_NAMES: Record<string, string> = {
  darwin: 'macOS',
  linux: 'Linux',
  windows: 'Windows',
};

export function YtDlpSetupModal({ isOpen, onClose }: YtDlpSetupModalProps) {
  const token = useAdminStore((state) => state.token);
  const [status, setStatus] = useState<YtDlpStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);

  const fetchStatus = async () => {
    setLoading(true);
    setError(null);
    try {
      const headers: Record<string, string> = {
        'Content-Type': 'application/json',
      };
      if (token) {
        headers['Authorization'] = `Bearer ${token}`;
      }

      const response = await fetch('/api/admin/ytdlp-check', { headers });
      if (!response.ok) {
        throw new Error('Failed to check yt-dlp status');
      }
      const data = await response.json();
      setStatus(data);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'An error occurred');
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (isOpen) {
      fetchStatus();
    }
  }, [isOpen]);

  // Prefer our curated per-OS recommendation; fall back to what the backend sent.
  const recommended = status ? INSTALL_COMMANDS[status.platform]?.[0] : undefined;
  const installMethod = recommended ? recommended.label : status?.install_method ?? '';
  const installCommand = recommended ? recommended.commands.join('\n') : status?.install_command ?? '';
  const alternatives = status ? (INSTALL_COMMANDS[status.platform] ?? []).slice(1) : [];

  const copyCommand = async () => {
    if (installCommand) {
      await navigator.clipboard.writeText(installCommand);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    }
  };

  if (!isOpen) return null;

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
      <div className="absolute inset-0 bg-black/70" onClick={onClose} />
      <div className="relative bg-matte-gray rounded-2xl w-full max-w-lg max-h-[85vh] overflow-hidden flex flex-col animate-slide-up">
        {/* Header */}
        <div className="flex items-center justify-between px-6 py-4 border-b border-white/10">
          <div className="flex items-center gap-3">
            <div className={`p-2 rounded-lg ${status?.installed ? (status.stale ? 'bg-amber-400/20' : 'bg-green-500/20') : 'bg-orange-500/20'}`}>
              {status?.installed ? (
                <svg className={`w-5 h-5 ${status.stale ? 'text-amber-300' : 'text-green-400'}`} fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M5 13l4 4L19 7" />
                </svg>
              ) : (
                <svg className="w-5 h-5 text-orange-400" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-3L13.732 4c-.77-1.333-2.694-1.333-3.464 0L3.34 16c-.77 1.333.192 3 1.732 3z" />
                </svg>
              )}
            </div>
            <h2 className="text-xl font-bold text-white">yt-dlp Setup</h2>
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
          {loading ? (
            <div className="flex items-center justify-center py-8">
              <div className="animate-spin rounded-full h-8 w-8 border-2 border-yellow-neon border-t-transparent"></div>
            </div>
          ) : error ? (
            <div className="bg-red-500/20 rounded-xl p-4 text-red-400">
              {error}
            </div>
          ) : status ? (
            <>
              {/* Status Banner */}
              <div className={`rounded-xl p-4 ${
                !status.installed ? 'bg-orange-500/10 border border-orange-500/30'
                  : status.stale ? 'bg-amber-400/10 border border-amber-400/30'
                    : 'bg-green-500/10 border border-green-500/30'
              }`}>
                <div className="flex items-start gap-3">
                  {status.installed && status.stale ? (
                    <>
                      <svg className="w-6 h-6 text-amber-300 flex-shrink-0 mt-0.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-3L13.732 4c-.77-1.333-2.694-1.333-3.464 0L3.34 16c-.77 1.333.192 3 1.732 3z" />
                      </svg>
                      <div>
                        <h3 className="text-amber-300 font-semibold">yt-dlp is installed but out of date</h3>
                        <p className="text-gray-300 text-sm mt-1">
                          {status.warning || 'This build is more than ~90 days old. YouTube changes frequently and old yt-dlp versions usually fail with HTTP 403. See "Keep yt-dlp updated" below.'}
                        </p>
                        <p className="text-gray-400 text-xs mt-2">{status.version}</p>
                        <p className="text-gray-500 text-xs mt-1 font-mono">{status.path}</p>
                      </div>
                    </>
                  ) : status.installed ? (
                    <>
                      <svg className="w-6 h-6 text-green-400 flex-shrink-0 mt-0.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" />
                      </svg>
                      <div>
                        <h3 className="text-green-400 font-semibold">yt-dlp is installed</h3>
                        <p className="text-gray-300 text-sm mt-1">{status.version}</p>
                        <p className="text-gray-500 text-xs mt-1 font-mono">{status.path}</p>
                      </div>
                    </>
                  ) : (
                    <>
                      <svg className="w-6 h-6 text-orange-400 flex-shrink-0 mt-0.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-3L13.732 4c-.77-1.333-2.694-1.333-3.464 0L3.34 16c-.77 1.333.192 3 1.732 3z" />
                      </svg>
                      <div>
                        <h3 className="text-orange-400 font-semibold">yt-dlp is not installed</h3>
                        <p className="text-gray-300 text-sm mt-1">
                          yt-dlp is required to download and play YouTube songs. Follow the instructions below to install it.
                        </p>
                      </div>
                    </>
                  )}
                </div>
              </div>

              {/* Platform Info */}
              <div>
                <h3 className="text-lg font-semibold text-yellow-neon mb-3">
                  Installation for {PLATFORM_NAMES[status.platform] || status.platform}
                </h3>

                {/* Install Command */}
                <div className="bg-matte-black rounded-xl p-4">
                  <div className="flex items-center justify-between mb-2">
                    <span className="text-gray-400 text-sm">
                      Install via {installMethod}
                    </span>
                    <button
                      onClick={copyCommand}
                      className="text-xs px-2 py-1 rounded bg-white/5 text-gray-400 hover:text-white hover:bg-white/10 transition-colors flex items-center gap-1"
                    >
                      {copied ? (
                        <>
                          <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                            <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M5 13l4 4L19 7" />
                          </svg>
                          Copied!
                        </>
                      ) : (
                        <>
                          <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                            <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M8 16H6a2 2 0 01-2-2V6a2 2 0 012-2h8a2 2 0 012 2v2m-6 12h8a2 2 0 002-2v-8a2 2 0 00-2-2h-8a2 2 0 00-2 2v8a2 2 0 002 2z" />
                          </svg>
                          Copy
                        </>
                      )}
                    </button>
                  </div>
                  <code className="text-yellow-neon font-mono text-sm block whitespace-pre-line break-all">
                    {installCommand}
                  </code>
                  {recommended?.note && (
                    <p className="text-gray-500 text-xs mt-2">{recommended.note}</p>
                  )}
                </div>

                {/* Alternatives */}
                {alternatives.length > 0 && (
                  <div className="mt-3">
                    <p className="text-gray-400 text-xs mb-2">Alternatives</p>
                    <CommandList groups={alternatives} />
                  </div>
                )}

                {/* Alternative Note from backend (only when we have no curated list) */}
                {!recommended && status.alternative_note && (
                  <p className="text-gray-400 text-sm mt-3">
                    {status.alternative_note}
                  </p>
                )}

                <div className="flex flex-wrap gap-x-4 gap-y-1 mt-3">
                  <ExternalLink href={INSTALL_WIKI_URL}>yt-dlp installation wiki</ExternalLink>
                  <ExternalLink href={RELEASES_URL}>Latest release</ExternalLink>
                </div>
              </div>

              {/* Dependencies: ffmpeg + JS runtime */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-2">Also needed: ffmpeg + a JavaScript runtime</h3>
                <p className="text-gray-300 text-sm leading-relaxed mb-3">
                  yt-dlp downloads video and audio separately and needs <span className="font-mono">ffmpeg</span> to
                  merge them into one MP4. It also runs small scripts to solve YouTube's signature challenges, which
                  needs a JavaScript runtime: <span className="font-mono">deno</span> (recommended, used automatically)
                  or Node 22+. Without them some or all downloads fail with HTTP 403 or a merging error.
                  The recommended install command above already includes both; otherwise:
                </p>
                <CommandList groups={DEPENDENCY_COMMANDS[status.platform] || DEFAULT_DEPENDENCY_COMMANDS} />
                <div className="flex flex-wrap gap-x-4 gap-y-1 mt-3">
                  <ExternalLink href={EJS_WIKI_URL}>Why yt-dlp needs a JS runtime</ExternalLink>
                  <ExternalLink href={FFMPEG_URL}>ffmpeg downloads</ExternalLink>
                  <ExternalLink href={DENO_URL}>Deno install</ExternalLink>
                </div>
              </div>

              {/* Verify */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-2">Verify it works</h3>
                <p className="text-gray-300 text-sm leading-relaxed mb-3">
                  Open a new terminal and run each command:
                </p>
                <div className="bg-matte-black rounded-xl p-3 space-y-2">
                  {VERIFY_COMMANDS.map((v) => (
                    <div key={v.cmd}>
                      <code className="text-yellow-neon font-mono text-sm block">{v.cmd}</code>
                      <p className="text-gray-500 text-xs">expect: {v.expect}</p>
                    </div>
                  ))}
                </div>
                <p className="text-gray-400 text-xs mt-3 leading-relaxed">
                  Then press <span className="text-gray-300">Check Again</span> below. A green banner with a recent
                  version means SongMartyn can run yt-dlp; the Diagnostics tab shows the same status after Refresh.
                </p>
              </div>

              {/* Keep yt-dlp updated */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-2">Keep yt-dlp updated</h3>
                <p className="text-gray-300 text-sm leading-relaxed mb-3">
                  YouTube changes its site frequently. A yt-dlp build older than about 90 days typically stops
                  working and downloads fail with <span className="font-mono">HTTP Error 403</span>. Update it
                  using whichever method you installed with:
                </p>
                <div className="space-y-2">
                  {(UPDATE_COMMANDS[status.platform] || DEFAULT_UPDATE_COMMANDS).map((m) => (
                    <div key={m.label} className="bg-matte-black rounded-xl p-3">
                      <span className="text-gray-400 text-xs">{m.label}</span>
                      {m.commands.map((c) => (
                        <code key={c} className="text-yellow-neon font-mono text-sm block mt-1">{c}</code>
                      ))}
                      {m.note && <p className="text-gray-500 text-xs mt-2">{m.note}</p>}
                    </div>
                  ))}
                </div>
              </div>

              {/* Not found even though installed */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-2">Installed but "not found"?</h3>
                <p className="text-gray-300 text-sm leading-relaxed">
                  SongMartyn only sees programs on its own PATH. Apps launched from Finder, the Dock or a desktop
                  shortcut do not inherit your shell PATH, so Homebrew (<span className="font-mono">/opt/homebrew/bin</span>),
                  MacPorts (<span className="font-mono">/opt/local/bin</span>), pipx (<span className="font-mono">~/.local/bin</span>)
                  and Deno (<span className="font-mono">~/.deno/bin</span>) installs can be invisible. Fixes, pick one:
                </p>
                <ul className="text-gray-300 text-sm leading-relaxed mt-2 space-y-1 list-disc pl-5">
                  <li>Start SongMartyn from a terminal so it inherits your PATH.</li>
                  <li>
                    Set <code className="font-mono text-yellow-neon">YTDLP_PATH=</code> in{' '}
                    <code className="font-mono text-yellow-neon">songmartyn.config</code> to the full path of yt-dlp
                    (e.g. <span className="font-mono">/opt/homebrew/bin/yt-dlp</span>) and restart. The config file is
                    created on first launch in the folder you run SongMartyn from, next to the binary.
                  </li>
                  <li>
                    If ffmpeg or deno are off PATH too, add{' '}
                    <span className="font-mono">--ffmpeg-location /opt/homebrew/bin</span> and{' '}
                    <span className="font-mono">--js-runtimes deno:/opt/homebrew/bin/deno</span> to yt-dlp's own
                    config file (<span className="font-mono">~/.config/yt-dlp/config</span>, or{' '}
                    <span className="font-mono">%APPDATA%\yt-dlp\config</span> on Windows).
                  </li>
                </ul>
              </div>

              {/* What is yt-dlp? */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-3">What is yt-dlp?</h3>
                <p className="text-gray-300 text-sm leading-relaxed">
                  yt-dlp is a free, open-source tool that downloads videos from YouTube. SongMartyn uses it
                  to search YouTube (when no YouTube API key is set) and to download results so they can be
                  played through mpv. Without yt-dlp, the YouTube tab is hidden from guests. Current yt-dlp
                  relies on ffmpeg and a JavaScript runtime (deno), so treat the three as a set and keep yt-dlp
                  updated before each party.
                </p>
              </div>
            </>
          ) : null}
        </div>

        {/* Footer */}
        <div className="px-6 py-4 border-t border-white/10 bg-matte-black/30 flex gap-3">
          <button
            onClick={fetchStatus}
            disabled={loading}
            className="flex-1 py-3 bg-matte-black text-white font-semibold rounded-xl hover:bg-white/10 transition-colors flex items-center justify-center gap-2 disabled:opacity-50"
          >
            <svg className={`w-4 h-4 ${loading ? 'animate-spin' : ''}`} fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15" />
            </svg>
            Check Again
          </button>
          <button
            onClick={onClose}
            className="flex-1 py-3 bg-yellow-neon text-indigo-deep font-semibold rounded-xl hover:scale-[1.02] transition-transform"
          >
            {status?.installed && !status.stale ? 'Done' : 'Close'}
          </button>
        </div>
      </div>
    </div>
  );
}
