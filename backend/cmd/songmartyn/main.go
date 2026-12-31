package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/grandcat/zeroconf"

	"songmartyn/internal/admin"
	"songmartyn/internal/avatar"
	"songmartyn/internal/device"
	"songmartyn/internal/holdingscreen"
	"songmartyn/internal/library"
	"songmartyn/internal/mpv"
	"songmartyn/internal/queue"
	"songmartyn/internal/session"
	"songmartyn/internal/websocket"
	"songmartyn/internal/ytdl"
	"songmartyn/pkg/models"
)

// Build info — set by goreleaser ldflags
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// Re-export library.SearchLog for use in handlers
type SearchLog = library.SearchLog

// Config holds application configuration
type Config struct {
	Port          string // HTTPS port
	HTTPPort      string // HTTP port (for redirect to HTTPS)
	DataDir       string
	StaticDir     string
	DevMode       bool
	AdminPIN      string
	CertFile      string
	KeyFile       string
	YouTubeAPIKey string
	YtDlpPath     string // Explicit yt-dlp binary path (empty = search PATH)
	VideoPlayer   string
	LaunchBrowser bool // Auto-launch admin page on startup

	// Display settings
	TargetDisplay  string // Name of display to use for video player
	AutoFullscreen bool   // Automatically fullscreen the player on startup
	VideoQuality   string // Video quality mode: "" (off), "enhanced", "softened"

	// Feature toggles
	PitchControlEnabled    bool
	TempoControlEnabled    bool
	FairRotationEnabled    bool
	ScrollingTickerEnabled bool
	SingerNameOverlay      bool

	// mDNS settings
	MDNSHostname string // Hostname to advertise via mDNS (e.g., "songmartyn" becomes "songmartyn.local")
}

// DiagnosticsInfo represents system diagnostics
type DiagnosticsInfo struct {
	PortChecks      []PortCheck   `json:"port_checks"`
	Displays        []DisplayInfo `json:"displays"`
	FirewallEnabled bool          `json:"firewall_enabled"`
	FirewallStatus  string        `json:"firewall_status"`
	YtDlpInstalled  bool          `json:"ytdlp_installed"`
	YtDlpVersion    string        `json:"ytdlp_version"`
	YtDlpStale      bool          `json:"ytdlp_stale"`
	YtDlpWarning    string        `json:"ytdlp_warning,omitempty"`
}

// PortCheck represents a network port status check
type PortCheck struct {
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Description string `json:"description"`
	Status      string `json:"status"` // "open", "closed", "error"
	Error       string `json:"error,omitempty"`
}

// DisplayInfo represents a connected display
type DisplayInfo struct {
	Name       string `json:"name"`
	Resolution string `json:"resolution"`
	Type       string `json:"type"`       // "built-in", "external", etc.
	Connection string `json:"connection"` // "HDMI", "DisplayPort", etc.
	Main       bool   `json:"main"`
}

// App holds the application state
type App struct {
	config        Config
	mpv           *mpv.Controller
	hub           *websocket.Hub
	sessions      *session.Manager
	queue         *queue.Manager
	admin         *admin.Manager
	library       *library.Manager
	holdingScreen *holdingscreen.Generator

	// YouTube download manager (nil if yt-dlp not installed)
	ytDownloader       *ytdl.Downloader
	ytDownloadCancel   func() // cancels the current YT download-wait goroutine
	ytDownloadCancelMu sync.Mutex

	// BGM (Background Music) state — protected by stateMu
	bgmSettings models.BGMSettings
	bgmActive   bool

	// Idle state (showing holding screen, not playing a song) — protected by stateMu
	idle bool

	// userPaused is true after an explicit admin pause — protected by stateMu.
	// The watchdog must not treat an intentional pause as a playback stall.
	userPaused bool

	// stateMu protects bgmActive, idle, bgmSettings from concurrent access
	stateMu sync.RWMutex

	// Holding screen message (admin-controlled)
	holdingMessage   string
	holdingMessageMu sync.RWMutex

	// Playback mode and timing config — protected by playbackConfigMu
	playbackConfig   models.PlaybackConfig
	playbackConfigMu sync.RWMutex

	// Autoplay delay timer cancel — protected by countdownMu
	autoplayDelayCancel context.CancelFunc

	// Inter-song countdown state
	countdown       models.CountdownState
	countdownTicker *time.Ticker
	countdownCancel context.CancelFunc // idempotent — safe to call multiple times
	countdownMu     sync.Mutex

	// System diagnostics (cached at startup)
	diagnostics   DiagnosticsInfo
	diagnosticsMu sync.RWMutex

	// Playback watchdog state — ring buffer of recent events + stuck-countdown tracking
	watchdogMu           sync.Mutex
	watchdogEvents       []WatchdogEvent
	watchdogLastCDSecs   int
	watchdogLastCDSeen   time.Time
	watchdogLastCDActive bool
	watchdogCancel       context.CancelFunc
	// Stall escalation: the first failing check only unpauses mpv; the song is
	// reloaded only if the position still hasn't moved on the following check.
	watchdogStallSeen bool
	watchdogStallPos  float64
	// Consecutive watchdog ticks where a song is supposedly playing but mpv's
	// time-pos has never left 0 (LoadFile "succeeded" but nothing is rendering).
	watchdogZeroPosTicks int

	// mDNS server for local discovery
	mdnsServer *zeroconf.Server
}

// WatchdogEvent describes a recovery action the watchdog took (or tried to).
type WatchdogEvent struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`    // short identifier, e.g. "mpv_down"
	Action  string    `json:"action"`  // "soft" | "hard" | "nuclear" | "noop"
	Message string    `json:"message"` // human-readable detail
}

// HealthInvariant is a single pass/fail check returned by /api/admin/playback-health.
type HealthInvariant struct {
	Name   string `json:"name"`
	Ok     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Thread-safe accessors for fields protected by stateMu

func (app *App) setIdle(v bool) {
	app.stateMu.Lock()
	app.idle = v
	app.stateMu.Unlock()
}

func (app *App) isIdle() bool {
	app.stateMu.RLock()
	defer app.stateMu.RUnlock()
	return app.idle
}

func (app *App) setUserPaused(v bool) {
	app.stateMu.Lock()
	app.userPaused = v
	app.stateMu.Unlock()
}

func (app *App) isUserPaused() bool {
	app.stateMu.RLock()
	defer app.stateMu.RUnlock()
	return app.userPaused
}

func (app *App) setBGMActive(v bool) {
	app.stateMu.Lock()
	app.bgmActive = v
	app.stateMu.Unlock()
}

func (app *App) isBGMActive() bool {
	app.stateMu.RLock()
	defer app.stateMu.RUnlock()
	return app.bgmActive
}

func (app *App) getBGMSettings() models.BGMSettings {
	app.stateMu.RLock()
	defer app.stateMu.RUnlock()
	return app.bgmSettings
}

func (app *App) setBGMSettings(s models.BGMSettings) {
	app.stateMu.Lock()
	app.bgmSettings = s
	app.stateMu.Unlock()
}

func (app *App) getPlaybackConfig() models.PlaybackConfig {
	app.playbackConfigMu.RLock()
	defer app.playbackConfigMu.RUnlock()
	return app.playbackConfig
}

func (app *App) setPlaybackConfig(config models.PlaybackConfig) {
	app.playbackConfigMu.Lock()
	app.playbackConfig = config
	app.playbackConfigMu.Unlock()
}

// getEnv returns environment variable value or default
func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// getEnvBool returns environment variable as bool
func getEnvBool(key string, defaultValue bool) bool {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	return value == "true" || value == "1" || value == "yes"
}

// getEnvFloat returns environment variable as float64
func getEnvFloat(key string, defaultValue float64) float64 {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	if f, err := strconv.ParseFloat(value, 64); err == nil {
		return f
	}
	return defaultValue
}

// getEnvInt returns environment variable as int
func getEnvInt(key string, defaultValue int) int {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	if i, err := strconv.Atoi(value); err == nil {
		return i
	}
	return defaultValue
}

const configFilePath = "songmartyn.config"

// defaultConfigTemplate is the documented config file generated on first launch.
// Each setting has a description comment. Values here are the defaults.
const defaultConfigTemplate = `# ============================================================
# SongMartyn Configuration
# ============================================================
# This file is auto-generated on first launch. Edit values as needed.
# Settings marked [admin panel] can also be changed from the web UI.
# Lines starting with # are comments.

# -----------------------------------------------------------
# Server
# -----------------------------------------------------------

# HTTPS port for the web interface [admin panel]
# Default: 8443
HTTPS_PORT=8443

# HTTP port (redirects to HTTPS) [admin panel]
# Default: 8080
HTTP_PORT=8080

# Admin PIN for remote access [admin panel]
# If empty, admin panel is only accessible from localhost
# Default: (empty)
ADMIN_PIN=

# TLS certificate file path [admin panel]
# Default: ./certs/cert.pem
TLS_CERT=./certs/cert.pem

# TLS private key file path [admin panel]
# Default: ./certs/key.pem
TLS_KEY=./certs/key.pem

# -----------------------------------------------------------
# Paths
# -----------------------------------------------------------

# Directory for SQLite databases and cache files
# Default: ./data
DATA_DIR=./data

# Path to mpv video player executable [admin panel]
# Examples: mpv, /usr/bin/mpv, /opt/homebrew/bin/mpv
# Default: mpv
VIDEO_PLAYER=mpv

# -----------------------------------------------------------
# YouTube
# -----------------------------------------------------------

# YouTube Data API v3 key for search [admin panel]
# Get one from https://console.cloud.google.com/
# If empty, search falls back to yt-dlp (slower, no key required)
# Default: (empty)
YOUTUBE_API_KEY=

# Path to the yt-dlp binary used for YouTube downloads and search
# Leave empty to find yt-dlp on PATH. Set this if SongMartyn says yt-dlp is
# missing even though it is installed: apps launched from Finder/Dock do NOT
# inherit your shell PATH, so MacPorts (/opt/local/bin/yt-dlp) and Homebrew
# (/opt/homebrew/bin/yt-dlp or /usr/local/bin/yt-dlp) installs are often
# invisible unless the full path is given here.
# Default: (empty)
YTDLP_PATH=

# -----------------------------------------------------------
# Display
# -----------------------------------------------------------

# Target display name for the player window [admin panel]
# Leave empty for auto/primary display
# Default: (empty)
TARGET_DISPLAY=

# Automatically fullscreen the player on startup [admin panel]
# Default: true
AUTO_FULLSCREEN=true

# Video quality mode: (empty)=off, enhanced, softened [admin panel]
# Default: softened
VIDEO_QUALITY=softened

# -----------------------------------------------------------
# Feature Toggles
# -----------------------------------------------------------

# Enable pitch control slider for singers [admin panel]
# Default: true
PITCH_CONTROL_ENABLED=true

# Enable tempo control slider for singers [admin panel]
# Default: true
TEMPO_CONTROL_ENABLED=true

# Fair rotation: spread each singer's songs apart in queue [admin panel]
# Default: false
FAIR_ROTATION_ENABLED=false

# Show scrolling ticker overlay during playback [admin panel]
# Default: true
SCROLLING_TICKER_ENABLED=true

# Show singer name overlay when song starts [admin panel]
# Default: true
SINGER_NAME_OVERLAY=true

# -----------------------------------------------------------
# Playback
# -----------------------------------------------------------

# Playback mode: singer, admin, autoplay [admin panel]
# singer = singer starts from phone, auto-plays on timeout
# admin = admin must start each song
# autoplay = songs auto-advance with optional delay
# Default: admin
PLAYBACK_MODE=admin

# Countdown timer before songs start (seconds) [admin panel]
# Default: 10
COUNTDOWN_TIMER=10

# Extra delay before countdown in autoplay mode (seconds) [admin panel]
# Default: 0
AUTOPLAY_DELAY=0

# -----------------------------------------------------------
# Background Music (BGM)
# -----------------------------------------------------------

# Enable background music on the holding screen [admin panel]
# Default: false
BGM_ENABLED=false

# BGM source type: youtube or icecast [admin panel]
# Default: youtube
BGM_SOURCE=youtube

# BGM stream/video URL [admin panel]
# Default: (empty)
BGM_URL=

# BGM volume (0-100) [admin panel]
# Default: 50
BGM_VOLUME=50

# -----------------------------------------------------------
# Holding Screen
# -----------------------------------------------------------

# Message displayed on the holding screen [admin panel]
# Default: Pick a song and sing your heart out!
HOLDING_MESSAGE=Pick a song and sing your heart out!

# -----------------------------------------------------------
# Network
# -----------------------------------------------------------

# Hostname advertised via mDNS (e.g. "karaoke" -> karaoke.local)
# Default: karaoke
MDNS_HOSTNAME=karaoke

# Auto-launch admin page in browser on startup
# Default: true
LAUNCH_BROWSER=true
`

// loadConfigFile reads a key=value config file and sets environment variables.
// If the file doesn't exist, it creates one with documented defaults.
func loadConfigFile(path string) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		// Check if legacy .env exists and suggest migration
		if _, envErr := os.Stat(".env"); envErr == nil {
			log.Printf("Note: Found .env file but no %s. You can rename .env to %s (same format, comments are preserved).", path, path)
		}
		log.Printf("Config file not found, creating default: %s", path)
		if err := os.WriteFile(path, []byte(defaultConfigTemplate), 0644); err != nil {
			log.Printf("Warning: Failed to create config file: %v", err)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		log.Printf("Warning: Failed to read config file %s: %v", path, err)
		return
	}

	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.Index(line, "="); idx > 0 {
			key := strings.TrimSpace(line[:idx])
			value := line[idx+1:]
			// Only set if not already set (real env vars take precedence)
			if os.Getenv(key) == "" {
				os.Setenv(key, value)
			}
		}
	}
}

// saveConfigValue updates specific keys in the config file while preserving
// all comments and other settings.
func saveConfigValue(updates map[string]string) error {
	data, err := os.ReadFile(configFilePath)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	lines := strings.Split(string(data), "\n")
	updatedKeys := make(map[string]bool)

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if idx := strings.Index(trimmed, "="); idx > 0 {
			key := strings.TrimSpace(trimmed[:idx])
			if newVal, ok := updates[key]; ok {
				lines[i] = key + "=" + newVal
				updatedKeys[key] = true
			}
		}
	}

	// Append any keys that weren't found in the file
	for key, value := range updates {
		if !updatedKeys[key] {
			lines = append(lines, key+"="+value)
		}
	}

	output := strings.Join(lines, "\n")
	return os.WriteFile(configFilePath, []byte(output), 0644)
}

// boolToConfig converts a bool to a config file string value.
func boolToConfig(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// writeConfigFile writes ALL current settings to the config file with full documentation.
// This ensures no settings are silently lost (unlike the old .env approach).
func (app *App) writeConfigFile() error {
	bgm := app.getBGMSettings()
	pbc := app.getPlaybackConfig()

	app.holdingMessageMu.RLock()
	holdingMsg := app.holdingMessage
	app.holdingMessageMu.RUnlock()

	content := fmt.Sprintf(`# ============================================================
# SongMartyn Configuration
# ============================================================
# This file is auto-generated on first launch. Edit values as needed.
# Settings marked [admin panel] can also be changed from the web UI.
# Lines starting with # are comments.

# -----------------------------------------------------------
# Server
# -----------------------------------------------------------

# HTTPS port for the web interface [admin panel]
# Default: 8443
HTTPS_PORT=%s

# HTTP port (redirects to HTTPS) [admin panel]
# Default: 8080
HTTP_PORT=%s

# Admin PIN for remote access [admin panel]
# If empty, admin panel is only accessible from localhost
# Default: (empty)
ADMIN_PIN=%s

# TLS certificate file path [admin panel]
# Default: ./certs/cert.pem
TLS_CERT=%s

# TLS private key file path [admin panel]
# Default: ./certs/key.pem
TLS_KEY=%s

# -----------------------------------------------------------
# Paths
# -----------------------------------------------------------

# Directory for SQLite databases and cache files
# Default: ./data
DATA_DIR=%s

# Path to mpv video player executable [admin panel]
# Examples: mpv, /usr/bin/mpv, /opt/homebrew/bin/mpv
# Default: mpv
VIDEO_PLAYER=%s

# -----------------------------------------------------------
# YouTube
# -----------------------------------------------------------

# YouTube Data API v3 key for search [admin panel]
# Get one from https://console.cloud.google.com/
# If empty, search falls back to yt-dlp (slower, no key required)
# Default: (empty)
YOUTUBE_API_KEY=%s

# Path to the yt-dlp binary used for YouTube downloads and search
# Leave empty to find yt-dlp on PATH. Set this if SongMartyn says yt-dlp is
# missing even though it is installed: apps launched from Finder/Dock do NOT
# inherit your shell PATH, so MacPorts (/opt/local/bin/yt-dlp) and Homebrew
# (/opt/homebrew/bin/yt-dlp or /usr/local/bin/yt-dlp) installs are often
# invisible unless the full path is given here.
# Default: (empty)
YTDLP_PATH=%s

# -----------------------------------------------------------
# Display
# -----------------------------------------------------------

# Target display name for the player window [admin panel]
# Leave empty for auto/primary display
# Default: (empty)
TARGET_DISPLAY=%s

# Automatically fullscreen the player on startup [admin panel]
# Default: true
AUTO_FULLSCREEN=%s

# Video quality mode: (empty)=off, enhanced, softened [admin panel]
# Default: (empty)
VIDEO_QUALITY=%s

# -----------------------------------------------------------
# Feature Toggles
# -----------------------------------------------------------

# Enable pitch control slider for singers [admin panel]
# Default: true
PITCH_CONTROL_ENABLED=%s

# Enable tempo control slider for singers [admin panel]
# Default: true
TEMPO_CONTROL_ENABLED=%s

# Fair rotation: spread each singer's songs apart in queue [admin panel]
# Default: false
FAIR_ROTATION_ENABLED=%s

# Show scrolling ticker overlay during playback [admin panel]
# Default: true
SCROLLING_TICKER_ENABLED=%s

# Show singer name overlay when song starts [admin panel]
# Default: true
SINGER_NAME_OVERLAY=%s

# -----------------------------------------------------------
# Playback
# -----------------------------------------------------------

# Playback mode: singer, admin, autoplay [admin panel]
# singer = singer starts from phone, auto-plays on timeout
# admin = admin must start each song
# autoplay = songs auto-advance with optional delay
# Default: admin
PLAYBACK_MODE=%s

# Countdown timer before songs start (seconds) [admin panel]
# Default: 10
COUNTDOWN_TIMER=%d

# Extra delay before countdown in autoplay mode (seconds) [admin panel]
# Default: 0
AUTOPLAY_DELAY=%d

# -----------------------------------------------------------
# Background Music (BGM)
# -----------------------------------------------------------

# Enable background music on the holding screen [admin panel]
# Default: false
BGM_ENABLED=%s

# BGM source type: youtube or icecast [admin panel]
# Default: youtube
BGM_SOURCE=%s

# BGM stream/video URL [admin panel]
# Default: (empty)
BGM_URL=%s

# BGM volume (0-100) [admin panel]
# Default: 50
BGM_VOLUME=%.0f

# -----------------------------------------------------------
# Holding Screen
# -----------------------------------------------------------

# Message displayed on the holding screen [admin panel]
# Default: (empty)
HOLDING_MESSAGE=%s

# -----------------------------------------------------------
# Network
# -----------------------------------------------------------

# Hostname advertised via mDNS (e.g. "karaoke" -> karaoke.local)
# Default: karaoke
MDNS_HOSTNAME=%s

