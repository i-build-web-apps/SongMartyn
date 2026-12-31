package websocket

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"songmartyn/internal/device"
	"songmartyn/pkg/models"
)

// Keepalive / connection limits (standard gorilla chat-example pattern)
const (
	writeWait      = 10 * time.Second // max time to write a frame
	pongWait       = 60 * time.Second // read deadline; extended on each pong/message
	pingPeriod     = 30 * time.Second // must be < pongWait
	maxMessageSize = 64 << 10         // 64 KiB inbound frame limit
)

// Application close codes delivered via a close control frame so the client
// can tell *why* it was disconnected (an async "kicked" message is usually
// lost when the socket is closed right after it is queued).
const (
	CloseCodeKicked  = 4001
	CloseCodeBlocked = 4003
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true // Allow all origins for mobile access
	},
}

// MessageType represents WebSocket message types
type MessageType string

const (
	// Client -> Server
	MsgHandshake         MessageType = "handshake"           // Initial connection with MartynKey
	MsgSearch            MessageType = "search"              // Search for songs
	MsgQueueAdd          MessageType = "queue_add"           // Add song to queue
	MsgQueueRemove       MessageType = "queue_remove"        // Remove song from queue
	MsgQueueMove         MessageType = "queue_move"          // Move song in queue
	MsgQueueClear        MessageType = "queue_clear"         // Clear entire queue
	MsgPlay              MessageType = "play"                // Play/resume
	MsgPause             MessageType = "pause"               // Pause
	MsgSkip              MessageType = "skip"                // Skip current song
	MsgSeek              MessageType = "seek"                // Seek to position
	MsgVocalAssist       MessageType = "vocal_assist"        // Set vocal assist level
	MsgVolume            MessageType = "volume"              // Set volume
	MsgKeyChange         MessageType = "key_change"          // Set pitch shift in semitones
	MsgTempoChange       MessageType = "tempo_change"        // Set tempo/speed multiplier
	MsgSetDisplayName    MessageType = "set_display_name"    // Set custom display name
	MsgSetPlaybackConfig MessageType = "set_playback_config" // Set playback mode/timer/delay
	MsgSingerStart       MessageType = "singer_start"        // Singer starts their song
	MsgQueueShuffle      MessageType = "queue_shuffle"       // Shuffle queue
	MsgQueueRequeue      MessageType = "queue_requeue"       // Re-add song from history
	MsgSetAFK            MessageType = "set_afk"             // Set AFK status
	MsgAddFavorite       MessageType = "add_favorite"        // Add song to favorites
	MsgRemoveFavorite    MessageType = "remove_favorite"     // Remove song from favorites

	// Admin messages (Client -> Server)
	MsgAdminSetAdmin    MessageType = "admin_set_admin"     // Promote/demote user to admin
	MsgAdminKick        MessageType = "admin_kick"          // Kick a user
	MsgAdminBlock       MessageType = "admin_block"         // Block a user
	MsgAdminUnblock     MessageType = "admin_unblock"       // Unblock a user
	MsgAdminSetAFK      MessageType = "admin_set_afk"       // Set user's AFK status
	MsgAdminPlayNext    MessageType = "admin_play_next"     // Start next song with countdown
	MsgAdminStartNow    MessageType = "admin_start_now"     // Start next song immediately (skip countdown)
	MsgAdminStop        MessageType = "admin_stop"          // Stop playback and enter pending mode
	MsgAdminSetName     MessageType = "admin_set_name"      // Change user's display name
	MsgAdminSetNameLock MessageType = "admin_set_name_lock" // Lock/unlock user's name
	MsgAdminToggleBGM   MessageType = "admin_toggle_bgm"    // Toggle background music
	MsgAdminSetMessage  MessageType = "admin_set_message"   // Set holding screen message

	// Server -> Client
	MsgWelcome      MessageType = "welcome"       // Session restored/created
	MsgStateUpdate  MessageType = "state_update"  // Room state update
	MsgSearchResult MessageType = "search_result" // Search results
	MsgError        MessageType = "error"         // Error message
	MsgClientList   MessageType = "client_list"   // List of connected clients (admin)
	MsgKicked       MessageType = "kicked"        // You've been kicked
)

