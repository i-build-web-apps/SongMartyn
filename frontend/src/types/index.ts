// Vocal Assist Levels (The Chortle)
export type VocalAssistLevel = 'OFF' | 'LOW' | 'MED' | 'HIGH';

export const VOCAL_GAIN_MAP: Record<VocalAssistLevel, number> = {
  OFF: 0,
  LOW: 15,
  MED: 45,
  HIGH: 80,
};

export const VOCAL_LABELS: Record<VocalAssistLevel, string> = {
  OFF: 'Off',
  LOW: 'Pitch',
  MED: 'Melody',
  HIGH: 'Full',
};

// Song in queue
export interface Song {
  id: string;
  title: string;
  artist: string;
  duration: number;
  thumbnail_url: string;
  video_url: string;
  vocal_path?: string;
  instr_path?: string;
  vocal_assist: VocalAssistLevel;
  key_change: number;      // Semitones (-12 to +12)
  tempo_change: number;    // Speed multiplier (0.5 to 2.0, 1.0 = normal)
  added_by: string;
  added_at: string;
  download_status?: 'pending' | 'downloading' | 'ready' | 'failed';
  download_progress?: number;
  // Finer-grained yt-dlp state (optional — older servers only send status/progress)
  download_phase?: DownloadPhase;
  download_eta?: number;     // Seconds remaining, when yt-dlp reports one
  download_error?: string;   // Last yt-dlp error line when phase/status is failed
}

export type DownloadPhase = 'queued' | 'video' | 'audio' | 'merging' | 'ready' | 'failed';

// Clamp download_progress to a safe 0-100 integer (never NaN)
export function downloadPercent(song: Pick<Song, 'download_progress'>): number {
  const n = Number(song.download_progress);
  return Number.isFinite(n) ? Math.round(Math.max(0, Math.min(100, n))) : 0;
}

function formatEta(seconds?: number): string {
  const n = Number(seconds);
  if (!Number.isFinite(n) || n <= 0) return '';
  const s = Math.round(n);
  return s < 60 ? `${s}s left` : `${Math.floor(s / 60)}m ${s % 60}s left`;
}

// Human-readable download state, phase-aware with graceful fallback to status.
export function describeDownload(
  song: Pick<Song, 'download_status' | 'download_progress' | 'download_phase' | 'download_eta' | 'download_error'>
): string {
  const { download_phase: phase, download_status: status } = song;
  if (phase === 'failed' || status === 'failed') {
    const err = (song.download_error || '').trim();
    return err ? `Download failed: ${err} — skipping` : 'Download failed — skipping';
  }
  if (phase === 'ready' || status === 'ready') return 'Ready';
  if (phase === 'merging') return 'Merging…';
  if (phase === 'audio') return 'Downloading audio…';
  const eta = formatEta(song.download_eta);
  const pct = `${downloadPercent(song)}%${eta ? ` · ${eta}` : ''}`;
  if (phase === 'video') return `Downloading video ${pct}`;
  if (phase === 'queued' || status === 'pending') return 'Queued for download';
  if (status === 'downloading') return `Downloading ${pct}`;
  return '';
}

// Avatar custom colors (optional overrides)
export interface AvatarColors {
  env?: string;   // Background color
  clo?: string;   // Clothes primary color
  head?: string;  // Skin color
  mouth?: string; // Mouth color
  eyes?: string;  // Eyes primary color
  top?: string;   // Hair/top color
}

// Avatar configuration
export interface AvatarConfig {
  env: number;
  clo: number;
  head: number;
  mouth: number;
  eyes: number;
  top: number;
  colors?: AvatarColors; // Optional custom colors
}

// Session (The Martyn Handshake) - only ever received for *our own* session
// via `welcome.session`. `martyn_key` is the secret credential; `public_id`
// is the broadcast-safe identifier used everywhere else.
export interface Session {
  martyn_key: string;
  public_id: string;
  display_name: string;
  avatar_id?: string;
  avatar_config?: AvatarConfig;
  vocal_assist: VocalAssistLevel;
  search_history: string[];
  favorites: string[];  // Array of favorite song IDs
  current_song_id?: string;
  connected_at: string;
  last_seen_at: string;
  // Admin panel fields
  ip_address: string;
  device_name: string;
  user_agent: string;
  is_admin: boolean;
  is_online: boolean;
  is_afk: boolean;
  name_locked: boolean;
}

// Broadcast-safe projection of another user's session (room_state.sessions[]).
// Never contains martyn_key.
export interface PublicSession {
  public_id: string;
  display_name: string;
  avatar_id?: string;
  avatar_config?: AvatarConfig;
  favorites: string[];
  is_admin: boolean;
  is_online: boolean;
  is_afk: boolean;
  name_locked: boolean;
}