# Auto-launch admin page in browser on startup
# Default: false
LAUNCH_BROWSER=%s
`,
		app.config.Port, app.config.HTTPPort, app.config.AdminPIN,
		app.config.CertFile, app.config.KeyFile,
		app.config.DataDir, app.config.VideoPlayer,
		app.config.YouTubeAPIKey, app.config.YtDlpPath,
		app.config.TargetDisplay, boolToConfig(app.config.AutoFullscreen), app.config.VideoQuality,
		boolToConfig(app.config.PitchControlEnabled), boolToConfig(app.config.TempoControlEnabled),
		boolToConfig(app.config.FairRotationEnabled), boolToConfig(app.config.ScrollingTickerEnabled),
		boolToConfig(app.config.SingerNameOverlay),
		string(pbc.Mode), pbc.CountdownTimer, pbc.AutoplayDelay,
		boolToConfig(bgm.Enabled), string(bgm.SourceType), bgm.URL, bgm.Volume,
		holdingMsg,
		app.config.MDNSHostname, boolToConfig(app.config.LaunchBrowser),
	)

	return os.WriteFile(configFilePath, []byte(content), 0644)
}

// ensureTLSCerts checks if TLS certificate and key files exist.
// If they don't, it generates self-signed certificates using Go's crypto stdlib.
func ensureTLSCerts(certFile, keyFile string) error {
	// Check if both files already exist
	_, certErr := os.Stat(certFile)
	_, keyErr := os.Stat(keyFile)
	if certErr == nil && keyErr == nil {
		return nil // Both exist, nothing to do
	}

	log.Printf("TLS certificates not found, generating self-signed certificates...")

	// Create directory if needed
	certDir := filepath.Dir(certFile)
	if err := os.MkdirAll(certDir, 0755); err != nil {
		return fmt.Errorf("create cert directory: %w", err)
	}
	keyDir := filepath.Dir(keyFile)
	if keyDir != certDir {
		if err := os.MkdirAll(keyDir, 0755); err != nil {
			return fmt.Errorf("create key directory: %w", err)
		}
	}

	// Generate ECDSA P-256 private key
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate private key: %w", err)
	}

	// Create certificate template
	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return fmt.Errorf("generate serial number: %w", err)
	}

	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{"SongMartyn"},
			CommonName:   "localhost",
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour), // 1 year
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}

	// Also add all local network IPs so certs work on LAN
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				if ipNet, ok := addr.(*net.IPNet); ok {
					template.IPAddresses = append(template.IPAddresses, ipNet.IP)
				}
			}
		}
	}

	// Self-sign the certificate
	certDER, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return fmt.Errorf("create certificate: %w", err)
	}

	// Write certificate PEM
	certOut, err := os.Create(certFile)
	if err != nil {
		return fmt.Errorf("create cert file: %w", err)
	}
	if err := pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: certDER}); err != nil {
		certOut.Close()
		return fmt.Errorf("write cert PEM: %w", err)
	}
	certOut.Close()

	// Write private key PEM
	keyDER, err := x509.MarshalECPrivateKey(privateKey)
	if err != nil {
		return fmt.Errorf("marshal private key: %w", err)
	}
	keyOut, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("create key file: %w", err)
	}
	if err := pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}); err != nil {
		keyOut.Close()
		return fmt.Errorf("write key PEM: %w", err)
	}
	keyOut.Close()

	log.Printf("Self-signed TLS certificates generated: %s, %s", certFile, keyFile)
	return nil
}

// openBrowser opens the default browser to the specified URL
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		return fmt.Errorf("unsupported platform")
	}
	return cmd.Start()
}

func main() {
	// Performance: Lock OS thread for audio timing on Ubuntu
	if runtime.GOOS == "linux" {
		runtime.LockOSThread()
	}

	// Parse flags first (so -version can exit cleanly without side effects)
	port := flag.String("port", "", "HTTPS server port (overrides HTTPS_PORT)")
	httpPort := flag.String("http-port", "", "HTTP port (overrides HTTP_PORT)")
	dataDir := flag.String("data", "", "Data directory (overrides DATA_DIR)")
	staticDir := flag.String("static", "../frontend/dist", "Static files directory")
	devMode := flag.Bool("dev", false, "Development mode (enables CORS)")
	adminPIN := flag.String("pin", "", "Admin PIN (overrides ADMIN_PIN)")
	certFile := flag.String("cert", "", "TLS certificate (overrides TLS_CERT)")
	keyFile := flag.String("key", "", "TLS key (overrides TLS_KEY)")
	youtubeAPIKey := flag.String("youtube-api-key", "", "YouTube API key (overrides YOUTUBE_API_KEY)")
	launchBrowser := flag.Bool("launch-browser", false, "Auto-launch admin page in browser (overrides LAUNCH_BROWSER)")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("SongMartyn %s (commit: %s, built: %s)\n", version, commit, date)
		os.Exit(0)
	}

	// Load config file (creates default if missing, sets env vars)
	loadConfigFile(configFilePath)

	// Build config: flags > env > defaults
	config := Config{
		Port:          getEnv("HTTPS_PORT", "8443"),
		HTTPPort:      getEnv("HTTP_PORT", "8080"),
		DataDir:       getEnv("DATA_DIR", "./data"),
		StaticDir:     *staticDir,
		DevMode:       *devMode,
		AdminPIN:      getEnv("ADMIN_PIN", ""),
		CertFile:      getEnv("TLS_CERT", "./certs/cert.pem"),
		KeyFile:       getEnv("TLS_KEY", "./certs/key.pem"),
		YouTubeAPIKey: getEnv("YOUTUBE_API_KEY", ""),
		YtDlpPath:     getEnv("YTDLP_PATH", ""),
		VideoPlayer:   getEnv("VIDEO_PLAYER", "mpv"),
		LaunchBrowser: getEnvBool("LAUNCH_BROWSER", true),

		// Display settings
		TargetDisplay:  getEnv("TARGET_DISPLAY", ""),
		AutoFullscreen: getEnvBool("AUTO_FULLSCREEN", true),
		VideoQuality:   getEnv("VIDEO_QUALITY", "softened"),

		// Feature toggles (default: all enabled)
		PitchControlEnabled:    getEnvBool("PITCH_CONTROL_ENABLED", true),
		TempoControlEnabled:    getEnvBool("TEMPO_CONTROL_ENABLED", true),
		FairRotationEnabled:    getEnvBool("FAIR_ROTATION_ENABLED", false),
		ScrollingTickerEnabled: getEnvBool("SCROLLING_TICKER_ENABLED", true),
		SingerNameOverlay:      getEnvBool("SINGER_NAME_OVERLAY", true),

		// mDNS hostname (e.g., "karaoke" becomes "karaoke.local")
		MDNSHostname: getEnv("MDNS_HOSTNAME", "karaoke"),
	}

	// Flags override env values if provided
	if *port != "" {
		config.Port = *port
	}
	if *httpPort != "" {
		config.HTTPPort = *httpPort
	}
	if *dataDir != "" {
		config.DataDir = *dataDir
	}
	if *adminPIN != "" {
		config.AdminPIN = *adminPIN
	}
	if *certFile != "" {
		config.CertFile = *certFile
	}
	if *keyFile != "" {
		config.KeyFile = *keyFile
	}
	if *youtubeAPIKey != "" {
		config.YouTubeAPIKey = *youtubeAPIKey
	}
	if *launchBrowser {
		config.LaunchBrowser = true
	}

	// Ensure data directory exists
	os.MkdirAll(config.DataDir, 0755)

	app, err := NewApp(config)
	if err != nil {
		log.Fatalf("Failed to initialize app: %v", err)
	}

	// Graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigChan
		log.Println("Shutting down...")
		app.Shutdown()
		os.Exit(0)
	}()

	// Auto-launch browser to admin page if configured
	if config.LaunchBrowser {
		adminURL := fmt.Sprintf("https://localhost:%s/admin", config.Port)
		go func() {
			// Small delay to ensure server is ready
			time.Sleep(500 * time.Millisecond)
			if err := openBrowser(adminURL); err != nil {
				log.Printf("Failed to open browser: %v", err)
			} else {
				log.Printf("Opened admin page in browser: %s", adminURL)
			}
		}()
	}

	// Start the server
	app.Run()
}

// NewApp creates and initializes the application
func NewApp(config Config) (*App, error) {
	// Initialize session manager
	sessionDB := filepath.Join(config.DataDir, "sessions.db")
	sessions, err := session.NewManager(sessionDB)
	if err != nil {
		return nil, err
	}

	// Initialize queue manager
	queueDB := filepath.Join(config.DataDir, "queue.db")
	queueMgr, err := queue.NewManager(queueDB)
	if err != nil {
		return nil, err
	}

	// Initialize WebSocket hub
	hub := websocket.NewHub()

	// Initialize mpv controller with display settings
	mpvCtrl := mpv.NewController(config.VideoPlayer)

	// Configure display settings
	displaySettings := mpv.DisplaySettings{
		TargetDisplay:  config.TargetDisplay,
		ScreenIndex:    -1, // Will be resolved from display name
		AutoFullscreen: config.AutoFullscreen,
		VideoQuality:   config.VideoQuality,
	}

	// If a target display is specified, try to find its screen index
	if config.TargetDisplay != "" {
		displays := getConnectedDisplays()
		for i, d := range displays {
			if d.Name == config.TargetDisplay {
				displaySettings.ScreenIndex = i
				log.Printf("Resolved display '%s' to screen index %d", config.TargetDisplay, i)
				break
			}
		}
		if displaySettings.ScreenIndex < 0 {
			log.Printf("Warning: Target display '%s' not found, using auto", config.TargetDisplay)
		}
	}

	mpvCtrl.SetDisplaySettings(displaySettings)

	// Initialize admin manager
	adminMgr := admin.NewManager(config.AdminPIN)

	// Set up admin auth callback to mark sessions as admin
	adminMgr.SetOnAdminAuth(func(martynKey string) {
		// Update in database
		if err := sessions.SetAdmin(martynKey, true); err != nil {
			log.Printf("Failed to set admin for %s: %v", martynKey[:8], err)
			return
		}
		log.Printf("Marked session %s as admin in database", martynKey[:8])

		// Also update live WebSocket session if connected
		if client := hub.FindClientByMartynKey(martynKey); client != nil {
			if sess := client.GetSession(); sess != nil {
				sess.IsAdmin = true
				log.Printf("Updated live session %s as admin", martynKey[:8])
			}
		}
	})

	// Initialize library manager
	libraryDB := filepath.Join(config.DataDir, "library.db")
	libraryMgr, err := library.NewManager(libraryDB)
	if err != nil {
		return nil, err
	}
	// Video preview frames (served at /thumbnails/{id}.jpg); no-op without ffmpeg
	libraryMgr.EnableThumbnails(filepath.Join(config.DataDir, "thumbnails"))

	// Initialize holding screen generator
	holdingScreenTempDir := filepath.Join(config.DataDir, "temp")
	avatarAPIURL := fmt.Sprintf("https://localhost:%s", config.Port)
	holdingScreenGen, err := holdingscreen.NewGenerator(holdingScreenTempDir, avatarAPIURL)
	if err != nil {
		log.Printf("Warning: Failed to initialize holding screen: %v", err)
		// Continue without holding screen - it's not critical
	}

	// Initialize YouTube downloader (nil if yt-dlp not installed — YouTube queueing gracefully disabled)
	ytCacheDir := filepath.Join(config.DataDir, "youtube-cache")
	// YTDLP_PATH pins the binary (MacPorts/Homebrew bin dirs usually aren't on
	// PATH when launched from Finder); empty means "find yt-dlp on PATH".
	// The constructor also sweeps leftover .part/.fNNN fragment files.
	ytDownloader, err := ytdl.NewDownloaderWithBinary(ytCacheDir, config.YtDlpPath)
	if err != nil {
		if config.YtDlpPath != "" {
			log.Printf("YouTube downloads disabled: YTDLP_PATH=%q — %v", config.YtDlpPath, err)
		} else {
			log.Printf("YouTube downloads disabled: %v (set YTDLP_PATH in the config file if yt-dlp is installed outside PATH)", err)
		}
		// Continue without downloader — API-key search still works, queueing will return an error
	} else {
		// Two parallel downloads: enough to prefetch the next song while the
		// current one finishes, without starving either on a party Wi-Fi link.
		ytDownloader.SetMaxConcurrent(2)
		vi := ytDownloader.CheckVersion()
		switch {
		case !vi.Installed:
			log.Printf("WARNING: yt-dlp check failed: %s", vi.Warning)
		case vi.Stale:
			log.Printf("========================================================")
			log.Printf("WARNING: yt-dlp %s at %s is STALE — YouTube downloads will", vi.Version, vi.Path)
			log.Printf("         likely fail until it is updated. %s", vi.Warning)
			log.Printf("========================================================")
		default:
			log.Printf("yt-dlp %s ready (%s)", vi.Version, vi.Path)
		}
	}

	app := &App{
		config:         config,
		mpv:            mpvCtrl,
		hub:            hub,
		sessions:       sessions,
		queue:          queueMgr,
		admin:          adminMgr,
		library:        libraryMgr,
		holdingScreen:  holdingScreenGen,
		holdingMessage: getEnv("HOLDING_MESSAGE", "Pick a song and sing your heart out!"),
		ytDownloader:   ytDownloader, // nil if yt-dlp not available
	}

	// Start mDNS server if hostname is configured
	if config.MDNSHostname != "" {
		portNum, _ := strconv.Atoi(config.Port)
		mdnsServer, err := zeroconf.Register(
			config.MDNSHostname,                  // Instance name
			"_https._tcp",                        // Service type
			"local.",                             // Domain
			portNum,                              // Port
			[]string{"txtv=0", "lo=1", "path=/"}, // TXT records
			nil,                                  // Interfaces (nil = all)
		)
		if err != nil {
			log.Printf("Warning: Failed to start mDNS server: %v", err)
		} else {
			app.mdnsServer = mdnsServer
			log.Printf("mDNS: Advertising as %s.local:%d", config.MDNSHostname, portNum)
		}
	}

	// Load BGM settings from config.
	// Default to SomaFM Groove Salad (ambient/downtempo, listener-supported,
	// no ads, no licensing issues) so a fresh install has a working BGM bed
	// out of the box — first-time hosts don't have to configure anything.
	app.bgmSettings = models.BGMSettings{
		Enabled:    getEnvBool("BGM_ENABLED", true),
		SourceType: models.BGMSourceType(getEnv("BGM_SOURCE", "icecast")),
		URL:        getEnv("BGM_URL", "https://ice1.somafm.com/groovesalad-128-mp3"),
		Volume:     getEnvFloat("BGM_VOLUME", 40),
	}

	// Load playback config
	app.playbackConfig = models.PlaybackConfig{
		Mode:           models.PlaybackMode(getEnv("PLAYBACK_MODE", "admin")),
		CountdownTimer: getEnvInt("COUNTDOWN_TIMER", 10),
		AutoplayDelay:  getEnvInt("AUTOPLAY_DELAY", 0),
	}

	// Apply feature settings
	queueMgr.SetFairRotation(config.FairRotationEnabled)

	// Wire YouTube download progress callback (throttled broadcasts)
	if app.ytDownloader != nil {
		var lastBroadcast time.Time
		var broadcastMu sync.Mutex
		app.ytDownloader.OnProgress(func(videoID string, state *ytdl.DownloadState) {
			// Always broadcast immediately for terminal states
			if state.Status == ytdl.StatusReady || state.Status == ytdl.StatusFailed {
				// If download completed, update the queue entry's VideoURL
				if state.Status == ytdl.StatusReady && state.FilePath != "" {
					songID := "youtube:" + videoID
					app.queue.UpdateVideoURL(songID, state.FilePath)
				}
				// A failed download sitting at the head of an idle queue would
				// otherwise stay silent until the host presses Start: tell the
				// adder and advance now. playCurrentSong handles the non-idle
				// and wait-active cases itself.
				if state.Status == ytdl.StatusFailed && app.isIdle() && !app.ytDownloadWaitActive() {
					app.countdownMu.Lock()
					cdActive := app.countdown.Active
					app.countdownMu.Unlock()
					if cur := app.queue.Current(); !cdActive && cur != nil && cur.ID == "youtube:"+videoID {
						go app.handleSongLoadErrorReason(cur, state.Error)
						return
					}
				}
				app.broadcastState()
				return
			}
			// Throttle progress broadcasts to max 1/second
			broadcastMu.Lock()
			if time.Since(lastBroadcast) >= time.Second {
				lastBroadcast = time.Now()
				broadcastMu.Unlock()
				app.broadcastState()
			} else {
				broadcastMu.Unlock()
			}
		})
	}

	// Wire up handlers
	app.setupHandlers()

	return app, nil
}

// setupHandlers configures WebSocket message handlers
func (app *App) setupHandlers() {
	app.hub.SetHandlers(websocket.HubHandlers{
		OnHandshake: func(client *websocket.Client, payload websocket.HandshakePayload) (*models.Session, *models.RoomState) {
			// Check if user is blocked before allowing connection
			if payload.MartynKey != "" {
				if blocked, reason := app.sessions.IsBlocked(payload.MartynKey); blocked {
					log.Printf("Blocked user attempted to connect: %s - %s", payload.MartynKey[:8], reason)
					// Send kicked message and reject connection
					app.hub.SendTo(client, websocket.MsgKicked, map[string]string{
						"reason": "You are blocked: " + reason,
					})
					client.CloseWithCode(websocket.CloseCodeBlocked, "You are blocked: "+reason)
					return nil, nil
				}
			}

			// The Martyn Handshake - restore or create session
			sess := app.sessions.GetOrCreate(payload.MartynKey, payload.DisplayName)

			// Update device info
			userAgent := client.GetUserAgent()
			deviceName := device.GetFriendlyName(userAgent)
			app.sessions.UpdateDeviceInfo(sess.MartynKey, client.GetIPAddress(), userAgent, deviceName)

			// Mark as online
			sess.IsOnline = true
			sess.IPAddress = client.GetIPAddress()
			sess.UserAgent = userAgent
			sess.DeviceName = deviceName

			roomState := app.getRoomState()
			log.Printf("Session restored/created: %s (%s) from %s [%s]",
				sess.DisplayName, sess.MartynKey[:8], sess.IPAddress, deviceName)

			// Broadcast updated client list to admins
			app.broadcastClientList()

			return sess, &roomState
		},

		// OnSearch intentionally unset: search runs over HTTP (/api/library/search,
		// /api/youtube/search) and the frontend never sends a WS "search" message.

		OnQueueAdd: func(client *websocket.Client, payload websocket.QueueAddPayload) {
			songID := payload.SongID
			vocalAssist := payload.VocalAssist

			// Check if this is the first song (queue is empty before adding)
			wasEmpty := app.queue.IsEmpty()

			// Use vocal assist from request, or default to OFF
			if vocalAssist == "" {
				vocalAssist = models.VocalOff
			}

			var song models.Song

			if strings.HasPrefix(songID, "youtube:") {
				// YouTube song — construct from payload metadata
				videoID := strings.TrimPrefix(songID, "youtube:")

				if app.ytDownloader == nil {
					app.hub.SendTo(client, websocket.MsgError, map[string]string{
						"message": "YouTube downloads not available (yt-dlp not installed)",
					})
					return
				}

				song = models.Song{
					ID:           songID,
					Title:        payload.Title,
					Artist:       payload.Artist,
					Duration:     payload.Duration,
					ThumbnailURL: payload.ThumbnailURL,
					VocalAssist:  vocalAssist,
					AddedBy:      client.GetSession().MartynKey,
				}

				// Check if already cached
				if fp := app.ytDownloader.GetFilePath(videoID); fp != "" {
					song.VideoURL = fp
					song.DownloadStatus = "ready"
					song.DownloadProgress = 100
				} else {
					// Start async download
					song.DownloadStatus = "pending"
					app.ytDownloader.StartDownload(videoID)
				}
			} else {
				// Library song — existing flow
				libSong, err := app.library.GetSong(songID)
				if err != nil {
					log.Printf("Failed to get song %s: %v", songID, err)
					app.hub.SendTo(client, websocket.MsgError, map[string]string{"message": "Song not found"})
					return
				}

				song = models.Song{
					ID:           libSong.ID,
					Title:        libSong.Title,
					Artist:       libSong.Artist,
					Duration:     libSong.Duration,
					ThumbnailURL: libSong.ThumbnailURL,
					VideoURL:     libSong.FilePath,
					VocalPath:    libSong.VocalPath,
					InstrPath:    libSong.InstrPath,
					CDGPath:      libSong.CDGPath,
					AudioPath:    libSong.AudioPath,
					VocalAssist:  vocalAssist,
					AddedBy:      client.GetSession().MartynKey,
				}
			}

			// Add to queue
			if err := app.queue.Add(song); err != nil {
				log.Printf("Failed to add song to queue: %v", err)
				app.hub.SendTo(client, websocket.MsgError, map[string]string{"message": "Failed to add to queue"})
				return
			}

			log.Printf("Song '%s' added to queue by %s", song.Title, client.GetSession().DisplayName)

			// Update holding screen if idle (don't interrupt active playback)
			app.updateHoldingScreenIfIdle()

			// The first song never auto-starts — someone must press Play (admin
			// control bar) or Start-Your-Song (singer mode). This matches the
			// streaming-platform convention and gives the host a deliberate
			// "the party begins now" moment. If BGM is configured, make sure
			// it's audible on the holding screen so it's clearly not broken.
			if wasEmpty {
				app.ensureBGMPlaying()
			}

			app.broadcastState()
		},

		OnQueueRemove: func(client *websocket.Client, songID string) {
			// Guests may only remove their own songs; admins may remove any.
			sess := client.GetSession()
			if sess == nil || !sess.IsAdmin {
				owned := false
				if sess != nil {
					for _, s := range app.queue.GetState().Songs {
						if s.ID == songID {
							owned = s.AddedBy == sess.MartynKey
							break
						}
					}
				}
				if !owned {
					app.hub.SendTo(client, websocket.MsgError, map[string]string{"message": "You can only remove your own songs"})
					return
				}
			}

			// Get the current singer's key before removal (for countdown logic)
			currentSingerKey := ""
			if current := app.queue.Current(); current != nil {
				currentSingerKey = current.AddedBy
			}

			currentRemoved, _ := app.queue.Remove(songID)
			log.Printf("Song removed from queue by %s", client.GetSession().DisplayName)

			// Stop any yt-dlp work that no longer has a queue entry behind it.
			app.cancelOrphanedDownload(songID)

			if currentRemoved {
				// The download-wait goroutine (if any) belongs to the removed song.
				app.cancelYTDownloadWait()
				// Stop current playback
				app.mpv.StopPlayback()

				// Check if there's a next song to play
				if next := app.queue.Current(); next != nil {
					log.Println("Current song removed - starting countdown for next song")
					app.startCountdown(currentSingerKey)
				} else {
					log.Println("Current song removed - queue empty")
					// Start BGM if enabled, otherwise show holding screen
					bgm := app.getBGMSettings()
					if bgm.Enabled && bgm.URL != "" {
						app.startBGM()
					} else {
						app.showHoldingScreen()
					}
				}
			} else {
				// Non-current song removed — refresh "Next Up" if idle
				app.updateHoldingScreenIfIdle()
			}

			app.broadcastState()
		},

		OnQueueMove: func(client *websocket.Client, from int, to int) {
			if err := app.queue.Move(from, to); err != nil {
				log.Printf("Failed to move song in queue: %v", err)
				return
			}
			log.Printf("Queue reordered by %s: %d -> %d", client.GetSession().DisplayName, from, to)
			app.updateHoldingScreenIfIdle()
			app.broadcastState()
		},

		OnQueueClear: func(client *websocket.Client) {
			// Remember which YouTube songs were pending so their downloads can
			// be cancelled once nothing in the queue references them.
			clearedIDs := app.activeQueueSongIDs()
			if err := app.queue.Clear(); err != nil {
				log.Printf("Failed to clear queue: %v", err)
				return
			}
			log.Printf("Queue cleared by %s", client.GetSession().DisplayName)
			app.cancelYTDownloadWait()
			for _, id := range clearedIDs {
				app.cancelOrphanedDownload(id)
			}
			// Stop current playback and show holding screen
			app.mpv.StopPlayback()
			app.showHoldingScreen()
			app.broadcastState()
		},

		OnPlay: func(client *websocket.Client) {
			app.setUserPaused(false)
			if err := app.mpv.Play(); err != nil {
				log.Printf("Failed to play: %v", err)
			}
			app.broadcastState()
		},

		OnPause: func(client *websocket.Client) {
			app.setUserPaused(true)
			if err := app.mpv.Pause(); err != nil {
				log.Printf("Failed to pause: %v", err)
			}
			app.broadcastState()
		},

		OnSkip: func(client *websocket.Client) {
			log.Printf("Skip requested by %s", client.GetSession().DisplayName)
			// Get current singer before advancing queue
			currentSingerKey := ""
			skippedID := ""
			if current := app.queue.Current(); current != nil {
				currentSingerKey = current.AddedBy
				skippedID = current.ID
			}
			// A pending download-wait for the skipped song must not auto-start it later
			app.cancelYTDownloadWait()
			app.mpv.StopPlayback()
			app.setUserPaused(false)
			app.setIdle(true) // Set idle before queue advance to prevent premature "Now Playing"
			next := app.queue.Skip()
			app.cancelOrphanedDownload(skippedID)
			if next != nil {
				// Use countdown system for consistent transitions
				app.startCountdown(currentSingerKey)
			} else {
				log.Println("Skip: no more songs in queue")
				app.showHoldingScreen()
			}
			app.broadcastState()
		},

		OnSeek: func(client *websocket.Client, position float64) {
			if err := app.mpv.Seek(position); err != nil {
				log.Printf("Failed to seek to %.2f: %v", position, err)
			}
		},

		OnVocalAssist: func(client *websocket.Client, level models.VocalAssistLevel) {
			if sess := client.GetSession(); sess != nil {
				app.sessions.UpdateVocalAssist(sess.MartynKey, level)
				// Update current playback if this is the current singer
				app.updateVocalMix(level)
			}
		},

		OnVolume: func(client *websocket.Client, volume float64) {
			if err := app.mpv.SetVolume(volume); err != nil {
				log.Printf("Failed to set volume to %.0f: %v", volume, err)
			}
		},

		OnKeyChange: func(client *websocket.Client, semitones int) {
			// Check if pitch control is enabled
			if !app.config.PitchControlEnabled {
				log.Printf("Pitch control disabled - ignoring key change request")
				return
			}
			// Clamp to valid range
			if semitones < -12 {
				semitones = -12
			}
			if semitones > 12 {
				semitones = 12
			}
			if err := app.mpv.SetPitch(semitones); err != nil {
				log.Printf("Failed to set key change to %d: %v", semitones, err)
			} else {
				log.Printf("Key changed to %+d semitones by %s", semitones, client.GetSession().DisplayName)
				app.queue.UpdateCurrentKeyChange(semitones)
				app.broadcastState()
			}
		},

		OnTempoChange: func(client *websocket.Client, speed float64) {
			// Check if tempo control is enabled
			if !app.config.TempoControlEnabled {
				log.Printf("Tempo control disabled - ignoring tempo change request")
				return
			}
			// Clamp to valid range (0.5 to 2.0)
			if speed < 0.5 {
				speed = 0.5
			}
			if speed > 2.0 {
				speed = 2.0
			}
			if err := app.mpv.SetTempo(speed); err != nil {
				log.Printf("Failed to set tempo to %.2f: %v", speed, err)
			} else {
				log.Printf("Tempo changed to %.2fx by %s", speed, client.GetSession().DisplayName)
				app.queue.UpdateCurrentTempoChange(speed)
				app.broadcastState()
			}
		},

		OnSetDisplayName: func(client *websocket.Client, name string, avatarID string, avatarConfig *models.AvatarConfig) {
			if sess := client.GetSession(); sess != nil {
				// Only update name if provided (non-empty)
				if name != "" {
					sess.DisplayName = name
				}
				sess.AvatarID = avatarID
				sess.AvatarConfig = avatarConfig
				app.sessions.UpdateProfile(sess.MartynKey, sess.DisplayName, avatarID)
				app.sessions.UpdateAvatarConfig(sess.MartynKey, avatarConfig)
				app.broadcastState()
				app.broadcastClientList()
			}
		},

		OnSetPlaybackConfig: func(client *websocket.Client, config models.PlaybackConfig) {
			// Validate mode
			switch config.Mode {
			case models.PlaybackModeSinger, models.PlaybackModeAdmin, models.PlaybackModeAutoplay:
				// valid
			default:
				config.Mode = models.PlaybackModeAdmin
			}
			if config.CountdownTimer < 3 {
				config.CountdownTimer = 3
			}
			if config.CountdownTimer > 60 {
				config.CountdownTimer = 60
			}
			if config.AutoplayDelay < 0 {
				config.AutoplayDelay = 0
			}
			if config.AutoplayDelay > 30 {
				config.AutoplayDelay = 30
			}
			app.setPlaybackConfig(config)
			log.Printf("Playback config set to mode=%s timer=%d delay=%d by %s",
				config.Mode, config.CountdownTimer, config.AutoplayDelay, client.GetSession().DisplayName)
			// Persist to config file
			saveConfigValue(map[string]string{
				"PLAYBACK_MODE":   string(config.Mode),
				"COUNTDOWN_TIMER": strconv.Itoa(config.CountdownTimer),
				"AUTOPLAY_DELAY":  strconv.Itoa(config.AutoplayDelay),
			})
			app.broadcastState()
		},

		OnSingerStart: func(client *websocket.Client) {
			sess := client.GetSession()
			if sess == nil {
				return
			}
			config := app.getPlaybackConfig()
			if config.Mode != models.PlaybackModeSinger {
				return
			}
			// Verify countdown is active and this is the singer's turn
			app.countdownMu.Lock()
			if !app.countdown.Active || app.countdown.NextSingerKey != sess.MartynKey {
				app.countdownMu.Unlock()
				return
			}
			app.countdownMu.Unlock()

			log.Printf("Singer %s pressed Start — playing immediately", sess.DisplayName)
			app.playNextSongNow()
		},

		OnQueueShuffle: func(client *websocket.Client) {
			app.queue.Shuffle()
			log.Printf("Queue shuffled by %s", client.GetSession().DisplayName)
			// Refresh holding screen in case next song changed
			app.updateHoldingScreenIfIdle()
			app.broadcastState()
		},

		OnQueueRequeue: func(client *websocket.Client, songID string, martynKey string) {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				app.hub.SendTo(client, websocket.MsgError, map[string]string{"message": "Unknown singer"})
				return
			}
			if err := app.queue.Requeue(songID, martynKey); err != nil {
				log.Printf("Failed to requeue song %s: %v", songID, err)
				return
			}
			log.Printf("Song %s requeued by %s for user %s",
				songID[:min(8, len(songID))],
				client.GetSession().DisplayName,
				martynKey[:min(8, len(martynKey))])
			// Update holding screen if idle (shows next up info)
			app.updateHoldingScreenIfIdle()
			app.broadcastState()
		},

		OnSetAFK: func(client *websocket.Client, isAFK bool) {
			sess := client.GetSession()
			if sess == nil {
				return
			}

			// Update session AFK status
			sess.IsAFK = isAFK
			app.sessions.SetAFK(sess.MartynKey, isAFK)

			// If going AFK, bump their songs to end of queue
			if isAFK {
				app.queue.BumpUserToEnd(sess.MartynKey)
				log.Printf("%s went AFK - songs bumped to end", sess.DisplayName)
			} else {
				log.Printf("%s is back from AFK", sess.DisplayName)
			}

			app.broadcastState()
			app.broadcastClientList()
		},

		OnAddFavorite: func(client *websocket.Client, songID string) {
			sess := client.GetSession()
			if sess == nil {
				return
			}
			if err := app.sessions.AddFavorite(sess.MartynKey, songID); err != nil {
				log.Printf("Failed to add favorite: %v", err)
				return
			}
			// Update in-memory session
			sess.Favorites = app.sessions.GetFavorites(sess.MartynKey)
			log.Printf("%s added song %s to favorites", sess.DisplayName, songID)
			// Broadcast updated state so client gets updated favorites list
			app.broadcastState()
		},

		OnRemoveFavorite: func(client *websocket.Client, songID string) {
			sess := client.GetSession()
			if sess == nil {
				return
			}
			if err := app.sessions.RemoveFavorite(sess.MartynKey, songID); err != nil {
				log.Printf("Failed to remove favorite: %v", err)
				return
			}
			// Update in-memory session
			sess.Favorites = app.sessions.GetFavorites(sess.MartynKey)
			log.Printf("%s removed song %s from favorites", sess.DisplayName, songID)
			// Broadcast updated state so client gets updated favorites list
			app.broadcastState()
		},

		OnAdminSetAdmin: func(client *websocket.Client, martynKey string, isAdmin bool) error {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				return err
			}
			if err := app.sessions.SetAdmin(martynKey, isAdmin); err != nil {
				return err
			}
			// Update the target client's session if online
			if targetClient := app.hub.FindClientByMartynKey(martynKey); targetClient != nil {
				if targetSess := targetClient.GetSession(); targetSess != nil {
					targetSess.IsAdmin = isAdmin
				}
			}
			app.broadcastClientList()
			log.Printf("Admin %s set %s admin=%v", client.GetSession().MartynKey[:8], martynKey[:8], isAdmin)
			return nil
		},

		OnAdminKick: func(client *websocket.Client, martynKey string, reason string) error {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				return err
			}
			targetClient := app.hub.FindClientByMartynKey(martynKey)
			if targetClient == nil {
				return fmt.Errorf("client not found")
			}

			// Remove all of their songs from queue
			currentRemoved, _ := app.queue.RemoveByUser(martynKey)
			if currentRemoved {
				// Stop current playback and skip to next song or show holding screen
				if err := app.mpv.StopPlayback(); err != nil {
					log.Printf("Warning: failed to stop playback: %v", err)
				}
				if next := app.queue.Current(); next != nil {
					app.playCurrentSong()
				} else {
					app.showHoldingScreen()
				}
			}

			app.hub.KickClient(targetClient, reason)
			log.Printf("Admin %s kicked %s: %s", client.GetSession().MartynKey[:8], martynKey[:8], reason)
			app.broadcastState()
			return nil
		},

		OnAdminBlock: func(client *websocket.Client, martynKey string, durationMinutes int, reason string) error {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				return err
			}
			// Block the user
			duration := time.Duration(durationMinutes) * time.Minute
			if err := app.sessions.BlockUser(martynKey, duration, reason); err != nil {
				return err
			}

			// Remove all of their songs from queue
			currentRemoved, _ := app.queue.RemoveByUser(martynKey)
			if currentRemoved {
				// Stop current playback and skip to next song or show holding screen
				if err := app.mpv.StopPlayback(); err != nil {
					log.Printf("Warning: failed to stop playback: %v", err)
				}
				if next := app.queue.Current(); next != nil {
					app.playCurrentSong()
				} else {
					app.showHoldingScreen()
				}
			}

			// Also kick them if they're connected
			targetClient := app.hub.FindClientByMartynKey(martynKey)
			if targetClient != nil {
				app.hub.KickClient(targetClient, "You have been blocked: "+reason)
			}

			if durationMinutes == 0 {
				log.Printf("Admin %s permanently blocked %s: %s", client.GetSession().MartynKey[:8], martynKey[:8], reason)
			} else {
				log.Printf("Admin %s blocked %s for %d minutes: %s", client.GetSession().MartynKey[:8], martynKey[:8], durationMinutes, reason)
			}
			app.broadcastClientList()
			app.broadcastState()
			return nil
		},

		OnAdminUnblock: func(client *websocket.Client, martynKey string) error {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				return err
			}
			if err := app.sessions.UnblockUser(martynKey); err != nil {
				return err
			}
			log.Printf("Admin %s unblocked %s", client.GetSession().MartynKey[:8], martynKey[:8])
			app.broadcastClientList()
			return nil
		},

		OnAdminSetAFK: func(client *websocket.Client, martynKey string, isAFK bool) error {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				return err
			}
			// Update session AFK status
			if err := app.sessions.SetAFK(martynKey, isAFK); err != nil {
				return err
			}

			// Update live session if online
			if targetClient := app.hub.FindClientByMartynKey(martynKey); targetClient != nil {
				if targetSess := targetClient.GetSession(); targetSess != nil {
					targetSess.IsAFK = isAFK
				}
			}

			// If going AFK, bump their songs to end of queue
			if isAFK {
				app.queue.BumpUserToEnd(martynKey)
				log.Printf("Admin %s set %s to AFK - songs bumped to end", client.GetSession().MartynKey[:8], martynKey[:8])
			} else {
				log.Printf("Admin %s set %s back from AFK", client.GetSession().MartynKey[:8], martynKey[:8])
			}

			app.broadcastState()
			app.broadcastClientList()
			return nil
		},

		OnAdminPlayNext: func(client *websocket.Client) error {
			log.Printf("Admin %s triggered play", client.GetSession().MartynKey[:8])
			// Start a countdown before playing (gives singer time to get ready)
			app.startPlayCountdown(app.getPlaybackConfig().CountdownTimer)
			return nil
		},

		OnAdminStartNow: func(client *websocket.Client) error {
			log.Printf("Admin %s triggered immediate start", client.GetSession().MartynKey[:8])
			// Skip countdown and play immediately
			app.startPlayCountdown(0) // 0 = play immediately
			return nil
		},

		OnAdminStop: func(client *websocket.Client) error {
			log.Printf("Admin %s stopped playback", client.GetSession().MartynKey[:8])
			// Stop any active countdown
			app.stopCountdown()
			// Stop current playback but keep MPV running
			if err := app.mpv.StopPlayback(); err != nil {
				log.Printf("Warning: failed to stop playback: %v", err)
			}
			// Cancel any pending YouTube download-wait so it can't auto-start the song
			app.cancelYTDownloadWait()
			// Only move the current song to history if it was actually playing.
			// Stopping while idle (holding screen / countdown) must not discard
			// the upcoming song.
			wasIdle := app.isIdle()
			app.setUserPaused(false)
			app.setIdle(true) // Set idle before queue advance to prevent premature "Now Playing"
			if !wasIdle {
				app.queue.Skip()
			}
			// Brief delay to ensure MPV is ready for new content
			time.Sleep(100 * time.Millisecond)
			// Start BGM if enabled, otherwise show holding screen
			bgmS := app.getBGMSettings()
			if bgmS.Enabled && bgmS.URL != "" {
				app.startBGM()
			} else {
				app.showHoldingScreen()
			}
			app.broadcastState()
			return nil
		},

		OnAdminSetName: func(client *websocket.Client, martynKey string, displayName string) error {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				return err
			}
			log.Printf("Admin %s changed name for %s to '%s'",
				client.GetSession().MartynKey[:8], martynKey[:8], displayName)
			if err := app.sessions.AdminSetDisplayName(martynKey, displayName); err != nil {
				return err
			}
			// Update live session if online
			if targetClient := app.hub.FindClientByMartynKey(martynKey); targetClient != nil {
				if targetSess := targetClient.GetSession(); targetSess != nil {
					targetSess.DisplayName = displayName
				}
			}
			app.broadcastState()
			app.broadcastClientList()
			return nil
		},

		OnAdminSetNameLock: func(client *websocket.Client, martynKey string, locked bool) error {
			martynKey, err := app.resolveTargetKey(martynKey)
			if err != nil {
				return err
			}
			log.Printf("Admin %s set name lock for %s to %v",
				client.GetSession().MartynKey[:8], martynKey[:8], locked)
			if err := app.sessions.SetNameLocked(martynKey, locked); err != nil {
				return err
			}
			// Update live session if online
			if targetClient := app.hub.FindClientByMartynKey(martynKey); targetClient != nil {
				if targetSess := targetClient.GetSession(); targetSess != nil {
					targetSess.NameLocked = locked
				}
			}
			app.broadcastState()
			app.broadcastClientList()
			return nil
		},

		OnAdminToggleBGM: func(client *websocket.Client) error {
			// Can only toggle BGM when idle (no song playing) and no countdown
			if !app.isIdle() {
				return fmt.Errorf("cannot toggle BGM while a song is playing")
			}
			if app.countdown.Active {
				return fmt.Errorf("cannot toggle BGM during countdown")
			}

			if app.isBGMActive() {
				log.Printf("Admin %s stopping BGM", client.GetSession().MartynKey[:8])
				app.stopBGM()
			} else {
				bgm := app.getBGMSettings()
				if !bgm.Enabled || bgm.URL == "" {
					return fmt.Errorf("BGM is not configured - set up in Settings")
				}
				log.Printf("Admin %s starting BGM", client.GetSession().MartynKey[:8])
				app.startBGM()
			}
			app.broadcastState()
			return nil
		},

		OnAdminSetMessage: func(client *websocket.Client, message string) error {
			app.holdingMessageMu.Lock()
			app.holdingMessage = message
			app.holdingMessageMu.Unlock()
			log.Printf("Admin %s set holding screen message: %q", client.GetSession().DisplayName, message)

			// Persist to config file
			if err := saveConfigValue(map[string]string{"HOLDING_MESSAGE": message}); err != nil {
				log.Printf("Warning: Failed to save holding message to config: %v", err)
			}

			// Refresh the holding screen to show the new message (only if idle)
			app.updateHoldingScreenIfIdle()
			return nil
		},

		OnClientActivity: func(client *websocket.Client) {
			if sess := client.GetSession(); sess != nil {
				app.sessions.Touch(sess.MartynKey)
			}
		},

		OnClientDisconnect: func(client *websocket.Client) {
			if sess := client.GetSession(); sess != nil {
				app.sessions.SetOnline(sess.MartynKey, false)
				app.broadcastClientList()
			}
		},
	})

	// Queue change callback
	app.queue.OnChange(func() {
		// Any reorder/add/remove may change what plays next — make sure yt-dlp
		// is working on the head of the queue first.
		app.prioritizeDownloads()
		app.broadcastState()
		app.updateTicker()
	})

	// mpv track end callback
	app.mpv.OnTrackEnd(func() {
		log.Println("Track ended - song finished playing")

		// A download-wait goroutine for this song is moot now that it ended
		app.cancelYTDownloadWait()

		// Get the current singer before advancing
		currentSong := app.queue.Current()
		currentSingerKey := ""
		if currentSong != nil {
			currentSingerKey = currentSong.AddedBy
			log.Printf("Song '%s' finished, moving to history", currentSong.Title)
		}

		// Always advance the queue position (moves current song to history)
		app.setIdle(true) // Set idle before queue advance to prevent premature "Now Playing"
		nextSong := app.queue.Skip()

		// No next song — show holding screen / BGM
		if nextSong == nil {
			bgmC := app.getBGMSettings()
			if bgmC.Enabled && bgmC.URL != "" {
				app.startBGM()
			} else {
				log.Println("Queue empty - showing holding screen")
				app.showHoldingScreen()
			}
			app.broadcastState()
			return
		}

		// There IS a next song — behavior depends on playback mode
		config := app.getPlaybackConfig()
		switch config.Mode {
		case models.PlaybackModeAutoplay:
			log.Println("Autoplay mode - starting autoplay delay/countdown")
			app.startAutoplayDelay(currentSingerKey)

		case models.PlaybackModeSinger:
			log.Println("Singer mode - starting countdown (singer can press Start)")
			app.startCountdown(currentSingerKey)

		default: // admin mode
			log.Println("Admin mode - showing holding screen, waiting for admin")
			bgmC := app.getBGMSettings()
			if bgmC.Enabled && bgmC.URL != "" {
				app.startBGM()
			} else {
				app.showHoldingScreen()
			}
			app.broadcastState()
		}
	})

	// mpv state change callback
	app.mpv.OnStateChange(func(state models.PlayerState) {
		app.broadcastState()
	})
}

// getRoomState returns the current room state
func (app *App) getRoomState() models.RoomState {
	playerState, _ := app.mpv.GetState()
	playerState.CurrentSong = app.queue.Current()
	playerState.BGMActive = app.isBGMActive()
	bgm := app.getBGMSettings()
	playerState.BGMEnabled = bgm.Enabled
	playerState.Idle = app.isIdle()
	if playerState.Idle {
		// While idle the current song is "up next", not playing — don't let a
		// stale mpv flag make the frontend render "Now Playing".
		playerState.IsPlaying = false
	}

	// Get countdown state safely
	app.countdownMu.Lock()
	countdownState := app.countdown
	app.countdownMu.Unlock()

	queueState := app.queue.GetState()

	// Enrich YouTube songs with live download status
	if app.ytDownloader != nil {
		for i := range queueState.Songs {
			app.enrichDownloadInfo(&queueState.Songs[i])
		}
		// CurrentSong points into the queue manager's slice — copy before enriching.
		if playerState.CurrentSong != nil {
			cs := *playerState.CurrentSong
			app.enrichDownloadInfo(&cs)
			playerState.CurrentSong = &cs
		}
	}

	return publicRoomState(playerState, queueState, app.sessions.GetActiveSessions(), countdownState, app.getPlaybackConfig())
}

// publicKeyRef maps an internal MartynKey reference (e.g. Song.AddedBy) to its
// PublicID for broadcast. Values that are already PublicIDs pass through.
func publicKeyRef(key string) string {
	if key == "" || models.IsPublicID(key) {
		return key
	}
	return models.PublicIDFor(key)
}

// publicRoomState builds the broadcast-safe RoomState. Internally songs and
// the countdown reference singers by their secret MartynKey; here every such
// reference is replaced with the PublicID and sessions are projected to
// PublicSession, so no client ever receives another client's credential.
// Inputs are copied, never mutated (queue songs are owned by the queue manager).
func publicRoomState(player models.PlayerState, queue models.QueueState, sessions []models.Session, countdown models.CountdownState, playback models.PlaybackConfig) models.RoomState {
	if player.CurrentSong != nil {
		cs := *player.CurrentSong
		cs.AddedBy = publicKeyRef(cs.AddedBy)
		player.CurrentSong = &cs
	}

	songs := make([]models.Song, len(queue.Songs))
	for i, song := range queue.Songs {
		song.AddedBy = publicKeyRef(song.AddedBy)
		songs[i] = song
	}
	queue.Songs = songs

	pub := make([]models.PublicSession, 0, len(sessions))
	for _, sess := range sessions {
		pub = append(pub, sess.Public())
	}

	countdown.NextSingerKey = publicKeyRef(countdown.NextSingerKey)

	return models.RoomState{
		Player:    player,
		Queue:     queue,
		Sessions:  pub,
		Countdown: countdown,
		Playback:  playback,
	}
}

// publicLibrarySongs replaces LastSungBy MartynKeys with PublicIDs before a
// library result set is returned from a public endpoint.
func publicLibrarySongs(songs []models.LibrarySong) []models.LibrarySong {
	for i := range songs {
		songs[i].LastSungBy = publicKeyRef(songs[i].LastSungBy)
	}
	return songs
}

// resolveTargetKey maps a client-supplied user identifier (PublicID or raw
// key) to the raw MartynKey, returning an error if unknown.
func (app *App) resolveTargetKey(idOrKey string) (string, error) {
	key := app.sessions.ResolveKey(idOrKey)
	if key == "" {
		return "", fmt.Errorf("unknown user")
	}
	return key, nil
}

// broadcastState sends the current state to all connected clients
func (app *App) broadcastState() {
	state := app.getRoomState()
	app.hub.BroadcastState(state)
}

// updateTicker updates the scrolling ticker on mpv with upcoming singers
func (app *App) updateTicker() {
	if !app.config.ScrollingTickerEnabled {
		app.mpv.HideTicker()
		return
	}

	// Get upcoming songs (after current position)
	queueState := app.queue.GetState()
	var entries []mpv.TickerEntry

	// Show up to 5 upcoming songs
	maxEntries := 5
	for i := queueState.Position + 1; i < len(queueState.Songs) && len(entries) < maxEntries; i++ {
		song := queueState.Songs[i]

		// Look up singer name from their session
		singerName := "Unknown"
		if sess := app.sessions.Get(song.AddedBy); sess != nil && sess.DisplayName != "" {
			singerName = sess.DisplayName
		}

		entries = append(entries, mpv.TickerEntry{
			SingerName: singerName,
			SongTitle:  song.Title,
		})
	}

	if err := app.mpv.ShowTicker(entries); err != nil {
		log.Printf("Failed to update ticker: %v", err)
	}
}

// broadcastClientList sends the client list to all admin clients
func (app *App) broadcastClientList() {
	// Get connected clients
	clients := app.hub.GetConnectedClients()

	// Create a map of existing clients for quick lookup
	clientMap := make(map[string]*websocket.ClientInfo)
	for i := range clients {
		clientMap[clients[i].PublicID] = &clients[i]
	}

	// Add blocked users to the list
	blockedUsers := app.sessions.GetBlockedUsers()
	for _, bu := range blockedUsers {
		if existing, ok := clientMap[session.PublicIDFor(bu.MartynKey)]; ok {
			// Update existing client with block info
			existing.IsBlocked = true
			existing.BlockReason = bu.Reason
		} else {
			// Add blocked user as offline client
			sess := app.sessions.Get(bu.MartynKey)
			deviceName := ""
			ipAddress := ""
			deviceType := ""
			deviceOS := ""
			deviceBrowser := ""
			var avatarConfig *models.AvatarConfig
			nameLocked := false
			if sess != nil {
				deviceName = sess.DeviceName
				ipAddress = sess.IPAddress
				avatarConfig = sess.AvatarConfig
				nameLocked = sess.NameLocked
				// Parse device info from stored user agent
				if sess.UserAgent != "" {
					deviceInfo := device.ParseUserAgent(sess.UserAgent)
					deviceType = deviceInfo.Type
					deviceOS = deviceInfo.OS
					deviceBrowser = deviceInfo.Browser
				}
			}
			clients = append(clients, websocket.ClientInfo{
				PublicID:      session.PublicIDFor(bu.MartynKey),
				DisplayName:   bu.DisplayName,
				DeviceName:    deviceName,
				DeviceType:    deviceType,
				DeviceOS:      deviceOS,
				DeviceBrowser: deviceBrowser,
				IPAddress:     ipAddress,
				IsAdmin:       false,
				IsOnline:      false,
				IsBlocked:     true,
				BlockReason:   bu.Reason,
				AvatarConfig:  avatarConfig,
				NameLocked:    nameLocked,
			})
		}
	}

	app.hub.BroadcastToAdmins(websocket.MsgClientList, clients)
}

// playCurrentSong starts playing the current song in the queue
// -----------------------------------------------------------------------------
// Playback watchdog
//
// The watchdog runs as a background goroutine and ticks every 5 seconds. On
// each tick it inspects a set of invariants about the playback pipeline; if
// an invariant fails, it applies graduated recovery (soft → hard → nuclear).
// Every event is appended to a bounded ring buffer and surfaced via
// /api/admin/playback-health so the admin UI can show recent history and the
// host can manually trigger recovery actions without restarting the server.
// -----------------------------------------------------------------------------

// logWatchdogEvent appends an event to the ring buffer (keeps last 50).
func (app *App) logWatchdogEvent(kind, action, message string) {
	app.watchdogMu.Lock()
	defer app.watchdogMu.Unlock()
	app.watchdogEvents = append(app.watchdogEvents, WatchdogEvent{
		Time:    time.Now(),
		Kind:    kind,
		Action:  action,
		Message: message,
	})
	if len(app.watchdogEvents) > 50 {
		app.watchdogEvents = app.watchdogEvents[len(app.watchdogEvents)-50:]
	}
	log.Printf("[watchdog] %s (%s): %s", kind, action, message)
}

// recentWatchdogEvents returns a copy of the event ring buffer, newest first.
func (app *App) recentWatchdogEvents() []WatchdogEvent {
	app.watchdogMu.Lock()
	defer app.watchdogMu.Unlock()
	out := make([]WatchdogEvent, len(app.watchdogEvents))
	copy(out, app.watchdogEvents)
	// reverse in-place (newest first)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// startPlaybackWatchdog kicks off the background health goroutine.
func (app *App) startPlaybackWatchdog() {
	ctx, cancel := context.WithCancel(context.Background())
	app.watchdogCancel = cancel
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		// Give the app a moment to settle before the first check
		time.Sleep(5 * time.Second)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				app.checkPlaybackHealth()
			}
		}
	}()
	log.Println("[watchdog] Playback health watchdog started (5s interval)")
}

// evaluateHealth returns the current invariants. Used by both the watchdog
// recovery logic and the /api/admin/playback-health endpoint.
func (app *App) evaluateHealth() []HealthInvariant {
	current := app.queue.Current()
	player, _ := app.mpv.GetState()
	idle := app.isIdle()

	app.countdownMu.Lock()
	cd := app.countdown
	app.countdownMu.Unlock()

	bgm := app.getBGMSettings()
	bgmActive := app.isBGMActive()

	queueState := app.queue.GetState()
	queueEmpty := queueState.Position >= len(queueState.Songs)

	mpvRunning := app.mpv.IsRunning()

	// yt-dlp wait = current song is a YouTube song whose download isn't ready
	ytWaiting := false
	if current != nil && strings.HasPrefix(current.ID, "youtube:") && app.ytDownloader != nil {
		videoID := strings.TrimPrefix(current.ID, "youtube:")
		if st := app.ytDownloader.GetState(videoID); st != nil && (st.Status == ytdl.StatusPending || st.Status == ytdl.StatusDownloading) {
			ytWaiting = true
		}
	}

	invs := []HealthInvariant{}

	invs = append(invs, HealthInvariant{
		Name:   "mpv_running",
		Ok:     mpvRunning,
		Detail: fmt.Sprintf("mpv.IsRunning() = %v", mpvRunning),
	})

	userPaused := app.isUserPaused()
	stallBad := current != nil && !idle && !player.IsPlaying && !cd.Active && !ytWaiting && mpvRunning && !userPaused
	invs = append(invs, HealthInvariant{
		Name: "no_playback_stall",
		Ok:   !stallBad,
		Detail: fmt.Sprintf("current=%v idle=%v playing=%v countdown=%v ytWait=%v userPaused=%v",
			current != nil, idle, player.IsPlaying, cd.Active, ytWaiting, userPaused),
	})

	// Stuck countdown: same seconds value observed for >3 ticks (15s)
	cdStuck := false
	app.watchdogMu.Lock()
	if cd.Active && app.watchdogLastCDActive && cd.SecondsRemaining == app.watchdogLastCDSecs &&
		time.Since(app.watchdogLastCDSeen) > 15*time.Second {
		cdStuck = true
	}
	app.watchdogMu.Unlock()
	invs = append(invs, HealthInvariant{
		Name: "countdown_progressing",
		Ok:   !cdStuck,
		Detail: fmt.Sprintf("countdown.active=%v seconds=%d (stuck>%v?)",
			cd.Active, cd.SecondsRemaining, 15*time.Second),
	})

	bgmShouldBePlaying := bgm.Enabled && bgm.URL != "" && idle && !cd.Active && !player.IsPlaying
	bgmBad := bgmShouldBePlaying && !bgmActive
	invs = append(invs, HealthInvariant{
		Name:   "bgm_matches_state",
		Ok:     !bgmBad,
		Detail: fmt.Sprintf("configured=%v active=%v shouldPlay=%v", bgm.Enabled && bgm.URL != "", bgmActive, bgmShouldBePlaying),
	})

	idleMismatch := queueEmpty && !idle && !ytWaiting
	invs = append(invs, HealthInvariant{
		Name:   "idle_matches_queue",
		Ok:     !idleMismatch,
		Detail: fmt.Sprintf("queueEmpty=%v idle=%v", queueEmpty, idle),
	})

	// LoadFile "succeeded" but time-pos never leaves 0: mpv accepted the file
	// yet is not rendering (seen with half-written yt-dlp output). Counted per
	// watchdog tick in checkPlaybackHealth; 3 consecutive ticks = 15s.
	app.watchdogMu.Lock()
	zeroTicks := app.watchdogZeroPosTicks
	app.watchdogMu.Unlock()
	invs = append(invs, HealthInvariant{
		Name: "playback_progressing",
		Ok:   zeroTicks < 3,
		Detail: fmt.Sprintf("position=%.1f zeroPosTicks=%d (limit 3) current=%v idle=%v ytWait=%v",
			player.Position, zeroTicks, current != nil, idle, ytWaiting),
	})

	return invs
}

// playbackShouldBeProgressing reports whether a song is expected to be
// advancing right now: current song, not idle, not paused by the user, no
// countdown, mpv up, and not waiting on a yt-dlp download.
func (app *App) playbackShouldBeProgressing() bool {
	current := app.queue.Current()
	if current == nil || app.isIdle() || app.isUserPaused() || !app.mpv.IsRunning() {
		return false
	}
	app.countdownMu.Lock()
	cdActive := app.countdown.Active
	app.countdownMu.Unlock()
	if cdActive {
		return false
	}
	if strings.HasPrefix(current.ID, "youtube:") && app.ytDownloader != nil {
		if st := app.ytDownloader.GetState(strings.TrimPrefix(current.ID, "youtube:")); st != nil &&
			(st.Status == ytdl.StatusPending || st.Status == ytdl.StatusDownloading) {
			return false // yt download wait — not a playback problem
		}
	}
	return true
}

// checkPlaybackHealth is the watchdog's per-tick evaluation + recovery.
func (app *App) checkPlaybackHealth() {
	// Update stuck-countdown tracking at the top, so evaluateHealth sees the
	// current snapshot when it runs.
	app.countdownMu.Lock()
	cd := app.countdown
	app.countdownMu.Unlock()
	app.watchdogMu.Lock()
	if cd.Active && (!app.watchdogLastCDActive || cd.SecondsRemaining != app.watchdogLastCDSecs) {
		app.watchdogLastCDSecs = cd.SecondsRemaining
		app.watchdogLastCDSeen = time.Now()
	}
	app.watchdogLastCDActive = cd.Active
	app.watchdogMu.Unlock()

	// Track "time-pos stuck at 0 while a song should be playing" across ticks.
	if app.playbackShouldBeProgressing() {
		player, _ := app.mpv.GetState()
		app.watchdogMu.Lock()
		if player.Position == 0 {
			app.watchdogZeroPosTicks++
		} else {
			app.watchdogZeroPosTicks = 0
		}
		app.watchdogMu.Unlock()
	} else {
		app.watchdogMu.Lock()
		app.watchdogZeroPosTicks = 0
		app.watchdogMu.Unlock()
	}

	// Recovery: walk invariants, handle the first failure. Handling one per tick
	// prevents cascade effects (e.g. restarting mpv and immediately declaring
	// "no playback" on the same pass).
	for _, inv := range app.evaluateHealth() {
		if inv.Ok {
			if inv.Name == "no_playback_stall" {
				app.watchdogMu.Lock()
				app.watchdogStallSeen = false
				app.watchdogMu.Unlock()
			}
			continue
		}
		switch inv.Name {
		case "mpv_running":
			app.logWatchdogEvent("mpv_down", "hard", "mpv is not running — restarting")
			if err := app.mpv.Restart(); err != nil {
				app.logWatchdogEvent("mpv_restart_failed", "nuclear", err.Error())
				return
			}
			// If we had a song playing, re-kick it after restart.
			if app.queue.Current() != nil && !app.isIdle() {
				go app.playCurrentSong()
			} else {
				app.ensureBGMPlaying()
				app.showHoldingScreen()
			}
			return

		case "no_playback_stall":
			// The common case is "song loaded while mpv was paused at 0:00", so
			// just unpause first. Only reload if the position still hasn't moved
			// by the next check.
			player, _ := app.mpv.GetState()
			app.watchdogMu.Lock()
			stuck := app.watchdogStallSeen && player.Position == app.watchdogStallPos
			app.watchdogStallSeen = true
			app.watchdogStallPos = player.Position
			if stuck {
				app.watchdogStallSeen = false
			}
			app.watchdogMu.Unlock()

			if !stuck {
				app.logWatchdogEvent("playback_stalled", "soft", "current song set but nothing playing — unpausing mpv")
				if err := app.mpv.Play(); err != nil {
					log.Printf("watchdog: unpause failed: %v", err)
				}
				return
			}
			app.logWatchdogEvent("playback_stalled", "hard", "still stalled after unpause and position not advancing — re-invoking playCurrentSong")
			go app.playCurrentSong()
			return

		case "playback_progressing":
			// Soft first (3rd zero tick): the usual cause is a paused-at-0 load.
			// Hard on the following tick: position still 0 after unpause → reload.
			app.watchdogMu.Lock()
			ticks := app.watchdogZeroPosTicks
			if ticks > 3 {
				app.watchdogZeroPosTicks = 0
			}
			app.watchdogMu.Unlock()
			if ticks <= 3 {
				app.logWatchdogEvent("playback_not_progressing", "soft", "song loaded but time-pos stuck at 0 for 15s — unpausing mpv")
				if err := app.mpv.Play(); err != nil {
					log.Printf("watchdog: unpause failed: %v", err)
				}
				return
			}
			app.logWatchdogEvent("playback_not_progressing", "hard", "time-pos still 0 after unpause — re-invoking playCurrentSong")
			go app.playCurrentSong()
			return

		case "countdown_progressing":
			app.logWatchdogEvent("countdown_stuck", "hard", "countdown seconds not decrementing — cancelling and advancing")
			app.countdownMu.Lock()
			app.cancelCountdownLocked()
			app.countdown.Active = false
			app.countdownMu.Unlock()
			go app.playNextSongNow()
			return

		case "bgm_matches_state":
			app.logWatchdogEvent("bgm_silent", "soft", "holding screen active but BGM isn't playing — starting BGM")
			app.ensureBGMPlaying()
			return

		case "idle_matches_queue":
			app.logWatchdogEvent("idle_mismatch", "soft", "queue empty but player not idle — resetting to holding screen")
			app.setIdle(true)
			app.ensureBGMPlaying()
			app.showHoldingScreen()
			app.broadcastState()
			return
		}
	}
}

// recoverPlayback performs an admin-requested recovery action and returns a
// short description of what happened.
func (app *App) recoverPlayback(action string) (string, error) {
	switch action {
	case "kick":
		app.logWatchdogEvent("admin_kick", "soft", "admin requested kick-playback")
		go app.playCurrentSong()
		return "kicked playback", nil
	case "restart-mpv":
		app.logWatchdogEvent("admin_restart_mpv", "hard", "admin requested mpv restart")
		if err := app.mpv.Restart(); err != nil {
			return "", err
		}
		if app.queue.Current() != nil && !app.isIdle() {
			go app.playCurrentSong()
			return "mpv restarted, re-kicking current song", nil
		}
		app.showHoldingScreen()
		app.ensureBGMPlaying()
		return "mpv restarted", nil
	case "nuclear":
		app.logWatchdogEvent("admin_nuclear_reset", "nuclear", "admin requested nuclear reset")
		// Cancel any pending download-wait
		app.cancelYTDownloadWait()
		// Cancel any countdown
		app.countdownMu.Lock()
		app.cancelCountdownLocked()
		app.countdown.Active = false
		app.countdownMu.Unlock()
		// Skip the current song (if stuck) so we land on the next one or empty
		app.queue.Skip()
		// Stop any mpv playback and restart
		_ = app.mpv.StopPlayback()
		app.setIdle(true)
		app.showHoldingScreen()
		app.ensureBGMPlaying()
		app.broadcastState()
		return "nuclear reset applied (cleared countdown, skipped current song, reset to holding screen)", nil
	default:
		return "", fmt.Errorf("unknown action: %s", action)
	}
}

// ensureBGMPlaying starts BGM if it is configured + enabled and not already
// playing. Safe to call from any "show holding screen" code path — it's the
// one-stop way to say "there should be music right now if the user wants it".
func (app *App) ensureBGMPlaying() {
	if app.isBGMActive() {
		return
	}
	bgm := app.getBGMSettings()
	if !bgm.Enabled || bgm.URL == "" {
		return
	}
	app.startBGM()
}

// startBGM starts background music playback with holding screen visible
func (app *App) startBGM() {
	bgm := app.getBGMSettings()
	if !bgm.Enabled || bgm.URL == "" {
		log.Println("[BGM] Cannot start - not enabled or no URL configured")
		return
	}

	log.Printf("Starting BGM: %s (volume: %.0f)", bgm.URL, bgm.Volume)

	// Mark as idle (no song playing)
	app.setIdle(true)

	// Generate the holding screen image
	imagePath := app.generateHoldingScreenImage()
	if imagePath == "" {
		log.Println("[BGM] Failed to generate holding screen, cannot start BGM")
		return
	}

	// Load BGM with holding screen image (includes fade-in)
	if err := app.mpv.LoadBGMWithImage(imagePath, bgm.URL, bgm.Volume); err != nil {
		log.Printf("Failed to load BGM with image: %v", err)
		app.setBGMActive(false)
		// Show holding screen on failure
		app.showHoldingScreen()
		return
	}

	app.setBGMActive(true)
	app.broadcastState()
}

// stopBGM stops background music playback with fade-out
// It broadcasts state to notify all clients (including admin UI) that BGM stopped
func (app *App) stopBGM() {
	if !app.isBGMActive() {
		return
	}

	log.Println("Stopping BGM with fade-out")

	// Short fade-out (800ms) — long enough to avoid a jarring cut, short
	// enough that the karaoke song feels like it starts promptly when BGM
	// hands off to it.
	if err := app.mpv.StopBGMWithFade(800 * time.Millisecond); err != nil {
		log.Printf("Failed to stop BGM audio: %v", err)
	}

	app.setBGMActive(false)

	// Broadcast state to notify clients that BGM stopped
	app.broadcastState()

	// Show holding screen after stopping BGM (if we're still idle)
	if app.isIdle() {
		app.showHoldingScreen()
	}
}

// generateHoldingScreenImage creates and returns the path to the holding screen image
func (app *App) generateHoldingScreenImage() string {
	if app.holdingScreen == nil {
		return ""
	}

	// Get connection URL
	connectURL := app.autoDetectConnectURL()

	// Check for next song in queue
	var nextUp *holdingscreen.NextUpInfo
	queueState := app.queue.GetState()

	// Read countdown seconds if active
	app.countdownMu.Lock()
	countdownSecs := 0
	if app.countdown.Active {
		countdownSecs = app.countdown.SecondsRemaining
	}
	app.countdownMu.Unlock()

	// Only show "next up" if there's actually an upcoming song
	if queueState.Position < len(queueState.Songs) {
		nextSong := queueState.Songs[queueState.Position]
		singer := app.sessions.Get(nextSong.AddedBy)

		nextUp = &holdingscreen.NextUpInfo{
			SongTitle:        nextSong.Title,
			SongArtist:       nextSong.Artist,
			SingerName:       "Unknown",
			WaitingForHost:   app.getPlaybackConfig().Mode == models.PlaybackModeAdmin,
			CountdownSeconds: countdownSecs,
		}
		if singer != nil {
			nextUp.SingerName = singer.DisplayName
			nextUp.AvatarConfig = singer.AvatarConfig
		}
	}

	// Get the admin message if set
	app.holdingMessageMu.RLock()
	message := app.holdingMessage
	app.holdingMessageMu.RUnlock()

	// Generate the holding screen
	imagePath, err := app.holdingScreen.Generate(connectURL, nextUp, message)
	if err != nil {
		log.Printf("Failed to generate holding screen: %v", err)
		return ""
	}

	return imagePath
}

// showHoldingScreen displays the holding screen with QR code and next-up info
// If BGM is currently active, it reloads the image while preserving audio
func (app *App) showHoldingScreen() {
	if app.holdingScreen == nil {
		return
	}

	// Mark as idle (not playing a song)
	app.setIdle(true)

	// Get connection URL
	connectURL := app.autoDetectConnectURL()

	// Check for next song in queue
	var nextUp *holdingscreen.NextUpInfo
	queueState := app.queue.GetState()

	// Read countdown seconds if active
	app.countdownMu.Lock()
	countdownSecs := 0
	if app.countdown.Active {
		countdownSecs = app.countdown.SecondsRemaining
	}
	app.countdownMu.Unlock()

	// Only show "next up" if there's actually an upcoming song
	// (position must be within bounds - not exhausted/in history)
	if queueState.Position < len(queueState.Songs) {
		nextSong := queueState.Songs[queueState.Position]
		singer := app.sessions.Get(nextSong.AddedBy)

		nextUp = &holdingscreen.NextUpInfo{
			SongTitle:        nextSong.Title,
			SongArtist:       nextSong.Artist,
			SingerName:       "Unknown",
			WaitingForHost:   app.getPlaybackConfig().Mode == models.PlaybackModeAdmin,
			CountdownSeconds: countdownSecs,
		}
		if singer != nil {
			nextUp.SingerName = singer.DisplayName
			nextUp.AvatarConfig = singer.AvatarConfig
		}
	}

	// Get the admin message if set
	app.holdingMessageMu.RLock()
	message := app.holdingMessage
	app.holdingMessageMu.RUnlock()

	// Generate the holding screen image
	imagePath, err := app.holdingScreen.Generate(connectURL, nextUp, message)
	if err != nil {
		log.Printf("Failed to generate holding screen: %v", err)
		return
	}

	// A song may have started (e.g. admin "Start Now") while we were generating
	// the image — never replace live playback with the holding screen.
	if !app.isIdle() {
		log.Println("showHoldingScreen: song started during generation — not replacing playback")
		return
	}

	// If BGM is active, update just the image while keeping audio playing
	if app.isBGMActive() {
		if err := app.mpv.UpdateBGMImage(imagePath); err != nil {
			log.Printf("Failed to update BGM image: %v", err)
		} else {
			log.Println("Holding screen updated while BGM playing")
		}
		return
	}

	if err := app.mpv.LoadImage(imagePath); err != nil {
		log.Printf("Failed to load holding screen: %v", err)
		return
	}

	log.Println("Holding screen displayed")
}

// updateHoldingScreenIfIdle refreshes the holding screen if no song is currently playing
func (app *App) updateHoldingScreenIfIdle() {
	if app.isIdle() {
		app.showHoldingScreen()
	}
}

// cancelCountdownLocked cancels any running countdown or autoplay delay goroutine.
// Must be called with countdownMu held.
func (app *App) cancelCountdownLocked() {
	if app.countdownTicker != nil {
		app.countdownTicker.Stop()
		app.countdownTicker = nil
	}
	if app.countdownCancel != nil {
		app.countdownCancel() // idempotent — safe to call multiple times
		app.countdownCancel = nil
	}
	if app.autoplayDelayCancel != nil {
		app.autoplayDelayCancel()
		app.autoplayDelayCancel = nil
	}
	// A cancelled countdown must never linger as "active" — tick goroutines
	// check this flag to exit, and the frontend renders it.
	app.countdown.Active = false
}

// startCountdown starts the inter-song countdown using the configured timer.
// All modes auto-play when countdown reaches 0.
// In singer mode, the singer can press Start to skip the remaining countdown.
func (app *App) startCountdown(currentSingerKey string) {
	config := app.getPlaybackConfig()
	seconds := config.CountdownTimer
	if seconds <= 0 {
		seconds = 10
	}

	app.countdownMu.Lock()

	// Stop any existing countdown or delay
	app.cancelCountdownLocked()

	// Get the next song
	nextSong := app.queue.Current()
	if nextSong == nil {
		log.Println("startCountdown: no next song")
		app.countdownMu.Unlock()
		return
	}

	// Initialize countdown state
	app.countdown = models.CountdownState{
		Active:           true,
		SecondsRemaining: seconds,
		NextSongID:       nextSong.ID,
		NextSingerKey:    nextSong.AddedBy,
	}

	// Create ticker and cancellable context
	app.countdownTicker = time.NewTicker(1 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	app.countdownCancel = cancel

	log.Printf("Starting %d-second countdown for next song (mode: %s)", seconds, config.Mode)

	// Capture ticker locally before releasing mutex — stopCountdown() can nil the field
	ticker := app.countdownTicker

	// Unlock BEFORE calling broadcastState to avoid deadlock
	app.countdownMu.Unlock()

	// Show holding screen with next up info, and keep BGM playing underneath
	// so the crowd has a musical backdrop during the transition — silence
	// between songs is the enemy of momentum at a home karaoke night.
	app.ensureBGMPlaying()
	app.showHoldingScreen()
	app.broadcastState()

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				app.countdownMu.Lock()
				if !app.countdown.Active {
					app.countdownMu.Unlock()
					return
				}

				app.countdown.SecondsRemaining--

				if app.countdown.SecondsRemaining <= 0 {
					// Countdown finished — auto-play in all modes
					log.Println("Countdown finished - auto-playing next song")
					app.countdown.Active = false
					app.countdownMu.Unlock()
					app.playNextSongNow()
					return
				}

				app.countdownMu.Unlock()
				// Update holding screen with new countdown number, then broadcast.
				// Bail if this countdown was cancelled meanwhile (e.g. "Start Now")
				// so a late tick can't replace the song that just started.
				if ctx.Err() != nil {
					return
				}
				app.updateHoldingScreenIfIdle()
				app.broadcastState()
			}
		}
	}()
}

// startAutoplayDelay waits for the configured autoplay delay, then starts the countdown.
// Shows holding screen during the delay period.
func (app *App) startAutoplayDelay(currentSingerKey string) {
	config := app.getPlaybackConfig()
	delay := config.AutoplayDelay
	if delay <= 0 {
		app.startCountdown(currentSingerKey)
		return
	}

	log.Printf("Autoplay delay: waiting %d seconds before countdown", delay)

	// Show holding screen during delay, with BGM underneath.
	app.ensureBGMPlaying()
	app.showHoldingScreen()
	app.broadcastState()

	ctx, cancel := context.WithCancel(context.Background())
	app.countdownMu.Lock()
	app.autoplayDelayCancel = cancel
	app.countdownMu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(delay) * time.Second):
			app.startCountdown(currentSingerKey)
		}
	}()
}

// startPlayCountdown starts a countdown before playing (admin-initiated)
// This gives the singer time to get ready before the song starts
func (app *App) startPlayCountdown(seconds int) {
	log.Printf("[DEBUG] startPlayCountdown called with %d seconds", seconds)

	// Check if MPV is running, restart if not
	if !app.mpv.IsRunning() {
		log.Println("[DEBUG] MPV not running - restarting before countdown")
		if err := app.mpv.Restart(); err != nil {
			log.Printf("[DEBUG] Failed to restart MPV: %v", err)
			return
		}
		log.Println("[DEBUG] MPV restarted successfully")
	} else {
		log.Println("[DEBUG] MPV is running")
	}

	// BGM continues to play during the countdown window and is faded out by
	// playCurrentSong when the song actually starts — keeps the room musical
	// right up to the moment the karaoke track kicks in.
	app.ensureBGMPlaying()

	app.countdownMu.Lock()
	log.Println("[DEBUG] Acquired countdown mutex")

	// Stop any existing countdown
	app.cancelCountdownLocked()

	// Get the next song
	nextSong := app.queue.Current()
	if nextSong == nil {
		log.Println("[DEBUG] startPlayCountdown: NO SONG IN QUEUE - aborting")
		app.countdownMu.Unlock()
		return
	}
	log.Printf("[DEBUG] Next song: '%s' by '%s' (ID: %s)", nextSong.Title, nextSong.Artist, nextSong.ID)

	// If seconds is 0, skip countdown and play immediately
	if seconds <= 0 {
		log.Println("[DEBUG] Immediate start requested (0 seconds) - playing now")
		app.countdownMu.Unlock()
		app.playNextSongNow()
		return
	}

	// Initialize countdown state
	app.countdown = models.CountdownState{
		Active:           true,
		SecondsRemaining: seconds,
		NextSongID:       nextSong.ID,
		NextSingerKey:    nextSong.AddedBy,
	}
	log.Printf("[DEBUG] Countdown state set: Active=%v, Seconds=%d", app.countdown.Active, app.countdown.SecondsRemaining)

	// Create ticker and cancellable context
	app.countdownTicker = time.NewTicker(1 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	app.countdownCancel = cancel

	log.Printf("[DEBUG] Starting %d-second play countdown - ticker created", seconds)

	// Capture ticker locally before releasing mutex — stopCountdown() can nil the field
	ticker := app.countdownTicker

	// Unlock BEFORE calling broadcastState to avoid deadlock
	app.countdownMu.Unlock()
	log.Println("[DEBUG] Released countdown mutex")

	// Show holding screen with next up info and countdown
	log.Println("[DEBUG] Calling showHoldingScreen")
	app.showHoldingScreen()
	log.Println("[DEBUG] Calling broadcastState")
	app.broadcastState()
	log.Println("[DEBUG] Countdown setup complete, goroutine starting")

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				app.countdownMu.Lock()
				if !app.countdown.Active {
					app.countdownMu.Unlock()
					return
				}

				app.countdown.SecondsRemaining--

				if app.countdown.SecondsRemaining <= 0 {
					// Countdown finished - start playing
					log.Println("Play countdown finished - starting song")
					app.countdown.Active = false
					app.countdownMu.Unlock()
					app.playNextSongNow()
					return
				}

				app.countdownMu.Unlock()
				// Update holding screen with new countdown number, then broadcast.
				// Bail if this countdown was cancelled meanwhile (e.g. "Start Now")
				// so a late tick can't replace the song that just started.
				if ctx.Err() != nil {
					return
				}
				app.updateHoldingScreenIfIdle()
				app.broadcastState()
			}
		}
	}()
}

// stopCountdown stops the countdown without playing
func (app *App) stopCountdown() {
	app.countdownMu.Lock()
	defer app.countdownMu.Unlock()

	app.cancelCountdownLocked()
	app.countdown = models.CountdownState{}
}

// playNextSongNow plays the next song immediately (admin action or auto-play)
func (app *App) playNextSongNow() {
	app.countdownMu.Lock()
	app.cancelCountdownLocked()
	app.countdown = models.CountdownState{}
	app.countdownMu.Unlock()

	// Play the current song in queue
	app.playCurrentSong()
	app.broadcastState()
}

// prefetchUpcomingDownloads kicks off yt-dlp downloads for the next n YouTube
// songs after the current position. StartDownload is a no-op if the song is
// already downloading, pending, or cached — so calling it repeatedly is safe.
func (app *App) prefetchUpcomingDownloads(n int) {
	if app.ytDownloader == nil || n <= 0 {
		return
	}
	qs := app.queue.GetState()
	started := 0
	for i := qs.Position + 1; i < len(qs.Songs) && started < n; i++ {
		s := qs.Songs[i]
		if !strings.HasPrefix(s.ID, "youtube:") {
			continue
		}
		videoID := strings.TrimPrefix(s.ID, "youtube:")
		app.ytDownloader.StartDownload(videoID)
		started++
	}
	app.prioritizeDownloads()
}

// prioritizeDownloads tells the yt-dlp scheduler to work on the current and
// next YouTube songs ahead of anything else queued. Safe to call often; it is
// a no-op when there is no downloader or no YouTube songs at the head.
func (app *App) prioritizeDownloads() {
	if app.ytDownloader == nil {
		return
	}
	qs := app.queue.GetState()
	ids := make([]string, 0, 2)
	for i := qs.Position; i < len(qs.Songs) && len(ids) < 2; i++ {
		if i < 0 {
			continue
		}
		if strings.HasPrefix(qs.Songs[i].ID, "youtube:") {
			ids = append(ids, strings.TrimPrefix(qs.Songs[i].ID, "youtube:"))
		}
	}
	if len(ids) > 0 {
		app.ytDownloader.Prioritize(ids...)
	}
}

// activeQueueSongIDs returns the IDs of the current song and everything after
// it (i.e. the entries that still have a download worth keeping alive).
func (app *App) activeQueueSongIDs() []string {
	qs := app.queue.GetState()
	ids := make([]string, 0, len(qs.Songs))
	start := qs.Position
	if start < 0 {
		start = 0
	}
	for i := start; i < len(qs.Songs); i++ {
		ids = append(ids, qs.Songs[i].ID)
	}
	return ids
}

// cancelOrphanedDownload cancels the yt-dlp download for a YouTube song that
// was just removed/skipped/cleared, unless another current-or-upcoming queue
// entry still references the same video (the same track queued twice).
func (app *App) cancelOrphanedDownload(songID string) {
	if app.ytDownloader == nil || !strings.HasPrefix(songID, "youtube:") {
		return
	}
	for _, id := range app.activeQueueSongIDs() {
		if id == songID {
			return // still wanted
		}
	}
	videoID := strings.TrimPrefix(songID, "youtube:")
	log.Printf("Cancelling yt-dlp download for %s (no longer in queue)", videoID)
	app.ytDownloader.Cancel(videoID)
}

// enrichDownloadInfo copies live yt-dlp state onto a YouTube queue entry.
func (app *App) enrichDownloadInfo(s *models.Song) {
	if app.ytDownloader == nil || !strings.HasPrefix(s.ID, "youtube:") {
		return
	}
	state := app.ytDownloader.GetState(strings.TrimPrefix(s.ID, "youtube:"))
	if state == nil {
		// Not tracked (cancelled/unknown): clear anything a previous
		// enrichment left behind so skipped songs don't show a frozen progress.
		s.DownloadStatus, s.DownloadProgress, s.DownloadPhase, s.DownloadETA, s.DownloadError = "", 0, "", 0, ""
		return
	}
	s.DownloadStatus = string(state.Status)
	s.DownloadProgress = state.Progress
	s.DownloadPhase = string(state.Phase)
	s.DownloadETA = state.ETASeconds
	s.DownloadError = state.Error
}

// cancelYTDownloadWait stops the download-wait goroutine (if any) so that a
// download finishing later cannot auto-start a song that has since been
// skipped, removed, cleared, stopped or finished.
func (app *App) cancelYTDownloadWait() {
	app.ytDownloadCancelMu.Lock()
	cancel := app.ytDownloadCancel
	app.ytDownloadCancel = nil
	app.ytDownloadCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// setYTDownloadWait registers a new download-wait cancel func, cancelling any
// previous one.
func (app *App) setYTDownloadWait(cancel func()) {
	app.ytDownloadCancelMu.Lock()
	prev := app.ytDownloadCancel
	app.ytDownloadCancel = cancel
	app.ytDownloadCancelMu.Unlock()
	if prev != nil {
		prev()
	}
}

// ytDownloadWaitActive reports whether a download-wait goroutine is registered.
func (app *App) ytDownloadWaitActive() bool {
	app.ytDownloadCancelMu.Lock()
	defer app.ytDownloadCancelMu.Unlock()
	return app.ytDownloadCancel != nil
}

func (app *App) playCurrentSong() {
	// Cancel any outstanding YouTube download-wait goroutine
	app.cancelYTDownloadWait()

	// Stop BGM if active
	app.stopBGM()

	// Ensure mpv is running — restart if it crashed or was killed
	if !app.mpv.IsRunning() {
		log.Println("playCurrentSong: mpv not running, restarting...")
		if err := app.mpv.Start(); err != nil {
			log.Printf("playCurrentSong: failed to restart mpv: %v", err)
			return
		}
		log.Println("playCurrentSong: mpv restarted successfully")
	}

	// Mark as not idle (playing a song)
	app.setIdle(false)
	app.setUserPaused(false)

	song := app.queue.Current()
	if song == nil {
		log.Println("playCurrentSong: no current song in queue")
		return
	}

	// Kick off downloads for the next couple of upcoming YouTube songs so they
	// are (likely) ready by the time the queue advances — eliminates the
	// "stall at song transition" problem for typical party queues.
	app.prefetchUpcomingDownloads(2)

	// Handle YouTube songs: wait for download if not ready
	if strings.HasPrefix(song.ID, "youtube:") && app.ytDownloader != nil {
		videoID := strings.TrimPrefix(song.ID, "youtube:")

		// Use cached file only if it actually still exists on disk. The
		// downloader's in-memory state can think a file is ready when the user
		// has cleared the cache dir manually.
		fp := app.ytDownloader.GetFilePath(videoID)
		if fp != "" {
			if _, err := os.Stat(fp); err != nil {
				log.Printf("Cached YouTube file missing for %s (%s): %v — re-downloading", videoID, fp, err)
				// Drop the stale Ready state so StartDownload below actually re-downloads
				// (otherwise GetFilePath keeps returning the missing path forever).
				app.ytDownloader.Invalidate(videoID)
				fp = ""
			}
		}

		if fp != "" {
			// Already downloaded — update the song's VideoURL
			song.VideoURL = fp
			app.queue.UpdateVideoURL(song.ID, fp)
		} else {
			// Check download state
			state := app.ytDownloader.GetState(videoID)
			if state != nil && state.Status == ytdl.StatusFailed {
				log.Printf("YouTube download failed for %s: %s", videoID, state.Error)
				app.handleSongLoadError(song)
				return
			}

			// Still downloading (or pending) — show holding screen and poll.
			// Keep BGM playing so the wait is obviously-working rather than a
			// silent hang.
			log.Printf("Waiting for YouTube download: %s", videoID)
			app.setIdle(true)
			app.ensureBGMPlaying()
			app.showHoldingScreen()
			app.broadcastState()

			// Ensure download is started and at the front of the scheduler
			app.ytDownloader.StartDownload(videoID)
			app.prioritizeDownloads()

			// Register this wait (cancels any previous download-wait goroutine)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			app.setYTDownloadWait(cancel)
			waitStart := time.Now()
			waitingSongID := song.ID
			waitingSong := *song // snapshot: the queue slice may be mutated while we wait

			// stillCurrent reports whether the song we're waiting on is still the
			// queue head. If it was skipped/removed/cleared while downloading, the
			// wait must not start it (or skip whatever replaced it).
			stillCurrent := func() bool {
				cur := app.queue.Current()
				if cur == nil || cur.ID != waitingSongID {
					log.Printf("YouTube download-wait for %s: song no longer current — ignoring", videoID)
					return false
				}
				return true
			}

			go func() {
				defer cancel()
				ticker := time.NewTicker(500 * time.Millisecond)
				defer ticker.Stop()

				for {
					select {
					case <-ctx.Done():
						if ctx.Err() == context.DeadlineExceeded && stillCurrent() {
							log.Printf("YouTube download timed out for %s", videoID)
							app.handleSongLoadErrorReason(&waitingSong, "download timed out after 10 minutes")
							app.broadcastState()
						}
						// If cancelled (not timed out), another action took over — just exit silently
						return
					case <-ticker.C:
						if fp := app.ytDownloader.GetFilePath(videoID); fp != "" {
							if _, err := os.Stat(fp); err != nil {
								log.Printf("YouTube file for %s reported ready but missing (%s): %v — re-downloading", videoID, fp, err)
								app.ytDownloader.Invalidate(videoID)
								app.ytDownloader.StartDownload(videoID)
								continue
							}
							if !stillCurrent() {
								return
							}
							app.queue.UpdateVideoURL(waitingSongID, fp)
							app.setIdle(false)
							app.playCurrentSong()
							app.broadcastState()
							return
						}
						st := app.ytDownloader.GetState(videoID)
						if st != nil && st.Status == ytdl.StatusFailed {
							log.Printf("YouTube download failed for %s: %s", videoID, st.Error)
							if stillCurrent() {
								app.handleSongLoadError(&waitingSong)
								app.broadcastState()
							}
							return
						}
						// Fail fast if yt-dlp never transitioned out of pending — usually
						// means the binary crashed, is missing, or was rate-limited.
						// Time spent merely waiting for a scheduler slot (PhaseQueued,
						// behind the max-concurrent limit) does not count: the clock
						// restarts when the job actually gets a slot.
						if st != nil && st.Phase == ytdl.PhaseQueued {
							waitStart = time.Now()
						}
						if st != nil && st.Status == ytdl.StatusPending && time.Since(waitStart) > 15*time.Second {
							log.Printf("YouTube download stuck pending for %s (yt-dlp not progressing) — skipping", videoID)
							if stillCurrent() {
								app.handleSongLoadErrorReason(&waitingSong, "yt-dlp did not start downloading (is it installed and up to date?)")
								app.broadcastState()
							}
							return
						}
						// Periodic state rebroadcast so the frontend sees progress updates
						// while waiting on the holding screen.
						app.broadcastState()
					}
				}
			}()
			return
		}
	}

	log.Printf("Playing: '%s' by '%s' (file: %s)", song.Title, song.Artist, song.VideoURL)

	// Get singer's display name for overlay
	singerName := "Unknown"
	if singer := app.sessions.Get(song.AddedBy); singer != nil {
		singerName = singer.DisplayName
		// Save current singer's avatar to PNG file for external use
		if singer.AvatarConfig != nil {
			if avatarPath, err := app.holdingScreen.SaveCurrentSingerAvatar(singer.AvatarConfig); err != nil {
				log.Printf("Failed to save singer avatar: %v", err)
			} else if avatarPath != "" {
				log.Printf("Saved current singer avatar to: %s", avatarPath)
			}
		}
	}

	// Fallback: if VideoURL is a .cdg file but CDGPath/AudioPath are empty
	// (e.g. loaded from old queue DB without these columns), look up the library
	if song.CDGPath == "" && strings.HasSuffix(strings.ToLower(song.VideoURL), ".cdg") {
		if libSong, err := app.library.GetSong(song.ID); err == nil {
			song.CDGPath = libSong.CDGPath
			song.AudioPath = libSong.AudioPath
			log.Printf("CDG fallback: resolved cdg=%s, audio=%s from library", song.CDGPath, song.AudioPath)
		}
	}

	// Check for CDG+Audio pair first
	if song.CDGPath != "" && song.AudioPath != "" {
		log.Printf("Using CDG+Audio: cdg=%s, audio=%s", song.CDGPath, song.AudioPath)
		if err := app.mpv.LoadCDG(song.CDGPath, song.AudioPath); err != nil {
			log.Printf("Failed to load CDG '%s': %v", song.CDGPath, err)
			app.handleSongLoadErrorReason(song, err.Error())
		} else {
			app.showSingerOverlay(singerName, song.Title)
		}
		return
	}

	// If stems are available, use vocal mixing
	if song.InstrPath != "" && song.VocalPath != "" {
		gain := models.VocalGainMap[song.VocalAssist]
		log.Printf("Using vocal mix: instr=%s, vocal=%s, gain=%.2f", song.InstrPath, song.VocalPath, gain)
		if err := app.mpv.SetVocalMix(song.InstrPath, song.VocalPath, gain); err != nil {
			log.Printf("Failed to set vocal mix: %v", err)
			app.handleSongLoadErrorReason(song, err.Error())
		} else {
			app.showSingerOverlay(singerName, song.Title)
		}
		return
	}

	// Play original video/audio
	app.mpv.SetPlayingSong(true) // Mark as song playback for end detection
	if err := app.mpv.LoadFile(song.VideoURL); err != nil {
		log.Printf("Failed to load file '%s': %v", song.VideoURL, err)
		app.handleSongLoadErrorReason(song, err.Error())
	} else {
		app.mpv.StartPlaybackMonitor() // Start monitoring for song end
		app.showSingerOverlay(singerName, song.Title)
	}
}

// handleSongLoadError handles recovery when a song fails to load
// It advances to the next song or shows the holding screen if queue is empty
func (app *App) handleSongLoadError(failedSong *models.Song) {
	reason := ""
	if app.ytDownloader != nil && strings.HasPrefix(failedSong.ID, "youtube:") {
		if st := app.ytDownloader.GetState(strings.TrimPrefix(failedSong.ID, "youtube:")); st != nil && st.Error != "" {
			reason = st.Error
		}
	}
	app.handleSongLoadErrorReason(failedSong, reason)
}

// handleSongLoadErrorReason is handleSongLoadError with an explicit reason.
// The person who queued the song is told why it was skipped — a silent skip
// looks exactly like a bug from the guest's phone.
func (app *App) handleSongLoadErrorReason(failedSong *models.Song, reason string) {
	// Snapshot before Skip — the pointer may reference the queue's slice.
	title, artist, addedBy, songID := failedSong.Title, failedSong.Artist, failedSong.AddedBy, failedSong.ID
	log.Printf("Skipping failed song: '%s' by '%s' (%s)", title, artist, reason)

	var msg string
	if strings.HasPrefix(songID, "youtube:") {
		if reason == "" {
			reason = "download failed"
		}
		msg = fmt.Sprintf("Couldn't download %q: %s. Skipping.", title, reason)
	} else if reason != "" {
		msg = fmt.Sprintf("Couldn't play %q: %s. Skipping.", title, reason)
	} else {
		msg = fmt.Sprintf("Couldn't play %q. Skipping.", title)
	}
	if client := app.hub.FindClientByMartynKey(addedBy); client != nil {
		app.hub.SendTo(client, websocket.MsgError, map[string]string{"message": msg})
	} else {
		log.Printf("Song failure for %s not delivered — adder %s is offline", songID, publicKeyRef(addedBy))
	}

	// Advance to next song in queue (Skip advances position)
	app.setIdle(true) // Set idle before queue advance to prevent premature "Now Playing"
	next := app.queue.Skip()
	app.cancelOrphanedDownload(songID)
	app.broadcastState()

	// Check if there's another song to play
	if next != nil {
		log.Printf("Attempting to play next song: '%s' by '%s'", next.Title, next.Artist)
		// Use a short delay to avoid rapid-fire retries if multiple songs fail
		time.AfterFunc(500*time.Millisecond, func() {
			app.playCurrentSong()
			app.broadcastState()
		})
	} else {
		log.Printf("No more songs in queue, showing holding screen")
		app.setIdle(true)
		app.showHoldingScreen()
	}
}

// showSingerOverlay displays the singer's name on screen if enabled
func (app *App) showSingerOverlay(singerName, songTitle string) {
	if !app.config.SingerNameOverlay {
		return
	}
	// Show "Now singing: [Name]" for 5 seconds
	overlayText := fmt.Sprintf("🎤 %s", singerName)
	if err := app.mpv.ShowOverlay(overlayText, 5000); err != nil {
		log.Printf("Failed to show singer overlay: %v", err)
	}
}

// updateVocalMix updates the vocal assist level for current playback
func (app *App) updateVocalMix(level models.VocalAssistLevel) {
	song := app.queue.Current()
	if song == nil || song.InstrPath == "" || song.VocalPath == "" {
		return
	}

	gain := models.VocalGainMap[level]
	log.Printf("Updating vocal mix to level %s (gain: %.2f)", level, gain)
	if err := app.mpv.SetVocalMix(song.InstrPath, song.VocalPath, gain); err != nil {
		log.Printf("Failed to update vocal mix: %v", err)
	}
}

// Run starts the HTTP server and WebSocket hub
func (app *App) Run() {
	// Start WebSocket hub
	go app.hub.Run()

	// Start mpv
	mpvReady := false
	if err := app.mpv.Start(); err != nil {
		log.Printf("Warning: Failed to start mpv: %v", err)
		log.Println("Continuing without video playback...")
	} else {
		log.Println("mpv started successfully")
		mpvReady = true
	}

	// Show holding screen and run initial diagnostics after HTTP server starts
	go func() {
		// Wait for HTTP server to be ready
		time.Sleep(500 * time.Millisecond)

		// Run initial diagnostics (port checks need server running)
		app.refreshDiagnostics()

		if !mpvReady {
			return
		}

		// Always start with holding screen - require manual Play button
		// This prevents unexpected playback when restarting the server
		log.Println("Startup - showing holding screen (manual play required)")
		app.showHoldingScreen()
		// If BGM is configured, begin playing it right away so the room has a
		// musical backdrop while guests arrive and admin gets set up.
		app.ensureBGMPlaying()
		// Start the playback health watchdog — detects and recovers from
		// common stall states so the party never gets stuck in a bad state
		// that requires a server restart to escape.
		app.startPlaybackWatchdog()
	}()

	// Setup routes
	mux := http.NewServeMux()

	// WebSocket endpoint
	mux.HandleFunc("/ws", app.hub.ServeWS)

	// API endpoints
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"status":"ok","version":%q}`, version)
	})

	// Public status endpoint
	mux.HandleFunc("/api/status", app.handleStatus)

	// Feature flags endpoint (public)
	mux.HandleFunc("/api/features", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"youtube_enabled":          app.config.YouTubeAPIKey != "" || app.ytDownloader != nil,
			"admin_localhost_only":     app.admin.IsLocalhostOnly(),
			"pitch_control_enabled":    app.config.PitchControlEnabled,
			"tempo_control_enabled":    app.config.TempoControlEnabled,
			"fair_rotation_enabled":    app.config.FairRotationEnabled,
			"scrolling_ticker_enabled": app.config.ScrollingTickerEnabled,
			"singer_name_overlay":      app.config.SingerNameOverlay,
		})
	})

	// Admin API endpoints
	mux.HandleFunc("/api/admin/auth", app.admin.HandleAuth)
	mux.HandleFunc("/api/admin/check", app.admin.HandleCheckAuth)
	mux.HandleFunc("/api/admin/set-pin", app.admin.HandleSetPIN) // localhost only
	mux.HandleFunc("/api/admin/clients", app.admin.Middleware(app.handleAdminClients))
	mux.HandleFunc("/api/admin/clients/", app.admin.Middleware(app.handleAdminClientAction))

	// Library API endpoints (admin only)
	mux.HandleFunc("/api/library/locations", app.admin.Middleware(app.handleLibraryLocations))
	mux.HandleFunc("/api/library/locations/", app.admin.Middleware(app.handleLibraryLocationAction))
	mux.HandleFunc("/api/library/search", app.handleLibrarySearch)
	mux.HandleFunc("/api/library/stats", app.handleLibraryStats)
	mux.HandleFunc("/api/library/popular", app.handleLibraryPopular)
	mux.HandleFunc("/api/library/songs", app.handleLibrarySongsByIDs)
	mux.HandleFunc("/api/library/history", app.handleLibraryHistory)
	mux.HandleFunc(library.ThumbnailURLPrefix, app.handleThumbnail) // /thumbnails/{id}.jpg

	// YouTube search endpoint
	mux.HandleFunc("/api/youtube/search", app.handleYouTubeSearch)

	// Song selection logging endpoint (public - called when user selects a song)
	mux.HandleFunc("/api/library/select", app.handleSongSelection)

	// Search logs endpoints (admin only)
	mux.HandleFunc("/api/admin/search-logs", app.admin.Middleware(app.handleSearchLogs))
	mux.HandleFunc("/api/admin/search-stats", app.admin.Middleware(app.handleSearchStats))
	mux.HandleFunc("/api/admin/song-selections", app.admin.Middleware(app.handleSongSelections))

	// Settings endpoints (admin only)
	mux.HandleFunc("/api/admin/settings", app.admin.Middleware(app.handleSettings))
	mux.HandleFunc("/api/admin/system-info", app.admin.Middleware(app.handleSystemInfo))
	mux.HandleFunc("/api/admin/networks", app.admin.Middleware(app.handleNetworkEnumeration))
	mux.HandleFunc("/api/admin/player", app.admin.Middleware(app.handlePlayer))
	mux.HandleFunc("/api/admin/database", app.admin.Middleware(app.handleDatabase))
	mux.HandleFunc("/api/admin/bgm", app.admin.Middleware(app.handleBGM))
	mux.HandleFunc("/api/admin/preset", app.admin.Middleware(app.handlePlaybackPreset))
	mux.HandleFunc("/api/admin/playback-health", app.admin.Middleware(app.handlePlaybackHealth))
	mux.HandleFunc("/api/admin/playback-recover", app.admin.Middleware(app.handlePlaybackRecover))
	mux.HandleFunc("/api/admin/holding-message", app.admin.Middleware(app.handleHoldingMessage))
	mux.HandleFunc("/api/admin/icecast-streams", app.admin.Middleware(app.handleIcecastStreams))
	mux.HandleFunc("/api/admin/browse-dirs", app.admin.Middleware(app.handleBrowseDirs))
	mux.HandleFunc("/api/admin/diagnostics", app.admin.Middleware(app.handleDiagnostics))
	mux.HandleFunc("/api/admin/mdns", app.admin.Middleware(app.handleMDNS))
	mux.HandleFunc("/api/admin/mpv-check", app.admin.Middleware(app.handleMPVCheck))
	mux.HandleFunc("/api/admin/ytdlp-check", app.admin.Middleware(app.handleYtDlpCheck))
	mux.HandleFunc("/api/connect-url", app.handleConnectURL) // Public - returns selected connection URL

	// Avatar API endpoints
	mux.HandleFunc("/api/avatar", handleAvatar)
	mux.HandleFunc("/api/avatar/png", handleAvatarPNG)
	mux.HandleFunc("/api/avatar/debug", handleAvatarDebug)
	mux.HandleFunc("/api/avatar/random", handleAvatarRandom)

	// Static files (frontend build) with SPA fallback
	if app.config.DevMode && app.config.StaticDir != "" {
		// Dev mode: serve from disk for hot-reload
		if _, err := os.Stat(app.config.StaticDir); err == nil {
			log.Printf("Dev mode: serving frontend from disk: %s", app.config.StaticDir)
			mux.HandleFunc("/", spaHandler(os.DirFS(app.config.StaticDir)))
		}
	} else {
		// Production: serve from embedded FS
		distFS, err := fs.Sub(frontendDist, "dist")
		if err != nil {
			log.Printf("Warning: failed to access embedded frontend: %v", err)
		} else {
			log.Println("Serving frontend from embedded binary")
			mux.HandleFunc("/", spaHandler(distFS))
		}
	}

	// CORS middleware for dev mode
	var handler http.Handler = mux
	if app.config.DevMode {
		handler = corsMiddleware(mux)
		log.Println("Development mode enabled - CORS allowed from all origins")
	}

	httpsAddr := ":" + app.config.Port
	httpAddr := ":" + app.config.HTTPPort

	log.Printf("SongMartyn %s (commit: %s, built: %s)", version, commit, date)
	log.Printf("SongMartyn starting on https://localhost%s", httpsAddr)
	log.Printf("HTTP redirect server on http://localhost%s", httpAddr)
	log.Printf("WebSocket endpoint: wss://localhost%s/ws", httpsAddr)
	log.Printf("Admin panel: https://localhost%s/admin", httpsAddr)

	// Log admin access mode
	if app.admin.IsLocalhostOnly() {
		log.Printf("Admin access: localhost only (no PIN configured)")
	} else {
		log.Printf("Admin PIN: %s", app.admin.GetPIN())
	}

	// Log YouTube status
	switch {
	case app.config.YouTubeAPIKey != "":
		log.Printf("YouTube search: enabled (Data API, yt-dlp fallback)")
	case app.ytDownloader != nil:
		log.Printf("YouTube search: enabled via yt-dlp (no API key; add YOUTUBE_API_KEY for faster search)")
	default:
		log.Printf("YouTube search: disabled (yt-dlp not installed)")
	}

	// Start HTTP redirect server in background
	go func() {
		redirectHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Build HTTPS URL
			host := r.Host
			// Replace HTTP port with HTTPS port in host
			if app.config.HTTPPort != "80" {
				host = strings.TrimSuffix(host, ":"+app.config.HTTPPort)
			}
			if app.config.Port != "443" {
				host = host + ":" + app.config.Port
			}
			target := "https://" + host + r.URL.RequestURI()
			http.Redirect(w, r, target, http.StatusMovedPermanently)
		})
		log.Printf("HTTP redirect server listening on %s", httpAddr)
		if err := http.ListenAndServe(httpAddr, redirectHandler); err != nil {
			log.Printf("HTTP redirect server error: %v", err)
		}
	}()

	// Ensure TLS certificates exist (auto-generate if missing)
	if err := ensureTLSCerts(app.config.CertFile, app.config.KeyFile); err != nil {
		log.Fatalf("Failed to ensure TLS certificates: %v", err)
	}

	// Start HTTPS server
	log.Printf("TLS enabled with cert: %s, key: %s", app.config.CertFile, app.config.KeyFile)
	if err := http.ListenAndServeTLS(httpsAddr, app.config.CertFile, app.config.KeyFile, handler); err != nil {
		log.Fatalf("HTTPS server failed: %v", err)
	}
}