// Message represents a WebSocket message
type Message struct {
	Type    MessageType     `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// HandshakePayload is sent by client on connection
type HandshakePayload struct {
	MartynKey   string `json:"martyn_key,omitempty"` // Empty for new sessions
	DisplayName string `json:"display_name,omitempty"`
}

// WelcomePayload is sent to client after handshake
type WelcomePayload struct {
	Session   models.Session   `json:"session"`
	RoomState models.RoomState `json:"room_state"`
}

// Client represents a connected WebSocket client
type Client struct {
	hub       *Hub
	conn      *websocket.Conn
	send      chan []byte
	session   *models.Session
	ipAddress string
	userAgent string

	// Rate limiting: sliding window of message timestamps
	msgTimes   [30]int64 // circular buffer of unix-millis for last N messages
	msgTimesAt int       // next write index
}

// rateLimit returns true if the message should be dropped (client is sending too fast).
// Allows 30 messages per second per client.
func (c *Client) rateLimit() bool {
	now := time.Now().UnixMilli()
	oldest := c.msgTimes[c.msgTimesAt] // the slot we're about to overwrite
	c.msgTimes[c.msgTimesAt] = now
	c.msgTimesAt = (c.msgTimesAt + 1) % len(c.msgTimes)

	// If the oldest message in our window is less than 1 second ago, we've exceeded the limit
	return oldest != 0 && (now-oldest) < 1000
}

// ClientInfo contains client connection info for admin display.
// It carries the PublicID (never the MartynKey) so even admin clients cannot
// impersonate another user; the server resolves PublicIDs back to keys.
type ClientInfo struct {
	PublicID      string               `json:"public_id"`
	DisplayName   string               `json:"display_name"`
	DeviceName    string               `json:"device_name"`
	DeviceType    string               `json:"device_type"`    // mobile, tablet, desktop
	DeviceOS      string               `json:"device_os"`      // iOS, Android, Windows, macOS, Linux
	DeviceBrowser string               `json:"device_browser"` // Safari, Chrome, Firefox, etc.
	IPAddress     string               `json:"ip_address"`
	IsAdmin       bool                 `json:"is_admin"`
	IsOnline      bool                 `json:"is_online"`
	IsAFK         bool                 `json:"is_afk"`
	IsBlocked     bool                 `json:"is_blocked"`
	BlockReason   string               `json:"block_reason,omitempty"`
	AvatarConfig  *models.AvatarConfig `json:"avatar_config,omitempty"`
	NameLocked    bool                 `json:"name_locked"`
}

// Admin payloads below keep the wire name "martyn_key" for compatibility, but
// clients send the target's PublicID; main.go resolves it via sessions.ResolveKey.

// AdminSetAdminPayload is the payload for setting admin status
type AdminSetAdminPayload struct {
	MartynKey string `json:"martyn_key"`
	IsAdmin   bool   `json:"is_admin"`
}

// AdminKickPayload is the payload for kicking a user
type AdminKickPayload struct {
	MartynKey string `json:"martyn_key"`
	Reason    string `json:"reason,omitempty"`
}

// AdminBlockPayload is the payload for blocking a user
type AdminBlockPayload struct {
	MartynKey string `json:"martyn_key"`
	Duration  int    `json:"duration"` // Duration in minutes (0 = permanent)
	Reason    string `json:"reason,omitempty"`
}

// AdminUnblockPayload is the payload for unblocking a user
type AdminUnblockPayload struct {
	MartynKey string `json:"martyn_key"`
}

// AdminSetAFKPayload is the payload for setting a user's AFK status
type AdminSetAFKPayload struct {
	MartynKey string `json:"martyn_key"`
	IsAFK     bool   `json:"is_afk"`
}

// AdminSetNamePayload is the payload for changing a user's display name
type AdminSetNamePayload struct {
	MartynKey   string `json:"martyn_key"`
	DisplayName string `json:"display_name"`
}

// AdminSetNameLockPayload is the payload for locking/unlocking a user's name
type AdminSetNameLockPayload struct {
	MartynKey string `json:"martyn_key"`
	Locked    bool   `json:"locked"`
}

// SetDisplayNamePayload is the payload for setting display name and avatar
type SetDisplayNamePayload struct {
	DisplayName  string               `json:"display_name"`
	AvatarID     string               `json:"avatar_id,omitempty"`
	AvatarConfig *models.AvatarConfig `json:"avatar_config,omitempty"`
}

// QueueAddPayload is the payload for adding a song to the queue
type QueueAddPayload struct {
	SongID       string                  `json:"song_id"`
	VocalAssist  models.VocalAssistLevel `json:"vocal_assist"`
	Title        string                  `json:"title,omitempty"`
	Artist       string                  `json:"artist,omitempty"`
	Duration     int                     `json:"duration,omitempty"`
	ThumbnailURL string                  `json:"thumbnail_url,omitempty"`
}

// QueueMovePayload is the payload for moving a song in the queue
type QueueMovePayload struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// Hub manages all WebSocket connections (The Nest Hub)
type Hub struct {
	clients    map[*Client]bool
	broadcast  chan []byte
	register   chan *Client
	unregister chan *Client
	mu         sync.RWMutex

	// Callbacks for handling messages
	onHandshake         func(client *Client, payload HandshakePayload) (*models.Session, *models.RoomState)
	onSearch            func(client *Client, query string)
	onQueueAdd          func(client *Client, payload QueueAddPayload)
	onQueueRemove       func(client *Client, songID string)
	onQueueMove         func(client *Client, from int, to int)
	onQueueClear        func(client *Client)
	onPlay              func(client *Client)
	onPause             func(client *Client)
	onSkip              func(client *Client)
	onSeek              func(client *Client, position float64)
	onVocalAssist       func(client *Client, level models.VocalAssistLevel)
	onVolume            func(client *Client, volume float64)
	onKeyChange         func(client *Client, semitones int)
	onTempoChange       func(client *Client, speed float64)
	onSetDisplayName    func(client *Client, name string, avatarID string, avatarConfig *models.AvatarConfig)
	onSetPlaybackConfig func(client *Client, config models.PlaybackConfig)
	onSingerStart       func(client *Client)
	onQueueShuffle      func(client *Client)
	onQueueRequeue      func(client *Client, songID string, martynKey string)
	onSetAFK            func(client *Client, isAFK bool)
	onAddFavorite       func(client *Client, songID string)
	onRemoveFavorite    func(client *Client, songID string)
	onAdminSetAdmin     func(client *Client, martynKey string, isAdmin bool) error
	onAdminKick         func(client *Client, martynKey string, reason string) error
	onAdminBlock        func(client *Client, martynKey string, durationMinutes int, reason string) error
	onAdminUnblock      func(client *Client, martynKey string) error
	onAdminSetAFK       func(client *Client, martynKey string, isAFK bool) error
	onAdminPlayNext     func(client *Client) error
	onAdminStartNow     func(client *Client) error
	onAdminStop         func(client *Client) error
	onAdminSetName      func(client *Client, martynKey string, displayName string) error
	onAdminSetNameLock  func(client *Client, martynKey string, locked bool) error
	onAdminToggleBGM    func(client *Client) error
	onAdminSetMessage   func(client *Client, message string) error
	onClientActivity    func(client *Client)
	onClientDisconnect  func(client *Client)
}

// NewHub creates a new WebSocket hub
func NewHub() *Hub {
	return &Hub{
		clients:    make(map[*Client]bool),
		broadcast:  make(chan []byte, 256),
		register:   make(chan *Client),
		unregister: make(chan *Client),
	}
}

// Run starts the hub's main loop
func (h *Hub) Run() {
	for {
		select {
		case client := <-h.register:
			h.mu.Lock()
			h.clients[client] = true
			h.mu.Unlock()
			log.Printf("Client connected: %d total clients", len(h.clients))

		case client := <-h.unregister:
			h.mu.Lock()
			_, wasConnected := h.clients[client]
			if wasConnected {
				delete(h.clients, client)
				close(client.send)
			}
			clientCount := len(h.clients)
			h.mu.Unlock()

			// Call disconnect callback AFTER releasing lock to avoid deadlock
			if wasConnected && h.onClientDisconnect != nil {
				h.onClientDisconnect(client)
			}
			log.Printf("Client disconnected: %d total clients", clientCount)

		case message := <-h.broadcast:
			h.mu.RLock()
			var stale []*Client
			for client := range h.clients {
				select {
				case client.send <- message:
				default:
					stale = append(stale, client)
				}
			}
			h.mu.RUnlock()

			// Clean up stale clients under write lock
			if len(stale) > 0 {
				h.mu.Lock()
				for _, client := range stale {
					if _, ok := h.clients[client]; ok {
						close(client.send)
						delete(h.clients, client)
					}
				}
				h.mu.Unlock()
			}
		}
	}
}

// Broadcast sends a message to all connected clients
func (h *Hub) Broadcast(msgType MessageType, payload interface{}) error {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	msg := Message{
		Type:    msgType,
		Payload: payloadBytes,
	}

	msgBytes, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	h.broadcast <- msgBytes
	return nil
}

// BroadcastState sends the current room state to all clients
func (h *Hub) BroadcastState(state models.RoomState) error {
	return h.Broadcast(MsgStateUpdate, state)
}

// SendTo sends a message to a specific client
func (h *Hub) SendTo(client *Client, msgType MessageType, payload interface{}) error {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	msg := Message{
		Type:    msgType,
		Payload: payloadBytes,
	}

	msgBytes, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	select {
	case client.send <- msgBytes:
		return nil
	default:
		return nil // Channel full, drop message
	}
}

// ServeWS handles WebSocket upgrade requests
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	// Debug: Log incoming connection attempt
	ipAddress := getClientIP(r)
	userAgent := r.Header.Get("User-Agent")
	log.Printf("[WS DEBUG] Connection attempt from %s (Origin: %s, UA: %s)",
		ipAddress, r.Header.Get("Origin"), userAgent[:min(50, len(userAgent))])

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[WS ERROR] WebSocket upgrade failed for %s: %v", ipAddress, err)
		return
	}

	log.Printf("[WS DEBUG] WebSocket upgraded successfully for %s", ipAddress)

	client := &Client{
		hub:       h,
		conn:      conn,
		send:      make(chan []byte, 256),
		ipAddress: ipAddress,
		userAgent: userAgent,
	}

	h.register <- client

	go client.writePump()
	go client.readPump()
}

// min returns the smaller of two ints
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// getClientIP extracts the real client IP from a request
func getClientIP(r *http.Request) string {
	// Check X-Forwarded-For header (if behind proxy)
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if len(parts) > 0 {
			return strings.TrimSpace(parts[0])
		}
	}

	// Check X-Real-IP header
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return xri
	}

	// Fall back to RemoteAddr
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// SetHandlers sets the message handler callbacks
func (h *Hub) SetHandlers(handlers HubHandlers) {
	h.onHandshake = handlers.OnHandshake
	h.onSearch = handlers.OnSearch
	h.onQueueAdd = handlers.OnQueueAdd
	h.onQueueRemove = handlers.OnQueueRemove
	h.onQueueMove = handlers.OnQueueMove
	h.onQueueClear = handlers.OnQueueClear
	h.onPlay = handlers.OnPlay
	h.onPause = handlers.OnPause
	h.onSkip = handlers.OnSkip
	h.onSeek = handlers.OnSeek
	h.onVocalAssist = handlers.OnVocalAssist
	h.onVolume = handlers.OnVolume
	h.onKeyChange = handlers.OnKeyChange
	h.onTempoChange = handlers.OnTempoChange
	h.onSetDisplayName = handlers.OnSetDisplayName
	h.onSetPlaybackConfig = handlers.OnSetPlaybackConfig
	h.onSingerStart = handlers.OnSingerStart
	h.onQueueShuffle = handlers.OnQueueShuffle
	h.onQueueRequeue = handlers.OnQueueRequeue
	h.onSetAFK = handlers.OnSetAFK
	h.onAddFavorite = handlers.OnAddFavorite
	h.onRemoveFavorite = handlers.OnRemoveFavorite
	h.onAdminSetAdmin = handlers.OnAdminSetAdmin
	h.onAdminKick = handlers.OnAdminKick
	h.onAdminBlock = handlers.OnAdminBlock
	h.onAdminUnblock = handlers.OnAdminUnblock
	h.onAdminSetAFK = handlers.OnAdminSetAFK
	h.onAdminPlayNext = handlers.OnAdminPlayNext
	h.onAdminStartNow = handlers.OnAdminStartNow
	h.onAdminStop = handlers.OnAdminStop
	h.onAdminSetName = handlers.OnAdminSetName
	h.onAdminSetNameLock = handlers.OnAdminSetNameLock
	h.onAdminToggleBGM = handlers.OnAdminToggleBGM
	h.onAdminSetMessage = handlers.OnAdminSetMessage
	h.onClientActivity = handlers.OnClientActivity
	h.onClientDisconnect = handlers.OnClientDisconnect
}

// HubHandlers contains all handler callbacks
type HubHandlers struct {
	OnHandshake         func(client *Client, payload HandshakePayload) (*models.Session, *models.RoomState)
	OnSearch            func(client *Client, query string)
	OnQueueAdd          func(client *Client, payload QueueAddPayload)
	OnQueueRemove       func(client *Client, songID string)
	OnQueueMove         func(client *Client, from int, to int)
	OnQueueClear        func(client *Client)
	OnPlay              func(client *Client)
	OnPause             func(client *Client)
	OnSkip              func(client *Client)
	OnSeek              func(client *Client, position float64)
	OnVocalAssist       func(client *Client, level models.VocalAssistLevel)
	OnVolume            func(client *Client, volume float64)
	OnKeyChange         func(client *Client, semitones int)
	OnTempoChange       func(client *Client, speed float64)
	OnSetDisplayName    func(client *Client, name string, avatarID string, avatarConfig *models.AvatarConfig)
	OnSetPlaybackConfig func(client *Client, config models.PlaybackConfig)
	OnSingerStart       func(client *Client)
	OnQueueShuffle      func(client *Client)
	OnQueueRequeue      func(client *Client, songID string, martynKey string)
	OnSetAFK            func(client *Client, isAFK bool)
	OnAddFavorite       func(client *Client, songID string)
	OnRemoveFavorite    func(client *Client, songID string)
	OnAdminSetAdmin     func(client *Client, martynKey string, isAdmin bool) error
	OnAdminKick         func(client *Client, martynKey string, reason string) error
	OnAdminBlock        func(client *Client, martynKey string, durationMinutes int, reason string) error
	OnAdminUnblock      func(client *Client, martynKey string) error
	OnAdminSetAFK       func(client *Client, martynKey string, isAFK bool) error
	OnAdminPlayNext     func(client *Client) error
	OnAdminStartNow     func(client *Client) error
	OnAdminStop         func(client *Client) error
	OnAdminSetName      func(client *Client, martynKey string, displayName string) error
	OnAdminSetNameLock  func(client *Client, martynKey string, locked bool) error
	OnAdminToggleBGM    func(client *Client) error
	OnAdminSetMessage   func(client *Client, message string) error
	OnClientActivity    func(client *Client) // any inbound message from an authenticated client
	OnClientDisconnect  func(client *Client)
}

// readPump pumps messages from the WebSocket to the hub
func (c *Client) readPump() {
	clientID := c.ipAddress // Use IP for logging before session is established
	log.Printf("[WS DEBUG] readPump started for %s", clientID)

	defer func() {
		log.Printf("[WS DEBUG] readPump closing for %s (session: %v)", clientID, c.session != nil)
		c.hub.unregister <- c
		c.conn.Close()
	}()

	c.conn.SetReadLimit(maxMessageSize)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})

	for {
		messageType, data, err := c.conn.ReadMessage()
		if err != nil {
			// Log all close errors with details
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure) {
				log.Printf("[WS ERROR] Unexpected close for %s: %v", clientID, err)
			} else {
				log.Printf("[WS DEBUG] Connection closed for %s: %v", clientID, err)
			}
			break
		}

		log.Printf("[WS DEBUG] Received message type %d from %s (%d bytes)", messageType, clientID, len(data))
		c.conn.SetReadDeadline(time.Now().Add(pongWait))

		var msg Message
		if err := json.Unmarshal(data, &msg); err != nil {
			log.Printf("[WS ERROR] Invalid message format from %s: %v (data: %s)", clientID, err, string(data[:min(100, len(data))]))
			continue
		}

		// Rate limit: drop messages if the client is sending too fast
		if c.rateLimit() {
			log.Printf("[WS WARN] Rate limited message '%s' from %s", msg.Type, clientID)
			continue
		}

		log.Printf("[WS DEBUG] Processing message '%s' from %s", msg.Type, clientID)
		c.handleMessage(msg)
	}
}

// writePump pumps messages from the hub to the WebSocket
func (c *Client) writePump() {
	clientID := c.ipAddress
	log.Printf("[WS DEBUG] writePump started for %s", clientID)

	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		log.Printf("[WS DEBUG] writePump closing for %s", clientID)
		c.conn.Close()
	}()

	for {
		select {
		case message, ok := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				log.Printf("[WS DEBUG] Send channel closed for %s", clientID)
				c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			log.Printf("[WS DEBUG] Sending message to %s (%d bytes)", clientID, len(message))
			if err := c.conn.WriteMessage(websocket.TextMessage, message); err != nil {
				log.Printf("[WS ERROR] Write failed for %s: %v", clientID, err)
				return
			}
		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				log.Printf("[WS DEBUG] Ping failed for %s: %v", clientID, err)
				return
			}
		}
	}
}

// requireAdmin sends a "Not authorized" error and returns false unless the
// client has an admin session.
func (c *Client) requireAdmin() bool {
	if c.session == nil || !c.session.IsAdmin {
		c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
		return false
	}
	return true
}

// handleMessage processes incoming messages
func (c *Client) handleMessage(msg Message) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[WS ERROR] panic handling '%s' from %s: %v\n%s", msg.Type, c.ipAddress, r, debug.Stack())
		}
	}()

	// Everything except the handshake requires an authenticated session.
	if msg.Type != MsgHandshake {
		if c.session == nil {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authenticated"})
			return
		}
		if c.hub.onClientActivity != nil {
			c.hub.onClientActivity(c)
		}
	}

	switch msg.Type {
	case MsgHandshake:
		var payload HandshakePayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			log.Printf("Invalid handshake payload: %v", err)
			return
		}
		if c.hub.onHandshake != nil {
			session, roomState := c.hub.onHandshake(c, payload)
			if session != nil {
				c.session = session
				c.hub.SendTo(c, MsgWelcome, WelcomePayload{
					Session:   *session,
					RoomState: *roomState,
				})
			} else {
				// Session rejected (e.g., user is blocked) - close connection
				c.conn.Close()
				return
			}
		}

	case MsgSearch:
		var query string
		if err := json.Unmarshal(msg.Payload, &query); err != nil {
			return
		}
		if c.hub.onSearch != nil {
			c.hub.onSearch(c, query)
		}

	case MsgQueueAdd:
		var payload QueueAddPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onQueueAdd != nil {
			c.hub.onQueueAdd(c, payload)
		}

	case MsgQueueRemove:
		var songID string
		if err := json.Unmarshal(msg.Payload, &songID); err != nil {
			return
		}
		if c.hub.onQueueRemove != nil {
			c.hub.onQueueRemove(c, songID)
		}

	case MsgQueueMove:
		if !c.requireAdmin() {
			return
		}
		var payload QueueMovePayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onQueueMove != nil {
			c.hub.onQueueMove(c, payload.From, payload.To)
		}

	case MsgQueueClear:
		if !c.requireAdmin() {
			return
		}
		if c.hub.onQueueClear != nil {
			c.hub.onQueueClear(c)
		}

	case MsgPlay:
		if !c.requireAdmin() {
			return
		}
		if c.hub.onPlay != nil {
			c.hub.onPlay(c)
		}

	case MsgPause:
		if !c.requireAdmin() {
			return
		}
		if c.hub.onPause != nil {
			c.hub.onPause(c)
		}

	case MsgSkip:
		if !c.requireAdmin() {
			return
		}
		if c.hub.onSkip != nil {
			c.hub.onSkip(c)
		}

	case MsgSeek:
		if !c.requireAdmin() {
			return
		}
		var position float64
		if err := json.Unmarshal(msg.Payload, &position); err != nil {
			return
		}
		if c.hub.onSeek != nil {
			c.hub.onSeek(c, position)
		}

	case MsgVocalAssist:
		var level models.VocalAssistLevel
		if err := json.Unmarshal(msg.Payload, &level); err != nil {
			return
		}
		if c.hub.onVocalAssist != nil {
			c.hub.onVocalAssist(c, level)
		}

	case MsgVolume:
		if !c.requireAdmin() {
			return
		}
		var volume float64
		if err := json.Unmarshal(msg.Payload, &volume); err != nil {
			return
		}
		if c.hub.onVolume != nil {
			c.hub.onVolume(c, volume)
		}

	case MsgKeyChange:
		// Admin only - change pitch/key
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var semitones int
		if err := json.Unmarshal(msg.Payload, &semitones); err != nil {
			return
		}
		if c.hub.onKeyChange != nil {
			c.hub.onKeyChange(c, semitones)
		}

	case MsgTempoChange:
		// Admin only - change tempo/speed
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var speed float64
		if err := json.Unmarshal(msg.Payload, &speed); err != nil {
			return
		}
		if c.hub.onTempoChange != nil {
			c.hub.onTempoChange(c, speed)
		}

	case MsgSetDisplayName:
		var payload SetDisplayNamePayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onSetDisplayName != nil {
			c.hub.onSetDisplayName(c, payload.DisplayName, payload.AvatarID, payload.AvatarConfig)
		}

	case MsgSetPlaybackConfig:
		// Admin only - set playback mode/timer/delay
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var config models.PlaybackConfig
		if err := json.Unmarshal(msg.Payload, &config); err != nil {
			return
		}
		if c.hub.onSetPlaybackConfig != nil {
			c.hub.onSetPlaybackConfig(c, config)
		}

	case MsgSingerStart:
		// Any authenticated user (singer starts their own song)
		if c.session == nil {
			return
		}
		if c.hub.onSingerStart != nil {
			c.hub.onSingerStart(c)
		}

	case MsgQueueShuffle:
		// Admin only - shuffle queue
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		if c.hub.onQueueShuffle != nil {
			c.hub.onQueueShuffle(c)
		}

	case MsgQueueRequeue:
		// Admin only - re-add song from history with new user
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload struct {
			SongID    string `json:"song_id"`
			MartynKey string `json:"martyn_key"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onQueueRequeue != nil {
			c.hub.onQueueRequeue(c, payload.SongID, payload.MartynKey)
		}

	case MsgSetAFK:
		// User sets their AFK status
		if c.session == nil {
			return
		}
		var isAFK bool
		if err := json.Unmarshal(msg.Payload, &isAFK); err != nil {
			return
		}
		if c.hub.onSetAFK != nil {
			c.hub.onSetAFK(c, isAFK)
		}

	case MsgAddFavorite:
		// User adds a song to their favorites
		if c.session == nil {
			return
		}
		var songID string
		if err := json.Unmarshal(msg.Payload, &songID); err != nil {
			return
		}
		if c.hub.onAddFavorite != nil {
			c.hub.onAddFavorite(c, songID)
		}

	case MsgRemoveFavorite:
		// User removes a song from their favorites
		if c.session == nil {
			return
		}
		var songID string
		if err := json.Unmarshal(msg.Payload, &songID); err != nil {
			return
		}
		if c.hub.onRemoveFavorite != nil {
			c.hub.onRemoveFavorite(c, songID)
		}

	case MsgAdminSetAdmin:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload AdminSetAdminPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onAdminSetAdmin != nil {
			if err := c.hub.onAdminSetAdmin(c, payload.MartynKey, payload.IsAdmin); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminKick:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload AdminKickPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onAdminKick != nil {
			if err := c.hub.onAdminKick(c, payload.MartynKey, payload.Reason); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminBlock:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload AdminBlockPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onAdminBlock != nil {
			if err := c.hub.onAdminBlock(c, payload.MartynKey, payload.Duration, payload.Reason); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminUnblock:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload AdminUnblockPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onAdminUnblock != nil {
			if err := c.hub.onAdminUnblock(c, payload.MartynKey); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminSetAFK:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload AdminSetAFKPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if c.hub.onAdminSetAFK != nil {
			if err := c.hub.onAdminSetAFK(c, payload.MartynKey, payload.IsAFK); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminPlayNext:
		log.Printf("[DEBUG] MsgAdminPlayNext received from %s", c.conn.RemoteAddr())
		// Check if client is admin
		if c.session == nil {
			log.Printf("[DEBUG] MsgAdminPlayNext REJECTED: session is nil")
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized - no session"})
			return
		}
		if !c.session.IsAdmin {
			log.Printf("[DEBUG] MsgAdminPlayNext REJECTED: user %s is not admin (IsAdmin=%v)", c.session.DisplayName, c.session.IsAdmin)
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized - not admin"})
			return
		}
		log.Printf("[DEBUG] MsgAdminPlayNext AUTHORIZED for admin %s", c.session.DisplayName)
		if c.hub.onAdminPlayNext != nil {
			log.Printf("[DEBUG] Calling onAdminPlayNext handler")
			if err := c.hub.onAdminPlayNext(c); err != nil {
				log.Printf("[DEBUG] onAdminPlayNext returned error: %v", err)
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			} else {
				log.Printf("[DEBUG] onAdminPlayNext completed successfully")
			}
		} else {
			log.Printf("[DEBUG] onAdminPlayNext handler is nil!")
		}

	case MsgAdminStartNow:
		log.Printf("[DEBUG] MsgAdminStartNow received from %s", c.conn.RemoteAddr())
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		log.Printf("[DEBUG] MsgAdminStartNow AUTHORIZED for admin %s", c.session.DisplayName)
		if c.hub.onAdminStartNow != nil {
			if err := c.hub.onAdminStartNow(c); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminStop:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		if c.hub.onAdminStop != nil {
			if err := c.hub.onAdminStop(c); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminSetName:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload AdminSetNamePayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if payload.MartynKey == "" || payload.DisplayName == "" {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Missing martyn_key or display_name"})
			return
		}
		if c.hub.onAdminSetName != nil {
			if err := c.hub.onAdminSetName(c, payload.MartynKey, payload.DisplayName); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminSetNameLock:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Not authorized"})
			return
		}
		var payload AdminSetNameLockPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			return
		}
		if payload.MartynKey == "" {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Missing martyn_key"})
			return
		}
		if c.hub.onAdminSetNameLock != nil {
			if err := c.hub.onAdminSetNameLock(c, payload.MartynKey, payload.Locked); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminToggleBGM:
		log.Printf("[DEBUG] MsgAdminToggleBGM received from %s", c.conn.RemoteAddr())
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			log.Printf("[DEBUG] MsgAdminToggleBGM REJECTED - not admin")
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Admin access required"})
			return
		}
		log.Printf("[DEBUG] MsgAdminToggleBGM AUTHORIZED for admin %s", c.session.DisplayName)
		if c.hub.onAdminToggleBGM != nil {
			if err := c.hub.onAdminToggleBGM(c); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}

	case MsgAdminSetMessage:
		// Check if client is admin
		if c.session == nil || !c.session.IsAdmin {
			c.hub.SendTo(c, MsgError, map[string]string{"message": "Admin access required"})
			return
		}
		var message string
		if err := json.Unmarshal(msg.Payload, &message); err != nil {
			return
		}
		if c.hub.onAdminSetMessage != nil {
			if err := c.hub.onAdminSetMessage(c, message); err != nil {
				c.hub.SendTo(c, MsgError, map[string]string{"message": err.Error()})
			}
		}
	}
}

// GetSession returns the client's session
func (c *Client) GetSession() *models.Session {
	return c.session
}

// GetIPAddress returns the client's IP address
func (c *Client) GetIPAddress() string {
	return c.ipAddress
}

// GetUserAgent returns the client's User-Agent string
func (c *Client) GetUserAgent() string {
	return c.userAgent
}

// GetConnectedClients returns info about all connected clients (deduplicated by MartynKey)
func (h *Hub) GetConnectedClients() []ClientInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()

	// Deduplicate by MartynKey - same user may have multiple connections
	seen := make(map[string]bool)
	clients := make([]ClientInfo, 0, len(h.clients))
	for client := range h.clients {
		if client.session != nil && !seen[client.session.MartynKey] {
			seen[client.session.MartynKey] = true
			// Parse device info from user agent
			deviceInfo := device.ParseUserAgent(client.userAgent)
			clients = append(clients, ClientInfo{
				PublicID:      client.session.PublicID,
				DisplayName:   client.session.DisplayName,
				DeviceName:    client.session.DeviceName,
				DeviceType:    deviceInfo.Type,
				DeviceOS:      deviceInfo.OS,
				DeviceBrowser: deviceInfo.Browser,
				IPAddress:     client.ipAddress,
				IsAdmin:       client.session.IsAdmin,
				IsOnline:      true,
				IsAFK:         client.session.IsAFK,
				AvatarConfig:  client.session.AvatarConfig,
				NameLocked:    client.session.NameLocked,
			})
		}
	}
	return clients
}

// FindClientByMartynKey finds a connected client by their MartynKey
func (h *Hub) FindClientByMartynKey(martynKey string) *Client {
	h.mu.RLock()
	defer h.mu.RUnlock()

	for client := range h.clients {
		if client.session != nil && client.session.MartynKey == martynKey {
			return client
		}
	}
	return nil
}

// KickClient disconnects a client and sends them a kicked message
func (h *Hub) KickClient(client *Client, reason string) {
	if client == nil {
		return
	}

	// Send kicked message (best effort — may not flush before close)
	h.SendTo(client, MsgKicked, map[string]string{"reason": reason})

	// Deliver the reason reliably via a close frame, then close
	client.CloseWithCode(CloseCodeKicked, reason)
}

// CloseWithCode writes a close control frame with the given application code
// and reason, then closes the connection. The frame is written synchronously so
// the client actually receives it. WriteControl is safe to call concurrently
// with writePump's writes (gorilla/websocket docs).
func (c *Client) CloseWithCode(code int, reason string) {
	if len(reason) > 120 { // close reason payload is limited to 123 bytes
		reason = reason[:120]
	}
	if err := c.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second)); err != nil {
		log.Printf("[WS DEBUG] close frame write failed for %s: %v", c.ipAddress, err)
	}
	c.conn.Close()
}

// DisconnectAll disconnects all clients with a reason
func (h *Hub) DisconnectAll(reason string) {
	h.mu.RLock()
	clients := make([]*Client, 0, len(h.clients))
	for client := range h.clients {
		clients = append(clients, client)
	}
	h.mu.RUnlock()

	for _, client := range clients {
		h.SendTo(client, MsgKicked, map[string]string{"reason": reason})
		client.conn.Close()
	}
}

// BroadcastToAdmins sends a message only to admin clients
func (h *Hub) BroadcastToAdmins(msgType MessageType, payload interface{}) error {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	msg := Message{
		Type:    msgType,
		Payload: payloadBytes,
	}

	msgBytes, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	for client := range h.clients {
		if client.session != nil && client.session.IsAdmin {
			select {
			case client.send <- msgBytes:
			default:
				// Channel full, skip
			}
		}
	}
	return nil
}
