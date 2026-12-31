import { useState, useEffect, type ReactNode } from 'react';
import { useAdminStore } from '../stores/adminStore';

interface MPVStatus {
  installed: boolean;
  version?: string;
  path?: string;
  error?: string;
  platform: string;
  install_command: string;
  install_method: string;
  download_url: string;
  alternative_note?: string;
}

interface MPVSetupModalProps {
  isOpen: boolean;
  onClose: () => void;
}

// Platform display names
const PLATFORM_NAMES: Record<string, string> = {
  darwin: 'macOS',
  linux: 'Linux',
  windows: 'Windows',
};

const MPV_INSTALL_URL = 'https://mpv.io/installation/';
const MPV_MANUAL_URL = 'https://mpv.io/manual/stable/';
const SHINCHIRO_URL = 'https://github.com/shinchiro/mpv-winbuild-cmake/releases';
const STOLENDATA_URL = 'https://laboratory.stolendata.net/~djinn/mpv_osx/';

interface CommandGroup {
  label: string;
  commands: string[];
  note?: string;
}

// Recommended install per OS. First entry is the recommended route and
// overrides the backend-supplied command; the rest are alternatives.
const INSTALL_COMMANDS: Record<string, CommandGroup[]> = {
  darwin: [
    { label: 'Homebrew (recommended)', commands: ['brew install mpv'], note: 'No Homebrew yet? Install it from brew.sh first.' },
    { label: 'MacPorts', commands: ['sudo port install mpv'] },
    {
      label: 'Pre-built mpv.app (stolendata)',
      commands: ['Set Video Player Path to /Applications/mpv.app/Contents/MacOS/mpv'],
    },
  ],
  linux: [
    { label: 'apt (recommended on Debian/Ubuntu)', commands: ['sudo apt install mpv'], note: 'The distro package is fine for mpv; unlike yt-dlp it does not go stale.' },
    { label: 'Fedora / Arch', commands: ['sudo dnf install mpv', 'sudo pacman -S mpv'] },
  ],
  windows: [
    { label: 'winget (recommended, built into Windows 10/11)', commands: ['winget install shinchiro.mpv'] },
    { label: 'Scoop', commands: ['scoop bucket add extras', 'scoop install mpv'] },
    { label: 'Chocolatey', commands: ['choco install mpv'] },
    {
      label: 'Manual',
      commands: ['Download mpv-x86_64-*.7z from shinchiro\'s releases, extract to C:\\mpv, add that folder to PATH (or set Video Player Path to C:\\mpv\\mpv.exe)'],
    },
  ],
};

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