// Shutdown gracefully shuts down the application
func (app *App) Shutdown() {
	// Stop mDNS server first
	if app.mdnsServer != nil {
		app.mdnsServer.Shutdown()
		log.Println("mDNS server stopped")
	}

	app.mpv.Stop()
	app.sessions.Close()
	app.queue.Close()
	app.library.Close()
}

// handleAvatar generates an SVG avatar from config parameters
func handleAvatar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()

	// Parse config from query parameters
	config := avatar.Config{
		Env:   parseIntParam(q.Get("env"), 0),
		Clo:   parseIntParam(q.Get("clo"), 0),
		Head:  parseIntParam(q.Get("head"), 0),
		Mouth: parseIntParam(q.Get("mouth"), 0),
		Eyes:  parseIntParam(q.Get("eyes"), 0),
		Top:   parseIntParam(q.Get("top"), 0),
	}

	// Parse custom colors (optional)
	if hasColorParams(q) {
		config.Colors = &avatar.Colors{
			Env:   q.Get("c_env"),
			Clo:   q.Get("c_clo"),
			Head:  q.Get("c_head"),
			Mouth: q.Get("c_mouth"),
			Eyes:  q.Get("c_eyes"),
			Top:   q.Get("c_top"),
		}
	}

	// Check if JSON config is provided
	if configJSON := q.Get("config"); configJSON != "" {
		if parsed, err := avatar.FromJSON(configJSON); err == nil {
			config = parsed
		}
	}

	config.Normalize()

	// Check if we should include environment (background)
	includeEnv := q.Get("noenv") != "true"

	// Generate SVG
	svg := config.ToSVGWithEnv(includeEnv)

	// Set headers for SVG
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400") // Cache for 1 day
	w.Write([]byte(svg))
}

