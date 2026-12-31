import { create } from 'zustand';
import type {
  Session,
  PublicSession,
  RoomState,
  PlayerState,
  QueueState,
  CountdownState,
  PlaybackConfig,
  Song,
  VocalAssistLevel,
} from '../types';

export type NotificationType = 'success' | 'info' | 'warning' | 'error';

export interface Notification {
  id: string;
  type: NotificationType;
  message: string;
  timestamp: number;
}

interface RoomStore {
  // Connection state
  isConnected: boolean;
  isConnecting: boolean;
  isBlocked: boolean;
  blockReason: string;
  isKicked: boolean;
  kickedReason: string | null;

  // Session (The Martyn Handshake)
  session: Session | null;

  // Player state
  player: PlayerState;

  // Queue state
  queue: QueueState;

  // Countdown state (inter-song)
  countdown: CountdownState;

  // Playback config
  playback: PlaybackConfig;

  // Other connected sessions
  sessions: PublicSession[];

  // Notifications
  notifications: Notification[];

  // Actions
  setConnected: (connected: boolean) => void;
  setConnecting: (connecting: boolean) => void;
  setBlocked: (blocked: boolean, reason?: string) => void;
  setKicked: (kicked: boolean, reason?: string | null) => void;
  setSession: (session: Session) => void;
  updateState: (state: RoomState) => void;
  updatePlayer: (player: Partial<PlayerState>) => void;
  updateQueue: (queue: QueueState) => void;
  setVocalAssist: (level: VocalAssistLevel) => void;
  addNotification: (type: NotificationType, message: string) => void;
  removeNotification: (id: string) => void;
  clearNotifications: () => void;
}

const initialPlayerState: PlayerState = {
  current_song: null,
  position: 0,
  duration: 0,
  is_playing: false,
  volume: 100,
  vocal_assist: 'OFF',
  bgm_active: false,
  bgm_enabled: false,
  idle: true,
};

const initialQueueState: QueueState = {
  songs: [],
  position: 0,
};

const initialCountdownState: CountdownState = {
  active: false,
  seconds_remaining: 0,
  next_song_id: '',
  next_singer_key: '',
};

const initialPlaybackConfig: PlaybackConfig = {
  mode: 'admin',
  countdown_timer: 10,
  autoplay_delay: 0,
};

export const useRoomStore = create<RoomStore>((set) => ({
  // Initial state
  isConnected: false,
  isConnecting: false,
  isBlocked: false,
  blockReason: '',
  isKicked: false,
  kickedReason: null,
  session: null,
  player: initialPlayerState,
  queue: initialQueueState,
  countdown: initialCountdownState,
  playback: initialPlaybackConfig,
  sessions: [],
  notifications: [],

  // Actions
  setConnected: (connected) => set({ isConnected: connected }),

  setConnecting: (connecting) => set({ isConnecting: connecting }),

  setBlocked: (blocked, reason = '') => set({ isBlocked: blocked, blockReason: reason }),

  setKicked: (kicked, reason = null) => set({ isKicked: kicked, kickedReason: kicked ? reason : null }),

  setSession: (session) => set({ session }),

  updateState: (state) =>
    set((currentState) => {
      const sessions = state.sessions ?? [];
      const queue = state.queue ?? currentState.queue;
      if (queue.songs == null) {
        queue.songs = [];
      }

      // Sync the user's session with server state (e.g., when admin sets AFK,
      // renames/locks the name, changes avatar, or favorites change)
      let updatedSession = currentState.session;
      if (currentState.session) {
        const serverSession = sessions.find(
          (s) => s.public_id === currentState.session?.public_id
        );
        if (serverSession) {
          updatedSession = {
            ...currentState.session,
            is_afk: serverSession.is_afk,
            is_admin: serverSession.is_admin,
            display_name: serverSession.display_name || currentState.session.display_name,
            name_locked: serverSession.name_locked,
            avatar_config: serverSession.avatar_config ?? currentState.session.avatar_config,
            favorites: serverSession.favorites ?? currentState.session.favorites,
          };
        }
      }

      return {
        player: state.player,
        queue,
        countdown: state.countdown || initialCountdownState,
        playback: state.playback || initialPlaybackConfig,
        sessions,
        session: updatedSession,
      };
    }),

  updatePlayer: (player) =>
    set((state) => ({
      player: { ...state.player, ...player },
    })),

  updateQueue: (queue) => set({ queue }),

  setVocalAssist: (level) =>
    set((state) => ({
      player: { ...state.player, vocal_assist: level },
      session: state.session
        ? { ...state.session, vocal_assist: level }
        : null,
    })),

  addNotification: (type, message) =>
    set((state) => ({
      notifications: [
        ...state.notifications,
        {
          id: `${Date.now()}-${Math.random().toString(36).substr(2, 9)}`,
          type,
          message,
          timestamp: Date.now(),
        },
      ].slice(-5), // Keep only the last 5 notifications
    })),

  removeNotification: (id) =>
    set((state) => ({
      notifications: state.notifications.filter((n) => n.id !== id),
    })),

  clearNotifications: () => set({ notifications: [] }),
}));

// Selectors
export const selectCurrentSong = (state: RoomStore): Song | null =>
  state.player.current_song;

export const selectIsPlaying = (state: RoomStore): boolean =>
  state.player.is_playing;

export const selectIdle = (state: RoomStore): boolean =>
  state.player.idle;

export const selectBgmActive = (state: RoomStore): boolean =>
  state.player.bgm_active;

export const selectBgmEnabled = (state: RoomStore): boolean =>
  state.player.bgm_enabled;

export const selectVocalAssist = (state: RoomStore): VocalAssistLevel =>
  state.player.vocal_assist;

export const selectQueue = (state: RoomStore): Song[] => state.queue.songs;

export const selectQueuePosition = (state: RoomStore): number =>
  state.queue.position;

export const selectPlaybackConfig = (state: RoomStore): PlaybackConfig =>
  state.playback;

export const selectCountdown = (state: RoomStore): CountdownState =>
  state.countdown;

export const selectSession = (state: RoomStore): Session | null =>
  state.session;

export const selectActiveSessions = (state: RoomStore): PublicSession[] =>
  state.sessions;

export const selectNotifications = (state: RoomStore): Notification[] =>
  state.notifications;

// Stable empty array to prevent infinite re-renders in selectors
const EMPTY_FAVORITES: string[] = [];

export const selectFavorites = (state: RoomStore): string[] =>
  state.session?.favorites ?? EMPTY_FAVORITES;