export function MPVSetupModal({ isOpen, onClose }: MPVSetupModalProps) {
  const token = useAdminStore((state) => state.token);
  const [status, setStatus] = useState<MPVStatus | null>(null);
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

      const response = await fetch('/api/admin/mpv-check', { headers });
      if (!response.ok) {
        throw new Error('Failed to check MPV status');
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
            <div className={`p-2 rounded-lg ${status?.installed ? 'bg-green-500/20' : 'bg-orange-500/20'}`}>
              {status?.installed ? (
                <svg className="w-5 h-5 text-green-400" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M5 13l4 4L19 7" />
                </svg>
              ) : (
                <svg className="w-5 h-5 text-orange-400" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-3L13.732 4c-.77-1.333-2.694-1.333-3.464 0L3.34 16c-.77 1.333.192 3 1.732 3z" />
                </svg>
              )}
            </div>
            <h2 className="text-xl font-bold text-white">MPV Video Player Setup</h2>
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
              <div className={`rounded-xl p-4 ${status.installed ? 'bg-green-500/10 border border-green-500/30' : 'bg-orange-500/10 border border-orange-500/30'}`}>
                <div className="flex items-start gap-3">
                  {status.installed ? (
                    <>
                      <svg className="w-6 h-6 text-green-400 flex-shrink-0 mt-0.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                        <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" />
                      </svg>
                      <div>
                        <h3 className="text-green-400 font-semibold">MPV is installed</h3>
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
                        <h3 className="text-orange-400 font-semibold">MPV is not installed</h3>
                        <p className="text-gray-300 text-sm mt-1">
                          SongMartyn requires mpv to play karaoke videos. Follow the instructions below to install it.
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
                  <ExternalLink href={MPV_INSTALL_URL}>Official mpv installation page</ExternalLink>
                  {status.platform === 'windows' && <ExternalLink href={SHINCHIRO_URL}>shinchiro Windows builds</ExternalLink>}
                  {status.platform === 'darwin' && <ExternalLink href={STOLENDATA_URL}>mpv.app builds</ExternalLink>}
                </div>
              </div>

              {/* Verify */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-2">Verify it works</h3>
                <p className="text-gray-300 text-sm leading-relaxed mb-3">
                  Open a new terminal and run:
                </p>
                <div className="bg-matte-black rounded-xl p-3">
                  <code className="text-yellow-neon font-mono text-sm block">mpv --version</code>
                  <p className="text-gray-500 text-xs mt-1">expect: first line "mpv 0.3x.x" or newer</p>
                </div>
                <p className="text-gray-400 text-xs mt-3 leading-relaxed">
                  Then press <span className="text-gray-300">Check Again</span> below. A green banner with the version
                  and path means SongMartyn can launch it; the Diagnostics tab shows the same status after Refresh.
                </p>
              </div>

              {/* Not found even though installed */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-2">Installed but "not found"?</h3>
                <p className="text-gray-300 text-sm leading-relaxed">
                  SongMartyn only sees programs on its own PATH. Apps launched from Finder, the Dock or a desktop
                  shortcut do not inherit your shell PATH, so Homebrew (<span className="font-mono">/opt/homebrew/bin</span>),
                  MacPorts (<span className="font-mono">/opt/local/bin</span>) and Scoop installs can be invisible. Fixes, pick one:
                </p>
                <ul className="text-gray-300 text-sm leading-relaxed mt-2 space-y-1 list-disc pl-5">
                  <li>Start SongMartyn from a terminal so it inherits your PATH.</li>
                  <li>
                    Set <span className="text-gray-100">Video Player Path</span> in Settings to the full path of the
                    binary, e.g. <span className="font-mono">/opt/homebrew/bin/mpv</span>,{' '}
                    <span className="font-mono">/opt/local/bin/mpv</span> or{' '}
                    <span className="font-mono">C:\mpv\mpv.exe</span>, then Save.
                  </li>
                  <li>
                    Or edit <code className="font-mono text-yellow-neon">VIDEO_PLAYER=</code> in{' '}
                    <code className="font-mono text-yellow-neon">songmartyn.config</code> (created on first launch in
                    the folder you run SongMartyn from, next to the binary) and restart. The admin field and the
                    config key are the same setting.
                  </li>
                </ul>
              </div>

              {/* Troubleshooting */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-2">Troubleshooting</h3>
                <ul className="text-gray-300 text-sm leading-relaxed space-y-1 list-disc pl-5">
                  <li>
                    <span className="text-gray-100">Black window, audio plays:</span> usually hardware decoding.
                    Test with <span className="font-mono">mpv --hwdec=no yourfile.mp4</span>; if that works, update
                    your graphics drivers (Windows: use a current shinchiro build).
                  </li>
                  <li>
                    <span className="text-gray-100">No audio:</span> SongMartyn starts mpv with{' '}
                    <span className="font-mono">--ao=coreaudio</span> (macOS), <span className="font-mono">--ao=wasapi</span>{' '}
                    (Windows) or <span className="font-mono">--ao=pipewire,pulse,alsa</span> (Linux). Make the TV/HDMI
                    the system default output device and restart playback.
                  </li>
                  <li>
                    <span className="text-gray-100">Wrong screen:</span> choose the display in Settings &gt; Display.
                  </li>
                </ul>
                <div className="mt-3">
                  <ExternalLink href={MPV_MANUAL_URL}>mpv manual</ExternalLink>
                </div>
              </div>

              {/* What is mpv? */}
              <div className="border-t border-white/10 pt-4">
                <h3 className="text-lg font-semibold text-yellow-neon mb-3">What is mpv?</h3>
                <p className="text-gray-300 text-sm leading-relaxed">
                  mpv is a free, open-source media player that SongMartyn uses to display karaoke videos.
                  It's fast, lightweight, and supports virtually all video formats. mpv is developed by
                  volunteers and is completely free to use.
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
            {status?.installed ? 'Done' : 'Close'}
          </button>
        </div>
      </div>
    </div>
  );
}