// hasColorParams checks if any color parameters are provided
func hasColorParams(q url.Values) bool {
	return q.Get("c_env") != "" || q.Get("c_clo") != "" || q.Get("c_head") != "" ||
		q.Get("c_mouth") != "" || q.Get("c_eyes") != "" || q.Get("c_top") != ""
}

// handleAvatarRandom generates a random avatar config with colors
func handleAvatarRandom(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	config := avatar.NewRandomWithColors()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(config)
}

// parseIntParam parses an int from string with default
func parseIntParam(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	var v int
	if _, err := fmt.Sscanf(s, "%d", &v); err != nil {
		return defaultVal
	}
	return v
}

// spaHandler serves static files from an fs.FS with SPA fallback to index.html.
// Works with both embed.FS (production) and os.DirFS (development).
func spaHandler(fsys fs.FS) http.HandlerFunc {
	fileServer := http.FileServer(http.FS(fsys))

	return func(w http.ResponseWriter, r *http.Request) {
		// Strip leading slash for fs.FS paths
		path := strings.TrimPrefix(r.URL.Path, "/")

		// Try to open the file
		f, err := fsys.Open(path)
		if err != nil {
			// File doesn't exist, serve index.html for SPA routing
			r.URL.Path = "/"
			fileServer.ServeHTTP(w, r)
			return
		}

		// Check if it's a directory without index.html
		stat, _ := f.Stat()
		f.Close()
		if stat.IsDir() {
			indexPath := path + "/index.html"
			if path == "" {
				indexPath = "index.html"
			}
			if _, err := fsys.Open(indexPath); err != nil {
				r.URL.Path = "/"
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		// Serve the file
		fileServer.ServeHTTP(w, r)
	}
}

// corsMiddleware adds CORS headers for development
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// handleStatus handles GET /api/status - public system status page
func (app *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	type ServiceStatus struct {
		Status string `json:"status"`
	}

	type StatusResponse struct {
		Database    ServiceStatus `json:"database"`
		WebSocket   ServiceStatus `json:"websocket"`
		Library     ServiceStatus `json:"library"`
		MediaPlayer ServiceStatus `json:"media_player"`
		Internet    ServiceStatus `json:"internet"`
	}

	status := StatusResponse{
		Database:    ServiceStatus{Status: "unavailable"},
		WebSocket:   ServiceStatus{Status: "unavailable"},
		Library:     ServiceStatus{Status: "unavailable"},
		MediaPlayer: ServiceStatus{Status: "unavailable"},
		Internet:    ServiceStatus{Status: "unavailable"},
	}

	// Check database (via library stats)
	if _, _, err := app.library.GetStats(); err == nil {
		status.Database.Status = "connected"
	}

	// Check WebSocket hub
	if app.hub != nil {
		status.WebSocket.Status = "connected"
	}

	// Check library (has locations configured)
	if locations, err := app.library.GetLocations(); err == nil && len(locations) > 0 {
		status.Library.Status = "connected"
	}

	// Check media player (MPV)
	if app.mpv != nil {
		if _, err := app.mpv.GetState(); err == nil {
			status.MediaPlayer.Status = "connected"
		}
	}

	// Check internet connectivity (quick timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Head("https://www.google.com"); err == nil {
		resp.Body.Close()
		status.Internet.Status = "connected"
	}

	json.NewEncoder(w).Encode(status)
}

// handleAdminClients handles GET /api/admin/clients - list all clients
func (app *App) handleAdminClients(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	clients := app.hub.GetConnectedClients()
	json.NewEncoder(w).Encode(clients)
}

// handleAdminClientAction handles POST/DELETE /api/admin/clients/{key}/...
func (app *App) handleAdminClientAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	// Parse path: /api/admin/clients/{key}/{action}
	path := r.URL.Path
	// Remove prefix "/api/admin/clients/"
	path = path[len("/api/admin/clients/"):]

	parts := splitPath(path)
	if len(parts) < 1 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "Invalid path"})
		return
	}

	// Path carries the target's PublicID (or legacy raw key); resolve to the key.
	martynKey, err := app.resolveTargetKey(parts[0])
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"message": "Client not found"})
		return
	}
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch {
	case action == "admin" && r.Method == http.MethodPost:
		// Toggle admin status
		var req struct {
			IsAdmin bool `json:"is_admin"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
			return
		}

		if err := app.sessions.SetAdmin(martynKey, req.IsAdmin); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}

		// Update live session if online
		if client := app.hub.FindClientByMartynKey(martynKey); client != nil {
			if sess := client.GetSession(); sess != nil {
				sess.IsAdmin = req.IsAdmin
			}
		}

		app.broadcastClientList()
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	case action == "" && r.Method == http.MethodDelete:
		// Kick client
		client := app.hub.FindClientByMartynKey(martynKey)
		if client == nil {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "Client not found"})
			return
		}

		app.hub.KickClient(client, "Kicked by admin")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"message": "Unknown action"})
	}
}

// splitPath splits a URL path into segments
func splitPath(path string) []string {
	var parts []string
	for _, p := range splitOn(path, '/') {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// splitOn splits a string on a separator
func splitOn(s string, sep rune) []string {
	var parts []string
	current := ""
	for _, c := range s {
		if c == sep {
			parts = append(parts, current)
			current = ""
		} else {
			current += string(c)
		}
	}
	parts = append(parts, current)
	return parts
}

// handleLibraryLocations handles GET/POST /api/library/locations
func (app *App) handleLibraryLocations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		locations, err := app.library.GetLocations()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
		if locations == nil {
			locations = []models.LibraryLocation{}
		}
		json.NewEncoder(w).Encode(locations)

	case http.MethodPost:
		var req struct {
			Path string `json:"path"`
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
			return
		}

		location, err := app.library.AddLocation(req.Path, req.Name)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}

		json.NewEncoder(w).Encode(location)

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handleLibraryLocationAction handles actions on specific locations
func (app *App) handleLibraryLocationAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	// Parse path: /api/library/locations/{id}/{action}
	path := r.URL.Path[len("/api/library/locations/"):]
	parts := splitPath(path)
	if len(parts) < 1 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "Invalid path"})
		return
	}

	var locationID int64
	fmt.Sscanf(parts[0], "%d", &locationID)

	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch {
	case action == "scan" && r.Method == http.MethodPost:
		// Scan location for media files
		count, err := app.library.ScanLocation(locationID)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":      "ok",
			"songs_found": count,
		})

	case action == "" && r.Method == http.MethodDelete:
		// Delete location
		if err := app.library.RemoveLocation(locationID); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"message": "Unknown action"})
	}
}

// handleLibrarySearch handles GET /api/library/search?q=query
func (app *App) handleLibrarySearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		json.NewEncoder(w).Encode([]models.LibrarySong{})
		return
	}

	songs, err := app.library.SearchSongs(query, 50)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	if songs == nil {
		songs = []models.LibrarySong{}
	}

	// Log the search
	ipAddress := getClientIP(r)
	martynKey := r.URL.Query().Get("key") // Optional martyn key from client
	app.library.LogSearch(query, "library", len(songs), martynKey, ipAddress)
	songs = publicLibrarySongs(songs)

	json.NewEncoder(w).Encode(songs)
}

// handleLibraryStats handles GET /api/library/stats
func (app *App) handleLibraryStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	totalSongs, totalPlays, err := app.library.GetStats()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	json.NewEncoder(w).Encode(map[string]int{
		"total_songs": totalSongs,
		"total_plays": totalPlays,
	})
}

// handleLibraryPopular handles GET /api/library/popular
func (app *App) handleLibraryPopular(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	songs, err := app.library.GetPopularSongs(20)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	if songs == nil {
		songs = []models.LibrarySong{}
	}
	json.NewEncoder(w).Encode(publicLibrarySongs(songs))
}

// handleThumbnail serves GET /thumbnails/{id}.jpg — a preview frame of a
// library video, rendered on first request by the library manager. 404 for
// audio-only songs or when ffmpeg is unavailable; the UI falls back to its
// placeholder artwork via the <img onError> handler.
func (app *App) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, library.ThumbnailURLPrefix), ".jpg")
	path, err := app.library.Thumbnail(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, path)
}

// handleLibrarySongsByIDs handles GET /api/library/songs?ids=comma,separated,ids
func (app *App) handleLibrarySongsByIDs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	idsParam := r.URL.Query().Get("ids")
	if idsParam == "" {
		json.NewEncoder(w).Encode([]models.LibrarySong{})
		return
	}

	ids := strings.Split(idsParam, ",")
	songs, err := app.library.GetSongsByIDs(ids)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	if songs == nil {
		songs = []models.LibrarySong{}
	}
	json.NewEncoder(w).Encode(publicLibrarySongs(songs))
}

// handleSongSelection handles POST /api/library/select - logs when a user selects a song
func (app *App) handleSongSelection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		SongID      string `json:"song_id"`
		SongTitle   string `json:"song_title"`
		SongArtist  string `json:"song_artist"`
		Source      string `json:"source"`
		SearchQuery string `json:"search_query"`
		MartynKey   string `json:"martyn_key"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
		return
	}

	ipAddress := getClientIP(r)
	if err := app.library.LogSongSelection(req.SongID, req.SongTitle, req.SongArtist, req.Source, req.SearchQuery, req.MartynKey, ipAddress); err != nil {
		log.Printf("Failed to log song selection: %v", err)
	}

	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// handleLibraryHistory handles GET /api/library/history?key=martynKey
func (app *App) handleLibraryHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	martynKey := r.URL.Query().Get("key")
	if martynKey == "" {
		json.NewEncoder(w).Encode([]models.SongHistory{})
		return
	}

	history, err := app.library.GetUserHistory(martynKey, 50)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	if history == nil {
		history = []models.SongHistory{}
	}
	json.NewEncoder(w).Encode(history)
}