// Client info for admin display (identified by public_id; server resolves it)
export interface ClientInfo {
  public_id: string;
  display_name: string;
  device_name: string;
  device_type: string;    // mobile, tablet, desktop
  device_os: string;      // iOS, Android, Windows, macOS, Linux
  device_browser: string; // Safari, Chrome, Firefox, etc.
  ip_address: string;
  is_admin: boolean;
  is_online: boolean;
  is_afk: boolean;
  is_blocked: boolean;
  block_reason?: string;
  avatar_config?: AvatarConfig;
  name_locked: boolean;
}

// Player state
export interface PlayerState {
  current_song: Song | null;
  position: number;
  duration: number;
  is_playing: boolean;
  volume: number;
  vocal_assist: VocalAssistLevel;
  bgm_active: boolean;
  bgm_enabled: boolean;
  idle: boolean;  // Showing holding screen (not playing a song)
}

// BGM (Background Music) settings
export type BGMSourceType = 'youtube' | 'icecast';

export interface BGMSettings {
  enabled: boolean;
  source_type: BGMSourceType;
  url: string;
  volume: number;
}

// Icecast stream for BGM
export interface IcecastStream {
  name: string;
  url: string;
  genre: string;
  description: string;
  bitrate: number;
  format: string;
}

// Playback mode
export type PlaybackMode = 'singer' | 'admin' | 'autoplay';

export interface PlaybackConfig {
  mode: PlaybackMode;
  countdown_timer: number;
  autoplay_delay: number;
}

// Queue state
export interface QueueState {
  songs: Song[];
  position: number;
}

// Countdown state (inter-song countdown)
export interface CountdownState {
  active: boolean;
  seconds_remaining: number;
  next_song_id: string;
  next_singer_key: string; // public_id of next singer
}

// Room state (full sync)
export interface RoomState {
  player: PlayerState;
  queue: QueueState;
  sessions: PublicSession[];
  countdown: CountdownState;
  playback: PlaybackConfig;
}

// WebSocket message types
export type MessageType =
  | 'handshake'
  | 'search'
  | 'queue_add'
  | 'queue_remove'
  | 'queue_move'
  | 'queue_clear'
  | 'queue_shuffle'
  | 'queue_requeue'
  | 'set_afk'
  | 'play'
  | 'pause'
  | 'skip'
  | 'seek'
  | 'vocal_assist'
  | 'volume'
  | 'key_change'
  | 'tempo_change'
  | 'add_favorite'
  | 'remove_favorite'
  | 'set_display_name'
  | 'set_playback_config'
  | 'singer_start'
  | 'admin_set_admin'
  | 'admin_kick'
  | 'admin_block'
  | 'admin_unblock'
  | 'admin_set_afk'
  | 'admin_play_next'
  | 'admin_start_now'
  | 'admin_stop'
  | 'admin_set_name'
  | 'admin_set_name_lock'
  | 'admin_toggle_bgm'
  | 'admin_set_message'
  | 'welcome'
  | 'state_update'
  | 'search_result'
  | 'error'
  | 'client_list'
  | 'kicked';

export interface WebSocketMessage<T = unknown> {
  type: MessageType;
  payload: T;
}

export interface WelcomePayload {
  session: Session;
  room_state: RoomState;
}

export interface SearchResult {
  id: string;
  title: string;
  artist: string;
  duration: number;
  thumbnail_url: string;
}

// Admin API types
export interface AdminAuthResponse {
  success: boolean;
  token?: string;
  error?: string;
  is_local: boolean;
}

// Admin payloads: `martyn_key` is the wire name, but the value is the target's public_id
export interface AdminSetAdminPayload {
  martyn_key: string;
  is_admin: boolean;
}

export interface AdminKickPayload {
  martyn_key: string;
  reason?: string;
}

export interface AdminBlockPayload {
  martyn_key: string;
  duration: number; // Duration in minutes (0 = permanent)
  reason?: string;
}

// Library types
export interface LibraryLocation {
  id: number;
  path: string;
  name: string;
  song_count: number;
  added_at: string;
  last_scan: string;
}

export interface LibrarySong {
  id: string;
  title: string;
  artist: string;
  album?: string;
  duration: number;
  file_path: string;
  thumbnail_url?: string;
  vocal_path?: string;
  instr_path?: string;
  library_id: number;
  times_sung: number;
  last_sung_at?: string;
  last_sung_by?: string;
  added_at: string;
}

export interface LibraryStats {
  total_songs: number;
  total_plays: number;
}

export interface SongHistory {
  id: number;
  song_id: string;
  martyn_key: string;
  sung_at: string;
  song_title: string;
  song_artist: string;
}