// YouTubeResult represents a YouTube search result
type YouTubeResult struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Channel      string `json:"channel"`
	Duration     int    `json:"duration"`
	ThumbnailURL string `json:"thumbnail_url"`
}

// YouTubeAPIResponse represents the YouTube Data API search response
type YouTubeAPIResponse struct {
	Items []struct {
		ID struct {
			VideoID string `json:"videoId"`
		} `json:"id"`
		Snippet struct {
			Title        string `json:"title"`
			ChannelTitle string `json:"channelTitle"`
			Thumbnails   struct {
				Medium struct {
					URL string `json:"url"`
				} `json:"medium"`
			} `json:"thumbnails"`
		} `json:"snippet"`
	} `json:"items"`
}

// YouTubeVideoDetailsResponse represents the YouTube video details response
type YouTubeVideoDetailsResponse struct {
	Items []struct {
		ID             string `json:"id"`
		ContentDetails struct {
			Duration string `json:"duration"`
		} `json:"contentDetails"`
	} `json:"items"`
}

// parseDuration converts ISO 8601 duration to seconds (e.g., PT4M30S -> 270)
func parseDuration(isoDuration string) int {
	// Remove PT prefix
	d := strings.TrimPrefix(isoDuration, "PT")

	var hours, minutes, seconds int

	// Parse hours
	if idx := strings.Index(d, "H"); idx != -1 {
		fmt.Sscanf(d[:idx], "%d", &hours)
		d = d[idx+1:]
	}

	// Parse minutes
	if idx := strings.Index(d, "M"); idx != -1 {
		fmt.Sscanf(d[:idx], "%d", &minutes)
		d = d[idx+1:]
	}

	// Parse seconds
	if idx := strings.Index(d, "S"); idx != -1 {
		fmt.Sscanf(d[:idx], "%d", &seconds)
	}

	return hours*3600 + minutes*60 + seconds
}

// handleYouTubeSearch handles GET /api/youtube/search?q=query
func (app *App) handleYouTubeSearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		json.NewEncoder(w).Encode([]YouTubeResult{})
		return
	}

	var (
		results []YouTubeResult
		source  string
	)
	if app.config.YouTubeAPIKey == "" {
		// No Data API key: search through yt-dlp instead (slower, but works
		// out of the box wherever downloads work).
		if app.ytDownloader == nil {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "YouTube search is not available",
			})
			return
		}
		var err error
		results, err = app.ytdlpSearch(r.Context(), query)
		if err != nil {
			log.Printf("yt-dlp search failed: %v", err)
			w.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(w).Encode(map[string]string{"message": "YouTube search failed"})
			return
		}
		source = "yt-dlp"
	} else {
		apiResults, status, err := app.youtubeAPISearch(query)
		switch {
		case err == nil:
			results = apiResults
			source = "api"
		case app.ytDownloader != nil:
			// Quota exhausted / key revoked / network blip — fall back to yt-dlp
			// so guests still get results rather than an error toast.
			log.Printf("YouTube API search failed (%v) — falling back to yt-dlp", err)
			results, err = app.ytdlpSearch(r.Context(), query)
			if err != nil {
				log.Printf("yt-dlp fallback search failed: %v", err)
				w.WriteHeader(http.StatusBadGateway)
				json.NewEncoder(w).Encode(map[string]string{"message": "YouTube search failed"})
				return
			}
			source = "yt-dlp-fallback"
		default:
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
	}
	if results == nil {
		results = []YouTubeResult{}
	}

	// Log the search
	ipAddress := getClientIP(r)
	martynKey := r.URL.Query().Get("key")
	app.library.LogSearch(query, "youtube", len(results), martynKey, ipAddress)

	log.Printf("YouTube search (%s): %q returned %d results", source, query, len(results))
	json.NewEncoder(w).Encode(results)
}

// ytdlpSearch runs a YouTube search through yt-dlp and maps the results into
// the same shape the Data API path produces, so the frontend needs no changes.
func (app *App) ytdlpSearch(ctx context.Context, query string) ([]YouTubeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	found, err := app.ytDownloader.Search(ctx, query, 20)
	if err != nil {
		return nil, err
	}
	results := make([]YouTubeResult, 0, len(found))
	for _, f := range found {
		if f.ID == "" {
			continue
		}
		results = append(results, YouTubeResult{
			ID:           f.ID,
			Title:        f.Title,
			Channel:      f.Channel,
			Duration:     f.DurationSeconds,
			ThumbnailURL: f.Thumbnail,
		})
	}
	return results, nil
}

// youtubeAPISearch queries the YouTube Data API v3. On failure it returns the
// HTTP status the handler should respond with (when no fallback is available)
// and a user-presentable error.
func (app *App) youtubeAPISearch(query string) ([]YouTubeResult, int, error) {
	// Build YouTube Data API search URL
	searchURL := fmt.Sprintf(
		"https://www.googleapis.com/youtube/v3/search?part=snippet&type=video&maxResults=20&q=%s&key=%s",
		url.QueryEscape(query),
		app.config.YouTubeAPIKey,
	)

	// Make the search request
	resp, err := http.Get(searchURL)
	if err != nil {
		log.Printf("YouTube API request failed: %v", err)
		return nil, http.StatusInternalServerError, fmt.Errorf("YouTube API request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("YouTube API error (status %d): %s", resp.StatusCode, string(body))
		return nil, http.StatusBadGateway, fmt.Errorf("YouTube API returned an error")
	}

	var searchResp YouTubeAPIResponse
	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		log.Printf("Failed to parse YouTube API response: %v", err)
		return nil, http.StatusInternalServerError, fmt.Errorf("Failed to parse YouTube response")
	}

	// Collect video IDs to fetch durations
	var videoIDs []string
	for _, item := range searchResp.Items {
		if item.ID.VideoID != "" {
			videoIDs = append(videoIDs, item.ID.VideoID)
		}
	}

	// Fetch video durations in a single request
	durations := make(map[string]int)
	if len(videoIDs) > 0 {
		detailsURL := fmt.Sprintf(
			"https://www.googleapis.com/youtube/v3/videos?part=contentDetails&id=%s&key=%s",
			url.QueryEscape(strings.Join(videoIDs, ",")),
			app.config.YouTubeAPIKey,
		)

		detailsResp, err := http.Get(detailsURL)
		if err == nil {
			defer detailsResp.Body.Close()
			if detailsResp.StatusCode == http.StatusOK {
				var videoDetails YouTubeVideoDetailsResponse
				if json.NewDecoder(detailsResp.Body).Decode(&videoDetails) == nil {
					for _, item := range videoDetails.Items {
						durations[item.ID] = parseDuration(item.ContentDetails.Duration)
					}
				}
			}
		}
	}

	// Build results
	var results []YouTubeResult
	for _, item := range searchResp.Items {
		if item.ID.VideoID == "" {
			continue
		}
		results = append(results, YouTubeResult{
			ID:           item.ID.VideoID,
			Title:        item.Snippet.Title,
			Channel:      item.Snippet.ChannelTitle,
			Duration:     durations[item.ID.VideoID],
			ThumbnailURL: item.Snippet.Thumbnails.Medium.URL,
		})
	}
	return results, http.StatusOK, nil
}

// getClientIP extracts the client IP address from the request
func getClientIP(r *http.Request) string {
	// Check for forwarded headers first
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[0])
	}
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return xri
	}
	// Fall back to RemoteAddr
	ip := r.RemoteAddr
	if idx := strings.LastIndex(ip, ":"); idx != -1 {
		ip = ip[:idx]
	}
	return ip
}

// handleSearchLogs handles GET /api/admin/search-logs
func (app *App) handleSearchLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if r.Method == http.MethodDelete {
		if err := app.library.ClearSearchLogs(); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}

	source := r.URL.Query().Get("source")
	logs, err := app.library.GetSearchLogs(100, source)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	if logs == nil {
		logs = []library.SearchLog{}
	}
	json.NewEncoder(w).Encode(logs)
}

// handleSongSelections handles GET /api/admin/song-selections
func (app *App) handleSongSelections(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	source := r.URL.Query().Get("source")
	selections, err := app.library.GetSongSelections(100, source)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	if selections == nil {
		selections = []library.SongSelection{}
	}
	json.NewEncoder(w).Encode(selections)
}

// handleSearchStats handles GET /api/admin/search-stats
func (app *App) handleSearchStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	totalSearches, uniqueQueries, notFoundCount, topQueries, err := app.library.GetSearchStats()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"total_searches":  totalSearches,
		"unique_queries":  uniqueQueries,
		"not_found_count": notFoundCount,
		"top_not_found":   topQueries,
	})
}

// SettingsPayload represents the settings that can be updated
type SettingsPayload struct {
	HTTPSPort     string `json:"https_port"`
	HTTPPort      string `json:"http_port"`
	AdminPIN      string `json:"admin_pin"`
	YouTubeAPIKey string `json:"youtube_api_key"`
	VideoPlayer   string `json:"video_player"`
	DataDir       string `json:"data_dir"`

	// Display settings
	TargetDisplay  string `json:"target_display"`
	AutoFullscreen bool   `json:"auto_fullscreen"`
	VideoQuality   string `json:"video_quality"`

	// Feature toggles
	PitchControlEnabled    bool `json:"pitch_control_enabled"`
	TempoControlEnabled    bool `json:"tempo_control_enabled"`
	FairRotationEnabled    bool `json:"fair_rotation_enabled"`
	ScrollingTickerEnabled bool `json:"scrolling_ticker_enabled"`
	SingerNameOverlay      bool `json:"singer_name_overlay"`
}

// handleSettings handles GET/POST /api/admin/settings
func (app *App) handleSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Return current settings (mask sensitive values for display)
		settings := SettingsPayload{
			HTTPSPort:     app.config.Port,
			HTTPPort:      app.config.HTTPPort,
			AdminPIN:      app.config.AdminPIN,
			YouTubeAPIKey: app.config.YouTubeAPIKey,
			VideoPlayer:   app.config.VideoPlayer,
			DataDir:       app.config.DataDir,

			// Display settings
			TargetDisplay:  app.config.TargetDisplay,
			AutoFullscreen: app.config.AutoFullscreen,
			VideoQuality:   app.config.VideoQuality,

			// Feature toggles
			PitchControlEnabled:    app.config.PitchControlEnabled,
			TempoControlEnabled:    app.config.TempoControlEnabled,
			FairRotationEnabled:    app.config.FairRotationEnabled,
			ScrollingTickerEnabled: app.config.ScrollingTickerEnabled,
			SingerNameOverlay:      app.config.SingerNameOverlay,
		}
		json.NewEncoder(w).Encode(settings)

	case http.MethodPost:
		var settings SettingsPayload
		if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
			return
		}

		// Check if PIN changed - if so, immediately invalidate non-local admin sessions
		pinChanged := settings.AdminPIN != app.config.AdminPIN
		if pinChanged {
			app.admin.SetPIN(settings.AdminPIN)
			app.config.AdminPIN = settings.AdminPIN
			log.Printf("Admin PIN changed - all non-local admin sessions have been invalidated")
		}

		// Update display settings immediately (no restart required)
		app.config.TargetDisplay = settings.TargetDisplay
		app.config.AutoFullscreen = settings.AutoFullscreen
		app.config.VideoQuality = settings.VideoQuality

		// Apply video quality change to running mpv instance immediately
		if err := app.mpv.ApplyVideoQuality(settings.VideoQuality); err != nil {
			log.Printf("Failed to apply video quality setting: %v", err)
		}

		// Update mpv controller's display settings so Restart Player uses them
		newDisplaySettings := mpv.DisplaySettings{
			TargetDisplay:  settings.TargetDisplay,
			ScreenIndex:    -1, // Default to auto
			AutoFullscreen: settings.AutoFullscreen,
			VideoQuality:   settings.VideoQuality,
		}
		// Resolve display name to screen index
		if settings.TargetDisplay != "" {
			displays := getConnectedDisplays()
			for i, d := range displays {
				if d.Name == settings.TargetDisplay {
					newDisplaySettings.ScreenIndex = i
					log.Printf("Display settings updated: resolved '%s' to screen index %d", settings.TargetDisplay, i)
					break
				}
			}
		}
		app.mpv.SetDisplaySettings(newDisplaySettings)

		// Update feature toggles immediately (no restart required)
		app.config.PitchControlEnabled = settings.PitchControlEnabled
		app.config.TempoControlEnabled = settings.TempoControlEnabled
		app.config.FairRotationEnabled = settings.FairRotationEnabled
		app.config.ScrollingTickerEnabled = settings.ScrollingTickerEnabled
		app.config.SingerNameOverlay = settings.SingerNameOverlay

		// Apply fair rotation setting to queue manager
		app.queue.SetFairRotation(settings.FairRotationEnabled)

		// Update the scrolling ticker based on new setting
		app.updateTicker()

		// Update remaining config values in memory (take effect on restart)
		app.config.Port = settings.HTTPSPort
		app.config.HTTPPort = settings.HTTPPort
		app.config.YouTubeAPIKey = settings.YouTubeAPIKey
		app.config.VideoPlayer = settings.VideoPlayer
		app.config.DataDir = settings.DataDir

		// Write all settings to config file (includes BGM, holding message, etc.)
		if err := app.writeConfigFile(); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": "Failed to save settings: " + err.Error()})
			return
		}

		message := "Settings saved. Restart the server for changes to take effect."
		if pinChanged {
			message = "Settings saved. PIN changed - all non-local admin sessions have been invalidated. Restart server for other changes."
		}

		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":      "ok",
			"message":     message,
			"pin_changed": pinChanged,
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// SystemInfo represents system information
type SystemInfo struct {
	Version      string   `json:"version"`
	OS           string   `json:"os"`
	Arch         string   `json:"arch"`
	Hostname     string   `json:"hostname"`
	CPUCount     int      `json:"cpu_count"`
	MemoryTotal  uint64   `json:"memory_total"`
	MemoryFree   uint64   `json:"memory_free"`
	MemoryUsed   uint64   `json:"memory_used"`
	DiskTotal    uint64   `json:"disk_total"`
	DiskFree     uint64   `json:"disk_free"`
	DiskUsed     uint64   `json:"disk_used"`
	GoVersion    string   `json:"go_version"`
	ServerUptime string   `json:"server_uptime"`
	NetworkAddrs []string `json:"network_addrs"`
}

var serverStartTime = time.Now()

// handleSystemInfo handles GET /api/admin/system-info
func (app *App) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	hostname, _ := os.Hostname()
	uptime := time.Since(serverStartTime).Round(time.Second).String()

	info := SystemInfo{
		Version:      version,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		Hostname:     hostname,
		CPUCount:     runtime.NumCPU(),
		GoVersion:    runtime.Version(),
		ServerUptime: uptime,
		NetworkAddrs: getNetworkAddresses(),
	}

	// Get memory info (platform-specific)
	info.MemoryTotal, info.MemoryFree, info.MemoryUsed = getMemoryInfo()

	// Get disk info
	info.DiskTotal, info.DiskFree, info.DiskUsed = getDiskInfo(app.config.DataDir)

	json.NewEncoder(w).Encode(info)
}

// getNetworkAddresses returns all network interface addresses
func getNetworkAddresses() []string {
	var addrs []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return addrs
	}

	for _, iface := range ifaces {
		// Skip loopback and down interfaces
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}

		ifAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}

		for _, addr := range ifAddrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}

			// Skip IPv6 link-local and loopback
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}

			addrs = append(addrs, fmt.Sprintf("%s (%s)", ip.String(), iface.Name))
		}
	}
	return addrs
}

// getMemoryInfo returns memory statistics (cross-platform basic implementation)
func getMemoryInfo() (total, free, used uint64) {
	// This is a simplified implementation
	// For more accurate info, consider using github.com/shirou/gopsutil
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	// These are Go runtime stats, not system-wide
	// Return what we can
	used = m.Sys // Total memory obtained from the OS
	return 0, 0, used
}

// getDiskInfo returns disk statistics for a given path (Unix implementation)
func getDiskInfo(path string) (total, free, used uint64) {
	return getDiskInfoPlatform(path)
}

// NetworkInterface represents a network interface with its addresses
type NetworkInterface struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Type        string   `json:"type"`
	MacAddress  string   `json:"mac_address"`
	IPv4        []string `json:"ipv4"`
	IPv6        []string `json:"ipv6"`
	IsUp        bool     `json:"is_up"`
	IsLoopback  bool     `json:"is_loopback"`
	IsWireless  bool     `json:"is_wireless"`
	ConnectURLs []string `json:"connect_urls"`
}

// handleNetworkEnumeration handles GET /api/admin/networks
func (app *App) handleNetworkEnumeration(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	interfaces, err := net.Interfaces()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}

	var result []NetworkInterface
	for _, iface := range interfaces {
		ni := NetworkInterface{
			Name:        iface.Name,
			MacAddress:  iface.HardwareAddr.String(),
			IsUp:        iface.Flags&net.FlagUp != 0,
			IsLoopback:  iface.Flags&net.FlagLoopback != 0,
			IPv4:        []string{},
			IPv6:        []string{},
			ConnectURLs: []string{},
		}

		// Generate display name
		ni.DisplayName = getInterfaceDisplayName(iface.Name)
		ni.Type = getInterfaceType(iface.Name)
		ni.IsWireless = isWirelessInterface(iface.Name)

		// Get addresses
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}

		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}

			if ip == nil || ip.IsLinkLocalUnicast() {
				continue
			}

			if ip.To4() != nil {
				ni.IPv4 = append(ni.IPv4, ip.String())
				// Generate connect URL for non-loopback IPv4
				if !ni.IsLoopback {
					connectURL := fmt.Sprintf("https://%s:%s", ip.String(), app.config.Port)
					ni.ConnectURLs = append(ni.ConnectURLs, connectURL)
				}
			} else {
				ni.IPv6 = append(ni.IPv6, ip.String())
			}
		}

		// Only include interfaces that are up and have addresses
		if ni.IsUp && (len(ni.IPv4) > 0 || len(ni.IPv6) > 0) {
			result = append(result, ni)
		}
	}

	json.NewEncoder(w).Encode(result)
}

// getInterfaceDisplayName returns a friendly name for the interface
func getInterfaceDisplayName(name string) string {
	// Common interface name patterns
	switch {
	case strings.HasPrefix(name, "en"):
		if strings.HasPrefix(name, "en0") {
			return "Wi-Fi / Ethernet (Primary)"
		}
		return "Ethernet"
	case strings.HasPrefix(name, "wlan") || strings.HasPrefix(name, "wlp"):
		return "Wi-Fi"
	case strings.HasPrefix(name, "eth"):
		return "Ethernet"
	case strings.HasPrefix(name, "lo"):
		return "Loopback"
	case strings.HasPrefix(name, "docker"):
		return "Docker Network"
	case strings.HasPrefix(name, "br-"):
		return "Bridge Network"
	case strings.HasPrefix(name, "veth"):
		return "Virtual Ethernet"
	case strings.HasPrefix(name, "utun"):
		return "VPN Tunnel"
	case strings.HasPrefix(name, "tun") || strings.HasPrefix(name, "tap"):
		return "VPN"
	case strings.HasPrefix(name, "awdl"):
		return "Apple Wireless Direct Link"
	case strings.HasPrefix(name, "bridge"):
		return "Network Bridge"
	default:
		return name
	}
}

// getInterfaceType returns the type of interface
func getInterfaceType(name string) string {
	switch {
	case strings.HasPrefix(name, "wlan") || strings.HasPrefix(name, "wlp"):
		return "wireless"
	case strings.HasPrefix(name, "en0") && runtime.GOOS == "darwin":
		return "wifi_or_ethernet"
	case strings.HasPrefix(name, "en") || strings.HasPrefix(name, "eth"):
		return "ethernet"
	case strings.HasPrefix(name, "lo"):
		return "loopback"
	case strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "veth"):
		return "virtual"
	case strings.HasPrefix(name, "utun") || strings.HasPrefix(name, "tun") || strings.HasPrefix(name, "tap"):
		return "vpn"
	default:
		return "other"
	}
}

// isWirelessInterface checks if the interface is wireless
func isWirelessInterface(name string) bool {
	return strings.HasPrefix(name, "wlan") ||
		strings.HasPrefix(name, "wlp") ||
		(strings.HasPrefix(name, "en0") && runtime.GOOS == "darwin") // macOS primary is often Wi-Fi
}

// handleConnectURL handles GET/POST /api/connect-url
// GET returns the selected connection URL for QR codes
// POST (admin only) sets the preferred connection URL
func (app *App) handleConnectURL(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	connectURLFile := filepath.Join(app.config.DataDir, "connect_url.txt")

	switch r.Method {
	case http.MethodGet:
		// Return stored URL or auto-detect
		data, err := os.ReadFile(connectURLFile)
		if err == nil && len(data) > 0 {
			json.NewEncoder(w).Encode(map[string]string{"url": strings.TrimSpace(string(data))})
			return
		}

		// Auto-detect: find first non-loopback IPv4 address
		url := app.autoDetectConnectURL()
		json.NewEncoder(w).Encode(map[string]string{"url": url})

	case http.MethodPost:
		// Check admin auth for POST
		if !app.admin.IsAuthorized(r) {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"message": "Unauthorized"})
			return
		}

		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
			return
		}

		// Save to file
		if err := os.WriteFile(connectURLFile, []byte(req.URL), 0644); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": "Failed to save"})
			return
		}

		json.NewEncoder(w).Encode(map[string]string{"status": "ok", "url": req.URL})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// autoDetectConnectURL finds the best connection URL
// Prefers LAN IP (most reliable), falls back to mDNS .local, then localhost
func (app *App) autoDetectConnectURL() string {
	// Prefer LAN IP — works reliably without mDNS/DNS dependencies
	interfaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range interfaces {
			// Skip loopback and down interfaces
			if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
				continue
			}

			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}

			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}

				// Only IPv4, non-loopback
				if ip != nil && ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
					return fmt.Sprintf("https://%s:%s", ip.String(), app.config.Port)
				}
			}
		}
	}

	// Fallback to mDNS hostname if no LAN IP found
	if app.config.MDNSHostname != "" && app.mdnsServer != nil {
		return fmt.Sprintf("https://%s.local:%s", app.config.MDNSHostname, app.config.Port)
	}

	return fmt.Sprintf("https://localhost:%s", app.config.Port)
}

// handleMDNS handles GET/POST /api/admin/mdns
// GET returns current mDNS settings
// POST updates the mDNS hostname and restarts the service
func (app *App) handleMDNS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Return current mDNS settings
		hostname := app.config.MDNSHostname
		enabled := app.mdnsServer != nil
		var mdnsURL string
		if enabled && hostname != "" {
			mdnsURL = fmt.Sprintf("https://%s.local:%s", hostname, app.config.Port)
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"hostname": hostname,
			"enabled":  enabled,
			"url":      mdnsURL,
		})

	case http.MethodPost:
		var req struct {
			Hostname string `json:"hostname"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid request"}`, http.StatusBadRequest)
			return
		}

		// Validate hostname (alphanumeric and hyphens only, no leading/trailing hyphens)
		hostname := strings.ToLower(strings.TrimSpace(req.Hostname))
		if hostname != "" {
			// Basic validation for mDNS hostname
			for _, c := range hostname {
				if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
					http.Error(w, `{"error":"hostname can only contain letters, numbers, and hyphens"}`, http.StatusBadRequest)
					return
				}
			}
			if strings.HasPrefix(hostname, "-") || strings.HasSuffix(hostname, "-") {
				http.Error(w, `{"error":"hostname cannot start or end with a hyphen"}`, http.StatusBadRequest)
				return
			}
		}

		// Stop existing mDNS server if running
		if app.mdnsServer != nil {
			app.mdnsServer.Shutdown()
			app.mdnsServer = nil
			log.Println("mDNS server stopped for reconfiguration")
		}

		// Update config
		app.config.MDNSHostname = hostname

		// Start new mDNS server if hostname is set
		if hostname != "" {
			portNum, _ := strconv.Atoi(app.config.Port)
			mdnsServer, err := zeroconf.Register(
				hostname,
				"_https._tcp",
				"local.",
				portNum,
				[]string{"txtv=0", "lo=1", "path=/"},
				nil,
			)
			if err != nil {
				log.Printf("Failed to start mDNS server: %v", err)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"success": false,
					"error":   err.Error(),
				})
				return
			}
			app.mdnsServer = mdnsServer
			log.Printf("mDNS: Now advertising as %s.local:%d", hostname, portNum)
		}

		// Refresh holding screen to show new URL
		app.showHoldingScreen()

		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":  true,
			"hostname": hostname,
			"url":      fmt.Sprintf("https://%s.local:%s", hostname, app.config.Port),
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handlePlayer handles GET/POST /api/admin/player
func (app *App) handlePlayer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Return player status
		json.NewEncoder(w).Encode(map[string]interface{}{
			"is_running": app.mpv.IsRunning(),
		})

	case http.MethodPost:
		// Launch or restart the player
		var req struct {
			Action string `json:"action"` // "launch" or "restart"
		}
		json.NewDecoder(r.Body).Decode(&req)

		if req.Action == "" {
			req.Action = "launch"
		}

		var err error
		switch req.Action {
		case "restart":
			err = app.mpv.Restart()
		case "launch":
			if app.mpv.IsRunning() {
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":     "ok",
					"message":    "Player is already running",
					"is_running": true,
				})
				return
			}
			err = app.mpv.Start()
		default:
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid action"})
			return
		}

		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": "Failed to " + req.Action + " player: " + err.Error()})
			return
		}

		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "ok",
			"message":    "Player " + req.Action + "ed successfully",
			"is_running": app.mpv.IsRunning(),
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handleDatabase handles GET/POST /api/admin/database - database management
func (app *App) handleDatabase(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Return database stats
		queueState := app.queue.GetState()
		stats := map[string]interface{}{
			"sessions": map[string]interface{}{
				"count": app.sessions.GetSessionCount(),
			},
			"blocked_users": map[string]interface{}{
				"count": app.sessions.GetBlockedUserCount(),
			},
			"search_logs": map[string]interface{}{
				"count": app.library.GetSearchLogCount(),
			},
			"song_history": map[string]interface{}{
				"count": app.library.GetSongHistoryCount(),
			},
			"queue": map[string]interface{}{
				"count": len(queueState.Songs),
			},
		}
		json.NewEncoder(w).Encode(stats)

	case http.MethodPost:
		// Perform database operation
		var req struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
			return
		}

		var err error
		var message string

		switch req.Action {
		case "flush_sessions":
			err = app.sessions.FlushSessions()
			message = "All sessions cleared"
			// Disconnect all WebSocket clients
			app.hub.DisconnectAll("Session data cleared by admin")

		case "flush_blocked":
			err = app.sessions.FlushBlockedUsers()
			message = "All blocked users cleared"

		case "flush_queue":
			app.queue.Clear()
			message = "Queue cleared"

		case "flush_search_logs":
			err = app.library.ClearSearchLogs()
			message = "Search logs cleared"

		case "flush_song_history":
			err = app.library.ClearSongHistory()
			message = "Song history cleared"

		case "flush_all":
			// Flush everything except library songs
			app.sessions.FlushSessions()
			app.sessions.FlushBlockedUsers()
			app.queue.Clear()
			app.library.ClearSearchLogs()
			app.library.ClearSongHistory()
			app.library.ClearSongSelections()
			app.hub.DisconnectAll("All data cleared by admin")
			message = "All data cleared (library songs preserved)"

		default:
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Unknown action: " + req.Action})
			return
		}

		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
			return
		}

		json.NewEncoder(w).Encode(map[string]string{
			"status":  "ok",
			"message": message,
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handleBGM handles GET/POST /api/admin/bgm - background music settings
func (app *App) handleBGM(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Return current BGM settings
		json.NewEncoder(w).Encode(app.getBGMSettings())

	case http.MethodPost:
		// Update BGM settings
		var settings models.BGMSettings
		if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
			return
		}

		// Default to YouTube if source type not specified
		if settings.SourceType == "" {
			settings.SourceType = models.BGMSourceYouTube
		}

		// Update settings
		app.setBGMSettings(settings)
		log.Printf("BGM settings updated: enabled=%v, source=%s, url=%s, volume=%.0f",
			settings.Enabled, settings.SourceType, settings.URL, settings.Volume)

		// Save to config file
		if err := saveConfigValue(map[string]string{
			"BGM_ENABLED": boolToConfig(settings.Enabled),
			"BGM_SOURCE":  string(settings.SourceType),
			"BGM_URL":     settings.URL,
			"BGM_VOLUME":  fmt.Sprintf("%.0f", settings.Volume),
		}); err != nil {
			log.Printf("Warning: Failed to save BGM settings to config: %v", err)
		}

		// If BGM was disabled, stop any active BGM
		if !settings.Enabled && app.isBGMActive() {
			app.stopBGM()
		}

		// Always broadcast state so clients get updated bgm_enabled flag
		app.broadcastState()

		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "ok",
			"settings": app.getBGMSettings(),
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// PlaybackPreset bundles playback, BGM, and feature settings that a named
// preset (Party/KJ) controls. The frontend uses the same value set to decide
// when the current state is "Custom" rather than one of the named presets.
type PlaybackPreset struct {
	Name              string              `json:"name"`
	Label             string              `json:"label"`
	Mode              models.PlaybackMode `json:"mode"`
	CountdownTimer    int                 `json:"countdown_timer"`
	AutoplayDelay     int                 `json:"autoplay_delay"`
	BGMVolume         float64             `json:"bgm_volume"`
	SingerNameOverlay bool                `json:"singer_name_overlay"`
	FairRotation      bool                `json:"fair_rotation"`
}

// playbackPresets is the single source of truth for named preset values.
// Keep this in sync with the preset matcher in the frontend admin UI.
var playbackPresets = map[string]PlaybackPreset{
	"party": {
		Name:              "party",
		Label:             "Party",
		Mode:              models.PlaybackModeAutoplay,
		CountdownTimer:    5,
		AutoplayDelay:     0,
		BGMVolume:         40,
		SingerNameOverlay: false,
		FairRotation:      false,
	},
	"kj": {
		Name:              "kj",
		Label:             "KJ",
		Mode:              models.PlaybackModeAdmin,
		CountdownTimer:    15,
		AutoplayDelay:     0,
		BGMVolume:         30,
		SingerNameOverlay: true,
		FairRotation:      true,
	},
}

// handlePlaybackPreset handles GET/POST /api/admin/preset.
// GET returns the list of presets so the frontend can render the selector and
// detect which preset (if any) matches the current state. POST with
// `{"name": "party"|"kj"}` atomically applies all the settings in that preset.
func (app *App) handlePlaybackPreset(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		list := make([]PlaybackPreset, 0, len(playbackPresets))
		for _, p := range playbackPresets {
			list = append(list, p)
		}
		// Stable order: party, kj
		sort.Slice(list, func(i, j int) bool {
			if list[i].Name == "party" {
				return true
			}
			if list[j].Name == "party" {
				return false
			}
			return list[i].Name < list[j].Name
		})
		json.NewEncoder(w).Encode(map[string]interface{}{
			"presets": list,
		})

	case http.MethodPost:
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
			return
		}
		preset, ok := playbackPresets[strings.ToLower(body.Name)]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"message": "Unknown preset: " + body.Name})
			return
		}

		// Apply playback config (mode, countdown, delay)
		app.setPlaybackConfig(models.PlaybackConfig{
			Mode:           preset.Mode,
			CountdownTimer: preset.CountdownTimer,
			AutoplayDelay:  preset.AutoplayDelay,
		})

		// Apply feature settings (singer name overlay, fair rotation)
		app.config.SingerNameOverlay = preset.SingerNameOverlay
		app.config.FairRotationEnabled = preset.FairRotation
		app.queue.SetFairRotation(preset.FairRotation)

		// Apply BGM volume — preserve URL/source/enabled from existing settings
		existing := app.getBGMSettings()
		existing.Volume = preset.BGMVolume
		app.setBGMSettings(existing)
		// If BGM is currently playing, nudge the live mpv volume so the change
		// is audible immediately rather than on next BGM start.
		if app.isBGMActive() {
			if err := app.mpv.SetVolume(preset.BGMVolume); err != nil {
				log.Printf("preset: failed to update live BGM volume: %v", err)
			}
		}

		// Persist to config file so the preset choice survives a restart.
		_ = saveConfigValue(map[string]string{
			"PLAYBACK_MODE":         string(preset.Mode),
			"COUNTDOWN_TIMER":       fmt.Sprintf("%d", preset.CountdownTimer),
			"AUTOPLAY_DELAY":        fmt.Sprintf("%d", preset.AutoplayDelay),
			"BGM_VOLUME":            fmt.Sprintf("%.0f", preset.BGMVolume),
			"SINGER_NAME_OVERLAY":   boolToConfig(preset.SingerNameOverlay),
			"FAIR_ROTATION_ENABLED": boolToConfig(preset.FairRotation),
		})

		log.Printf("Playback preset applied: %s (mode=%s, countdown=%ds, bgm_volume=%.0f, overlay=%v, rotation=%v)",
			preset.Name, preset.Mode, preset.CountdownTimer, preset.BGMVolume,
			preset.SingerNameOverlay, preset.FairRotation)

		app.broadcastState()

		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"applied": preset,
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handlePlaybackHealth handles GET /api/admin/playback-health.
// Returns the current set of invariants (pass/fail) plus the recent watchdog
// event log. Used by the Diagnostics UI to show "is the playback pipeline
// happy right now?".
func (app *App) handlePlaybackHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	invariants := app.evaluateHealth()
	allOk := true
	for _, inv := range invariants {
		if !inv.Ok {
			allOk = false
			break
		}
	}

	current := app.queue.Current()
	player, _ := app.mpv.GetState()
	app.countdownMu.Lock()
	cd := app.countdown
	app.countdownMu.Unlock()

	json.NewEncoder(w).Encode(map[string]interface{}{
		"healthy":    allOk,
		"invariants": invariants,
		"snapshot": map[string]interface{}{
			"current_song":           current,
			"is_playing":             player.IsPlaying,
			"idle":                   app.isIdle(),
			"bgm_active":             app.isBGMActive(),
			"countdown":              cd,
			"mpv_running":            app.mpv.IsRunning(),
			"yt_download_cancel_set": app.ytDownloadWaitActive(),
		},
		"events": app.recentWatchdogEvents(),
	})
}

// handlePlaybackRecover handles POST /api/admin/playback-recover.
// Body: {"action": "kick"|"restart-mpv"|"nuclear"}. Applies the requested
// manual recovery. The admin UI exposes these as buttons in Diagnostics.
func (app *App) handlePlaybackRecover(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request"})
		return
	}
	msg, err := app.recoverPlayback(body.Action)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"message": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": msg,
	})
}

// handleHoldingMessage handles GET /api/admin/holding-message - get current holding screen message
func (app *App) handleHoldingMessage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	app.holdingMessageMu.RLock()
	message := app.holdingMessage
	app.holdingMessageMu.RUnlock()

	json.NewEncoder(w).Encode(map[string]string{"message": message})
}

// handleIcecastStreams handles GET /api/admin/icecast-streams - returns popular Icecast music streams
func (app *App) handleIcecastStreams(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	// Curated list of popular music-only Icecast streams (no presenters/talk)
	// These are reliable, high-quality streams focused on instrumental/background music
	streams := []models.IcecastStream{
		// SomaFM streams - excellent quality, no ads, instrumental/ambient
		{
			Name:        "SomaFM - Groove Salad",
			URL:         "https://ice1.somafm.com/groovesalad-128-mp3",
			Genre:       "Ambient/Downtempo",
			Description: "Chill ambient/downtempo beats, perfect background music",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Drone Zone",
			URL:         "https://ice1.somafm.com/dronezone-128-mp3",
			Genre:       "Ambient/Space",
			Description: "Ambient soundscapes for space exploration",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Space Station",
			URL:         "https://ice1.somafm.com/spacestation-128-mp3",
			Genre:       "Ambient/Electronic",
			Description: "Spaced-out ambient and mid-tempo electronic",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Deep Space One",
			URL:         "https://ice1.somafm.com/deepspaceone-128-mp3",
			Genre:       "Ambient/Experimental",
			Description: "Deep ambient electronic exploration",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Suburbs of Goa",
			URL:         "https://ice1.somafm.com/suburbsofgoa-128-mp3",
			Genre:       "World/Ambient",
			Description: "Desi-influenced Asian world beats and beyond",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Lush",
			URL:         "https://ice1.somafm.com/lush-128-mp3",
			Genre:       "Electronic/Downtempo",
			Description: "Sensuous, mellow electronic vocals",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Boot Liquor",
			URL:         "https://ice1.somafm.com/bootliquor-128-mp3",
			Genre:       "Americana/Country",
			Description: "Americana roots music for dusty back roads",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Secret Agent",
			URL:         "https://ice1.somafm.com/secretagent-128-mp3",
			Genre:       "Lounge/Jazz",
			Description: "Spy-themed lounge, exotica and jazz",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Illinois Street Lounge",
			URL:         "https://ice1.somafm.com/illstreet-128-mp3",
			Genre:       "Lounge/Exotica",
			Description: "Classic bachelor pad, retro-modern exotica",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Cliqhop IDM",
			URL:         "https://ice1.somafm.com/cliqhop-128-mp3",
			Genre:       "Electronic/IDM",
			Description: "Blips and bleeps with a beat",
			Bitrate:     128,
			Format:      "MP3",
		},
		// Radio Paradise - high quality eclectic mix
		{
			Name:        "Radio Paradise - Main Mix",
			URL:         "https://stream.radioparadise.com/aac-128",
			Genre:       "Eclectic/Rock",
			Description: "Eclectic mix of rock, world, and electronic",
			Bitrate:     128,
			Format:      "AAC",
		},
		{
			Name:        "Radio Paradise - Mellow",
			URL:         "https://stream.radioparadise.com/mellow-128",
			Genre:       "Mellow/Acoustic",
			Description: "Softer, acoustic selections",
			Bitrate:     128,
			Format:      "AAC",
		},
		// Jazz streams
		{
			Name:        "SomaFM - Jazz Riot",
			URL:         "https://ice1.somafm.com/jazzriot-128-mp3",
			Genre:       "Jazz",
			Description: "Jazz from the classic era to modern",
			Bitrate:     128,
			Format:      "MP3",
		},
		// Classical
		{
			Name:        "WCPE Classical",
			URL:         "https://audio-ogg.ibiblio.org:8000/wcpe.ogg",
			Genre:       "Classical",
			Description: "24/7 classical music, no interruptions",
			Bitrate:     128,
			Format:      "OGG",
		},
		// Chillout/Lo-fi
		{
			Name:        "SomaFM - DEF CON Radio",
			URL:         "https://ice1.somafm.com/defcon-128-mp3",
			Genre:       "Electronic/Hacker",
			Description: "Music for hacking - electronic and synth",
			Bitrate:     128,
			Format:      "MP3",
		},
		{
			Name:        "SomaFM - Beat Blender",
			URL:         "https://ice1.somafm.com/beatblender-128-mp3",
			Genre:       "Electronic/Trip-hop",
			Description: "Deep house and downtempo chill",
			Bitrate:     128,
			Format:      "MP3",
		},
	}

	json.NewEncoder(w).Encode(streams)
}

// handleBrowseDirs handles GET /api/admin/browse-dirs - list directories for file browser
func (app *App) handleBrowseDirs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	// Get path from query parameter, default to user's home directory
	path := r.URL.Query().Get("path")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			http.Error(w, "Failed to get home directory", http.StatusInternalServerError)
			return
		}
		path = home
	}

	// Clean and resolve the path
	path = filepath.Clean(path)

	// Check if path exists and is a directory
	info, err := os.Stat(path)
	if err != nil {
		http.Error(w, "Path not found: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !info.IsDir() {
		http.Error(w, "Path is not a directory", http.StatusBadRequest)
		return
	}

	// Read directory contents
	entries, err := os.ReadDir(path)
	if err != nil {
		http.Error(w, "Failed to read directory: "+err.Error(), http.StatusInternalServerError)
		return
	}

	type DirEntry struct {
		Name  string `json:"name"`
		Path  string `json:"path"`
		IsDir bool   `json:"is_dir"`
	}

	dirs := make([]DirEntry, 0)
	for _, entry := range entries {
		// Only include directories, skip hidden files (starting with .)
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			dirs = append(dirs, DirEntry{
				Name:  entry.Name(),
				Path:  filepath.Join(path, entry.Name()),
				IsDir: true,
			})
		}
	}

	// Sort alphabetically
	sort.Slice(dirs, func(i, j int) bool {
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})

	response := struct {
		Current string     `json:"current"`
		Parent  string     `json:"parent"`
		Dirs    []DirEntry `json:"dirs"`
	}{
		Current: path,
		Parent:  filepath.Dir(path),
		Dirs:    dirs,
	}

	json.NewEncoder(w).Encode(response)
}

// refreshDiagnostics updates the cached diagnostics info
func (app *App) refreshDiagnostics() {
	app.diagnosticsMu.Lock()
	defer app.diagnosticsMu.Unlock()

	app.diagnostics.PortChecks = app.checkPorts()
	app.diagnostics.Displays = getConnectedDisplays()
	app.diagnostics.FirewallEnabled, app.diagnostics.FirewallStatus = checkFirewallStatus()

	// Check yt-dlp (version + staleness when the downloader is available)
	app.diagnostics.YtDlpStale = false
	app.diagnostics.YtDlpWarning = ""
	if app.ytDownloader != nil {
		vi := app.ytDownloader.CheckVersion()
		app.diagnostics.YtDlpInstalled = vi.Installed
		app.diagnostics.YtDlpVersion = vi.Version
		app.diagnostics.YtDlpStale = vi.Stale
		app.diagnostics.YtDlpWarning = vi.Warning
	} else if version, err := ytdl.CheckInstalled(); err == nil {
		app.diagnostics.YtDlpInstalled = true
		app.diagnostics.YtDlpVersion = version
	} else {
		app.diagnostics.YtDlpInstalled = false
		app.diagnostics.YtDlpVersion = ""
	}

	log.Printf("Diagnostics refreshed: %d ports checked, %d displays found, yt-dlp=%v stale=%v",
		len(app.diagnostics.PortChecks), len(app.diagnostics.Displays), app.diagnostics.YtDlpInstalled, app.diagnostics.YtDlpStale)
	if app.diagnostics.YtDlpStale {
		log.Printf("WARNING: yt-dlp is stale — %s", app.diagnostics.YtDlpWarning)
	}
}

// getDiagnostics returns the cached diagnostics info
func (app *App) getDiagnostics() DiagnosticsInfo {
	app.diagnosticsMu.RLock()
	defer app.diagnosticsMu.RUnlock()
	return app.diagnostics
}

// handleDiagnostics handles GET/POST /api/admin/diagnostics
func (app *App) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Return cached diagnostics
		json.NewEncoder(w).Encode(app.getDiagnostics())

	case http.MethodPost:
		// Refresh diagnostics and return updated data
		app.refreshDiagnostics()
		json.NewEncoder(w).Encode(app.getDiagnostics())

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// checkPorts checks if the server ports are accessible
func (app *App) checkPorts() []PortCheck {
	var checks []PortCheck

	// Check HTTPS port
	httpsPort := 8443 // Default
	if app.config.Port != "" {
		if p, err := strconv.Atoi(app.config.Port); err == nil {
			httpsPort = p
		}
	}

	checks = append(checks, checkPort(httpsPort, "tcp", "HTTPS Server"))

	// Check HTTP redirect port
	httpPort := 8080 // Default
	if app.config.HTTPPort != "" {
		if p, err := strconv.Atoi(app.config.HTTPPort); err == nil {
			httpPort = p
		}
	}

	checks = append(checks, checkPort(httpPort, "tcp", "HTTP Redirect"))

	return checks
}

// checkPort attempts to connect to a port
func checkPort(port int, protocol, description string) PortCheck {
	check := PortCheck{
		Port:        port,
		Protocol:    protocol,
		Description: description,
	}

	// Try to connect to localhost
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	conn, err := net.DialTimeout(protocol, addr, 2*time.Second)
	if err != nil {
		check.Status = "closed"
		check.Error = err.Error()
	} else {
		check.Status = "open"
		conn.Close()
	}

	return check
}

// getConnectedDisplays returns info about connected displays
func getConnectedDisplays() []DisplayInfo {
	var displays []DisplayInfo

	switch runtime.GOOS {
	case "darwin":
		displays = getDisplaysMacOS()
	case "linux":
		displays = getDisplaysLinux()
	case "windows":
		displays = getDisplaysWindows()
	}

	return displays
}

// getDisplaysMacOS gets display info on macOS using system_profiler
func getDisplaysMacOS() []DisplayInfo {
	var displays []DisplayInfo

	cmd := exec.Command("system_profiler", "SPDisplaysDataType", "-json")
	output, err := cmd.Output()
	if err != nil {
		log.Printf("Failed to get display info: %v", err)
		return displays
	}

	// Parse JSON output
	var data map[string]interface{}
	if err := json.Unmarshal(output, &data); err != nil {
		log.Printf("Failed to parse display info: %v", err)
		return displays
	}

	// Navigate to displays
	if spDisplays, ok := data["SPDisplaysDataType"].([]interface{}); ok {
		for _, gpu := range spDisplays {
			if gpuMap, ok := gpu.(map[string]interface{}); ok {
				// Get displays connected to this GPU
				if ndrvs, ok := gpuMap["spdisplays_ndrvs"].([]interface{}); ok {
					for i, disp := range ndrvs {
						if dispMap, ok := disp.(map[string]interface{}); ok {
							display := DisplayInfo{}

							if name, ok := dispMap["_name"].(string); ok {
								display.Name = name
							}

							// Get resolution
							if res, ok := dispMap["_spdisplays_resolution"].(string); ok {
								display.Resolution = res
							} else if res, ok := dispMap["spdisplays_resolution"].(string); ok {
								display.Resolution = res
							}

							// Determine connection type
							if conn, ok := dispMap["spdisplays_connection_type"].(string); ok {
								display.Connection = conn
							}

							// Check if it's the main display
							if main, ok := dispMap["spdisplays_main"].(string); ok && main == "spdisplays_yes" {
								display.Main = true
							}

							// Determine type
							if dispMap["spdisplays_display_type"] != nil {
								display.Type = "external"
							} else {
								display.Type = "built-in"
							}

							// Only add if we have a name
							if display.Name != "" || i == 0 {
								if display.Name == "" {
									display.Name = fmt.Sprintf("Display %d", i+1)
								}
								displays = append(displays, display)
							}
						}
					}
				}
			}
		}
	}

	return displays
}

// getDisplaysLinux gets display info on Linux using xrandr
func getDisplaysLinux() []DisplayInfo {
	var displays []DisplayInfo

	cmd := exec.Command("xrandr", "--query")
	output, err := cmd.Output()
	if err != nil {
		return displays
	}

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, " connected") {
			parts := strings.Fields(line)
			if len(parts) >= 3 {
				display := DisplayInfo{
					Name:       parts[0],
					Connection: parts[0],
				}

				// Look for resolution (e.g., "1920x1080+0+0")
				for _, part := range parts {
					if strings.Contains(part, "x") && strings.Contains(part, "+") {
						resParts := strings.Split(part, "+")
						if len(resParts) > 0 {
							display.Resolution = resParts[0]
						}
						break
					}
				}

				if strings.Contains(line, "primary") {
					display.Main = true
				}

				displays = append(displays, display)
			}
		}
	}

	return displays
}

// getDisplaysWindows gets display info on Windows using PowerShell
func getDisplaysWindows() []DisplayInfo {
	var displays []DisplayInfo

	// Use PowerShell to query WMI for monitor information
	psScript := `
Get-CimInstance -Namespace root\wmi -ClassName WmiMonitorBasicDisplayParams -ErrorAction SilentlyContinue | ForEach-Object {
    $id = $_.InstanceName
    $connInfo = Get-CimInstance -Namespace root\wmi -ClassName WmiMonitorConnectionParams -ErrorAction SilentlyContinue | Where-Object { $_.InstanceName -eq $id }
    $connType = if ($connInfo) { $connInfo.VideoOutputTechnology } else { -1 }
    [PSCustomObject]@{
        Name = $_.InstanceName
        Active = $_.Active
        MaxHorizontalImageSize = $_.MaxHorizontalImageSize
        MaxVerticalImageSize = $_.MaxVerticalImageSize
        ConnectionType = $connType
    }
} | ConvertTo-Json -Compress
`
	cmd := exec.Command("powershell", "-NoProfile", "-Command", psScript)
	output, err := cmd.Output()
	if err != nil {
		// Fallback: try to get basic display info from Win32_VideoController
		return getDisplaysWindowsFallback()
	}

	// Parse JSON output
	outputStr := strings.TrimSpace(string(output))
	if outputStr == "" || outputStr == "null" {
		return getDisplaysWindowsFallback()
	}

	// Handle single object vs array
	var monitors []map[string]interface{}
	if strings.HasPrefix(outputStr, "[") {
		if err := json.Unmarshal([]byte(outputStr), &monitors); err != nil {
			return getDisplaysWindowsFallback()
		}
	} else {
		var single map[string]interface{}
		if err := json.Unmarshal([]byte(outputStr), &single); err != nil {
			return getDisplaysWindowsFallback()
		}
		monitors = []map[string]interface{}{single}
	}

	for i, mon := range monitors {
		display := DisplayInfo{
			Name: fmt.Sprintf("Display %d", i+1),
		}

		if name, ok := mon["Name"].(string); ok && name != "" {
			// Clean up the instance name
			parts := strings.Split(name, "\\")
			if len(parts) > 1 {
				display.Name = parts[1]
			}
		}

		// Calculate resolution from physical size (approximate)
		if h, ok := mon["MaxHorizontalImageSize"].(float64); ok {
			if v, ok := mon["MaxVerticalImageSize"].(float64); ok {
				if h > 0 && v > 0 {
					display.Resolution = fmt.Sprintf("%dcm x %dcm", int(h), int(v))
				}
			}
		}

		// Determine connection type
		if connType, ok := mon["ConnectionType"].(float64); ok {
			switch int(connType) {
			case 0:
				display.Connection = "VGA"
			case 4:
				display.Connection = "DVI"
			case 5:
				display.Connection = "HDMI"
			case 10:
				display.Connection = "DisplayPort"
			case -1:
				display.Connection = "Internal"
				display.Type = "built-in"
			default:
				display.Connection = "Other"
			}
		}

		if display.Type == "" {
			display.Type = "external"
		}

		// First display is typically the main one
		if i == 0 {
			display.Main = true
		}

		displays = append(displays, display)
	}

	return displays
}

// getDisplaysWindowsFallback uses Win32_VideoController as fallback
func getDisplaysWindowsFallback() []DisplayInfo {
	var displays []DisplayInfo

	psScript := `Get-CimInstance Win32_VideoController | Select-Object Name, CurrentHorizontalResolution, CurrentVerticalResolution | ConvertTo-Json -Compress`
	cmd := exec.Command("powershell", "-NoProfile", "-Command", psScript)
	output, err := cmd.Output()
	if err != nil {
		return displays
	}

	outputStr := strings.TrimSpace(string(output))
	if outputStr == "" || outputStr == "null" {
		return displays
	}

	var controllers []map[string]interface{}
	if strings.HasPrefix(outputStr, "[") {
		json.Unmarshal([]byte(outputStr), &controllers)
	} else {
		var single map[string]interface{}
		if err := json.Unmarshal([]byte(outputStr), &single); err == nil {
			controllers = []map[string]interface{}{single}
		}
	}

	for i, ctrl := range controllers {
		display := DisplayInfo{
			Name: fmt.Sprintf("Display %d", i+1),
			Type: "external",
		}

		if name, ok := ctrl["Name"].(string); ok {
			display.Name = name
		}

		if h, ok := ctrl["CurrentHorizontalResolution"].(float64); ok {
			if v, ok := ctrl["CurrentVerticalResolution"].(float64); ok {
				display.Resolution = fmt.Sprintf("%d x %d", int(h), int(v))
			}
		}

		if i == 0 {
			display.Main = true
		}

		displays = append(displays, display)
	}

	return displays
}

// checkFirewallStatus checks the system firewall status
func checkFirewallStatus() (enabled bool, status string) {
	switch runtime.GOOS {
	case "darwin":
		// macOS: check Application Firewall status
		cmd := exec.Command("/usr/libexec/ApplicationFirewall/socketfilterfw", "--getglobalstate")
		output, err := cmd.Output()
		if err != nil {
			return false, "Unable to check firewall status"
		}

		outputStr := string(output)
		if strings.Contains(outputStr, "enabled") {
			return true, "Application Firewall is enabled"
		}
		return false, "Application Firewall is disabled"

	case "linux":
		// Linux: check ufw or iptables
		cmd := exec.Command("ufw", "status")
		output, err := cmd.Output()
		if err == nil {
			if strings.Contains(string(output), "active") {
				return true, "UFW firewall is active"
			}
			return false, "UFW firewall is inactive"
		}

		// Try iptables
		cmd = exec.Command("iptables", "-L", "-n")
		_, err = cmd.Output()
		if err == nil {
			return true, "iptables is configured"
		}
		return false, "Unable to determine firewall status"

	case "windows":
		// Windows: check Windows Firewall status using netsh
		cmd := exec.Command("netsh", "advfirewall", "show", "allprofiles", "state")
		output, err := cmd.Output()
		if err != nil {
			return false, "Unable to check firewall status"
		}

		outputStr := string(output)
		if strings.Contains(outputStr, "ON") {
			return true, "Windows Firewall is enabled"
		}
		return false, "Windows Firewall is disabled"
	}

	return false, "Firewall check not supported on this OS"
}

// MPVStatus represents the status of the mpv installation
type MPVStatus struct {
	Installed       bool   `json:"installed"`
	Version         string `json:"version,omitempty"`
	Path            string `json:"path,omitempty"`
	Error           string `json:"error,omitempty"`
	Platform        string `json:"platform"`
	InstallCommand  string `json:"install_command"`
	InstallMethod   string `json:"install_method"`
	DownloadURL     string `json:"download_url"`
	AlternativeNote string `json:"alternative_note,omitempty"`
}

// handleMPVCheck handles GET /api/admin/mpv-check
// Returns the status of the mpv installation and platform-specific install instructions
func (app *App) handleMPVCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	status := MPVStatus{
		Platform: runtime.GOOS,
	}

	// Set platform-specific installation instructions
	switch runtime.GOOS {
	case "darwin":
		status.InstallCommand = "brew install mpv"
		status.InstallMethod = "Homebrew"
		status.DownloadURL = "https://mpv.io/installation/"
		status.AlternativeNote = "If you don't have Homebrew, install it from https://brew.sh first, or download mpv directly from the website."
	case "linux":
		// Try to detect distro
		distro := detectLinuxDistro()
		switch distro {
		case "debian", "ubuntu":
			status.InstallCommand = "sudo apt install mpv"
			status.InstallMethod = "APT"
		case "fedora":
			status.InstallCommand = "sudo dnf install mpv"
			status.InstallMethod = "DNF"
		case "arch":
			status.InstallCommand = "sudo pacman -S mpv"
			status.InstallMethod = "Pacman"
		default:
			status.InstallCommand = "sudo apt install mpv"
			status.InstallMethod = "Package Manager"
			status.AlternativeNote = "Command shown is for Debian/Ubuntu. Use your distro's package manager."
		}
		status.DownloadURL = "https://mpv.io/installation/"
	case "windows":
		status.InstallCommand = "winget install shinchiro.mpv"
		status.InstallMethod = "Chocolatey"
		status.DownloadURL = "https://mpv.io/installation/"
		status.AlternativeNote = "You can also download mpv directly from the website and add it to your PATH."
	default:
		status.InstallCommand = ""
		status.InstallMethod = "Manual"
		status.DownloadURL = "https://mpv.io/installation/"
	}

	// Check if mpv is installed
	executable := app.config.VideoPlayer
	if executable == "" {
		executable = "mpv"
	}

	// Try to find mpv in PATH or at the specified path
	mpvPath, err := exec.LookPath(executable)
	if err != nil {
		status.Installed = false
		status.Error = fmt.Sprintf("mpv not found: %v", err)
		json.NewEncoder(w).Encode(status)
		return
	}

	status.Path = mpvPath

	// Get mpv version
	cmd := exec.Command(mpvPath, "--version")
	output, err := cmd.Output()
	if err != nil {
		status.Installed = false
		status.Error = fmt.Sprintf("mpv found but failed to get version: %v", err)
		json.NewEncoder(w).Encode(status)
		return
	}

	// Parse version from output (first line usually contains "mpv X.X.X ...")
	lines := strings.Split(string(output), "\n")
	if len(lines) > 0 {
		// Extract version from first line
		firstLine := strings.TrimSpace(lines[0])
		if strings.HasPrefix(firstLine, "mpv") {
			status.Version = firstLine
		} else {
			status.Version = "unknown"
		}
	}

	status.Installed = true
	json.NewEncoder(w).Encode(status)
}

// YtDlpStatus represents the yt-dlp installation status and install instructions
type YtDlpStatus struct {
	Installed       bool   `json:"installed"`
	Version         string `json:"version,omitempty"`
	Path            string `json:"path,omitempty"`
	Stale           bool   `json:"stale"`
	Warning         string `json:"warning,omitempty"`
	Error           string `json:"error,omitempty"`
	Platform        string `json:"platform"`
	InstallCommand  string `json:"install_command"`
	InstallMethod   string `json:"install_method"`
	DownloadURL     string `json:"download_url"`
	AlternativeNote string `json:"alternative_note,omitempty"`
}

// handleYtDlpCheck handles GET /api/admin/ytdlp-check
func (app *App) handleYtDlpCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	status := YtDlpStatus{
		Platform:    runtime.GOOS,
		DownloadURL: "https://github.com/yt-dlp/yt-dlp#installation",
	}

	switch runtime.GOOS {
	case "darwin":
		status.InstallCommand = "brew install yt-dlp ffmpeg deno"
		status.InstallMethod = "Homebrew"
		status.AlternativeNote = "yt-dlp also needs ffmpeg (merging) and a JavaScript runtime such as deno. Alternative: pipx install \"yt-dlp[default]\". Keep it updated: brew upgrade yt-dlp"
	case "linux":
		distro := detectLinuxDistro()
		switch distro {
		case "debian", "ubuntu":
			status.InstallCommand = "sudo apt install pipx ffmpeg && pipx install \"yt-dlp[default]\" && pipx ensurepath"
			status.InstallMethod = "pipx"
			status.AlternativeNote = "Debian/Ubuntu's apt yt-dlp is months old and fails with HTTP 403; use pipx or the standalone binary from https://github.com/yt-dlp/yt-dlp/releases/latest. Also install a JavaScript runtime (deno: curl -fsSL https://deno.land/install.sh | sh). Update with: pipx upgrade yt-dlp"
		case "fedora":
			status.InstallCommand = "sudo dnf install yt-dlp ffmpeg deno"
			status.InstallMethod = "DNF"
			status.AlternativeNote = "If the packaged yt-dlp is older than ~90 days use pipx install \"yt-dlp[default]\" instead."
		case "arch":
			status.InstallCommand = "sudo pacman -S yt-dlp ffmpeg deno"
			status.InstallMethod = "Pacman"
		default:
			status.InstallCommand = "pipx install \"yt-dlp[default]\""
			status.InstallMethod = "pipx"
			status.AlternativeNote = "Also install ffmpeg and a JavaScript runtime (deno or Node 22+) with your distro's package manager."
		}
	case "windows":
		status.InstallCommand = "winget install yt-dlp.yt-dlp Gyan.FFmpeg DenoLand.Deno"
		status.InstallMethod = "winget"
		status.AlternativeNote = "Alternatives: scoop install yt-dlp ffmpeg deno, or choco install yt-dlp ffmpeg deno. Update with: winget upgrade yt-dlp.yt-dlp"
	default:
		status.InstallCommand = "pipx install \"yt-dlp[default]\""
		status.InstallMethod = "pipx"
	}

	// Preferred: the live downloader knows the exact binary it runs and
	// whether that version is too old to work with YouTube anymore.
	if app.ytDownloader != nil {
		vi := app.ytDownloader.CheckVersion()
		status.Installed = vi.Installed
		status.Version = vi.Version
		status.Path = vi.Path
		status.Stale = vi.Stale
		status.Warning = vi.Warning
		if !vi.Installed {
			status.Error = vi.Warning
			if status.Error == "" {
				status.Error = "yt-dlp check failed"
			}
		}
		json.NewEncoder(w).Encode(status)
		return
	}

	// No downloader (yt-dlp wasn't found at startup): probe PATH / YTDLP_PATH now
	ytdlpPath, err := exec.LookPath("yt-dlp")
	if err != nil && app.config.YtDlpPath != "" {
		if _, statErr := os.Stat(app.config.YtDlpPath); statErr == nil {
			ytdlpPath, err = app.config.YtDlpPath, nil
		}
	}
	if err != nil {
		status.Installed = false
		status.Error = "yt-dlp not found in PATH (set YTDLP_PATH in the config file if it is installed outside PATH, e.g. /opt/local/bin or /opt/homebrew/bin)"
		json.NewEncoder(w).Encode(status)
		return
	}

	status.Path = ytdlpPath

	// Get version
	cmd := exec.Command(ytdlpPath, "--version")
	output, err := cmd.Output()
	if err != nil {
		status.Installed = false
		status.Error = fmt.Sprintf("yt-dlp found but failed to get version: %v", err)
		json.NewEncoder(w).Encode(status)
		return
	}

	status.Version = strings.TrimSpace(string(output))
	status.Installed = true
	json.NewEncoder(w).Encode(status)
}

// detectLinuxDistro attempts to detect the Linux distribution
func detectLinuxDistro() string {
	// Try /etc/os-release first (most modern distros)
	data, err := os.ReadFile("/etc/os-release")
	if err == nil {
		content := strings.ToLower(string(data))
		if strings.Contains(content, "ubuntu") {
			return "ubuntu"
		}
		if strings.Contains(content, "debian") {
			return "debian"
		}
		if strings.Contains(content, "fedora") {
			return "fedora"
		}
		if strings.Contains(content, "arch") {
			return "arch"
		}
		if strings.Contains(content, "centos") || strings.Contains(content, "rhel") {
			return "fedora" // Uses dnf/yum
		}
	}

	// Fallback: check for package managers
	if _, err := exec.LookPath("apt"); err == nil {
		return "debian"
	}
	if _, err := exec.LookPath("dnf"); err == nil {
		return "fedora"
	}
	if _, err := exec.LookPath("pacman"); err == nil {
		return "arch"
	}

	return "unknown"
}
