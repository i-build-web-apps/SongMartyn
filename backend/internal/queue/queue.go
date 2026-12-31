package queue

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"sync"
	"time"

	_ "modernc.org/sqlite"
	"songmartyn/pkg/models"
)

// Manager handles the song queue with persistence.
//
// Persistence model: the SQLite `queue` table stores queue ENTRIES, not songs.
// Each row has its own surrogate key (entry_id) and an `ordinal` giving its
// index in the in-memory slice. The same song ID may therefore appear in
// several rows (e.g. once in history and once upcoming). Every mutation
// rewrites the whole table inside a single transaction; a party queue is
// small enough that this is cheap and it avoids any per-row id bookkeeping.
type Manager struct {
	db           *sql.DB
	songs        []models.Song
	position     int
	fairRotation bool // Use round-robin queue instead of FIFO
	mu           sync.RWMutex

	// Callbacks
	onChange func()
}

// NewManager creates a new queue manager with SQLite persistence
func NewManager(dbPath string) (*Manager, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	// All writes happen under m.mu, so a single connection is sufficient and
	// avoids SQLITE_BUSY between pooled connections.
	db.SetMaxOpenConns(1)

	if err := initSchema(db); err != nil {
		db.Close()
		return nil, err
	}

	m := &Manager{
		db:    db,
		songs: []models.Song{},
	}

	// Load existing queue
	if err := m.loadQueue(); err != nil {
		db.Close()
		return nil, err
	}

	return m, nil
}

// createQueueTableSQL is the current (entry-based) schema for the queue table.
const createQueueTableSQL = `
	CREATE TABLE IF NOT EXISTS queue (
		entry_id INTEGER PRIMARY KEY AUTOINCREMENT,
		ordinal INTEGER NOT NULL,
		id TEXT NOT NULL,
		title TEXT,
		artist TEXT,
		duration INTEGER,
		thumbnail_url TEXT,
		video_url TEXT,
		vocal_path TEXT,
		instr_path TEXT,
		vocal_assist TEXT DEFAULT 'OFF',
		added_by TEXT,
		added_at DATETIME,
		cdg_path TEXT DEFAULT '',
		audio_path TEXT DEFAULT ''
	)
`

// initSchema creates the tables, migrating a legacy song-keyed queue table if present.
func initSchema(db *sql.DB) error {
	// Queue state table (position)
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS queue_state (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			position INTEGER DEFAULT 0
		)
	`); err != nil {
		return err
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO queue_state (id, position) VALUES (1, 0)`); err != nil {
		return err
	}

	cols, err := tableColumns(db, "queue")
	if err != nil {
		return err
	}

	if len(cols) > 0 && !cols["entry_id"] {
		// Old schema: `id TEXT PRIMARY KEY` keyed by song id, ordered by queue_order.
		return migrateLegacyQueue(db, cols)
	}

	_, err = db.Exec(createQueueTableSQL)
	return err
}

// tableColumns returns the set of column names for a table (empty if the table does not exist).
func tableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := map[string]bool{}
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

// migrateLegacyQueue converts the old song-keyed `queue` table into the entry-based
// schema, preserving the stored order (queue_order, then rowid as a tie-breaker).
func migrateLegacyQueue(db *sql.DB, cols map[string]bool) error {
	// Build a SELECT that tolerates very old DBs lacking some columns.
	col := func(name, fallback string) string {
		if cols[name] {
			return fmt.Sprintf("COALESCE(%s, %s)", name, fallback)
		}
		return fallback
	}
	selectSQL := fmt.Sprintf(`
		SELECT %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s
		FROM queue
		ORDER BY %s ASC, rowid ASC
	`,
		col("id", "''"),
		col("title", "''"),
		col("artist", "''"),
		col("duration", "0"),
		col("thumbnail_url", "''"),
		col("video_url", "''"),
		col("vocal_path", "''"),
		col("instr_path", "''"),
		col("vocal_assist", "'OFF'"),
		col("added_by", "''"),
		col("added_at", "''"),
		col("cdg_path", "''"),
		col("audio_path", "''"),
		col("queue_order", "0"),
	)

	type legacyRow struct {
		id, title, artist, thumb, video, vocal, instr, assist, addedBy, addedAt, cdg, audio string
		duration                                                                            int
	}
	var legacy []legacyRow

	rows, err := db.Query(selectSQL)
	if err != nil {
		return fmt.Errorf("read legacy queue: %w", err)
	}
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.id, &r.title, &r.artist, &r.duration, &r.thumb, &r.video,
			&r.vocal, &r.instr, &r.assist, &r.addedBy, &r.addedAt, &r.cdg, &r.audio); err != nil {
			rows.Close()
			return fmt.Errorf("scan legacy queue: %w", err)
		}
		legacy = append(legacy, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`ALTER TABLE queue RENAME TO queue_legacy`); err != nil {
		return fmt.Errorf("rename legacy queue: %w", err)
	}
	if _, err := tx.Exec(createQueueTableSQL); err != nil {
		return fmt.Errorf("create queue table: %w", err)
	}

	stmt, err := tx.Prepare(insertEntrySQL)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i, r := range legacy {
		if _, err := stmt.Exec(i, r.id, r.title, r.artist, r.duration, r.thumb, r.video,
			r.vocal, r.instr, r.assist, r.addedBy, r.addedAt, r.cdg, r.audio); err != nil {
			return fmt.Errorf("copy legacy row %d: %w", i, err)
		}
	}

	if _, err := tx.Exec(`DROP TABLE queue_legacy`); err != nil {
		return fmt.Errorf("drop legacy queue: %w", err)
	}

	// Clamp position to the migrated row count.
	if _, err := tx.Exec(`UPDATE queue_state SET position = MIN(MAX(position, 0), ?) WHERE id = 1`, len(legacy)); err != nil {
		return err
	}

	return tx.Commit()
}

// loadQueue loads the queue from SQLite
func (m *Manager) loadQueue() error {
	// Load position
	row := m.db.QueryRow(`SELECT position FROM queue_state WHERE id = 1`)
	if err := row.Scan(&m.position); err != nil && err != sql.ErrNoRows {
		return err
	}

	// Load entries in stored order
	rows, err := m.db.Query(`
		SELECT id, title, artist, duration, thumbnail_url, video_url,
		       vocal_path, instr_path, vocal_assist, added_by, added_at,
		       COALESCE(cdg_path, ''), COALESCE(audio_path, '')
		FROM queue
		ORDER BY ordinal ASC, entry_id ASC
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	m.songs = []models.Song{}
	for rows.Next() {
		var song models.Song
		var title, artist, thumb, video, vocalPath, instrPath, assist, addedBy, addedAt sql.NullString
		var duration sql.NullInt64

		err := rows.Scan(
			&song.ID,
			&title,
			&artist,
			&duration,
			&thumb,
			&video,
			&vocalPath,
			&instrPath,
			&assist,
			&addedBy,
			&addedAt,
			&song.CDGPath,
			&song.AudioPath,
		)
		if err != nil {
			continue
		}

		song.Title = title.String
		song.Artist = artist.String
		song.Duration = int(duration.Int64)
		song.ThumbnailURL = thumb.String
		song.VideoURL = video.String
		song.VocalPath = vocalPath.String
		song.InstrPath = instrPath.String
		song.VocalAssist = models.VocalAssistLevel(assist.String)
		song.AddedBy = addedBy.String
		song.AddedAt, _ = time.Parse(time.RFC3339, addedAt.String)

		m.songs = append(m.songs, song)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// Clamp position to [0, len(songs)] so Current()/Add() always behave sanely
	// even if the stored position disagrees with the stored rows.
	m.clampPosition()

	return nil
}

// clampPosition keeps position within [0, len(songs)]. Must be called with lock held.
func (m *Manager) clampPosition() {
	if m.position < 0 {
		m.position = 0
	}
	if m.position > len(m.songs) {
		m.position = len(m.songs)
	}
}

// Add adds a song to the end of the queue
func (m *Manager) Add(song models.Song) error {
	m.mu.Lock()
	song.AddedAt = time.Now()

	// Ensure a newly added song is always reachable: an exhausted queue has
	// position == len(songs), never beyond it.
	m.clampPosition()

	if m.fairRotation {
		// Fair rotation: insert at position that gives fair turns
		insertPos := m.findFairInsertPosition(song.AddedBy)
		if insertPos < len(m.songs) {
			// Insert in the middle
			m.songs = append(m.songs[:insertPos], append([]models.Song{song}, m.songs[insertPos:]...)...)
		} else {
			// Insert at end
			m.songs = append(m.songs, song)
		}
	} else {
		// Standard FIFO: append to end
		m.songs = append(m.songs, song)
	}

	err := m.persist()
	onChange := m.onChange // Capture callback before unlocking
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if onChange != nil {
		onChange()
	}
	return err
}

// findFairInsertPosition finds the optimal position to insert a song for fair rotation
// The algorithm ensures singers take turns fairly
func (m *Manager) findFairInsertPosition(singerKey string) int {
	// Only consider upcoming songs (after current position)
	upcomingStart := m.position
	if upcomingStart < 0 {
		upcomingStart = 0
	}

	// Count songs per singer in upcoming queue
	singerCounts := make(map[string]int)
	for i := upcomingStart; i < len(m.songs); i++ {
		singerCounts[m.songs[i].AddedBy]++
	}

	// How many songs does this singer already have?
	thisSingerCount := singerCounts[singerKey]

	// Find the maximum songs any singer has
	maxCount := 0
	for _, count := range singerCounts {
		if count > maxCount {
			maxCount = count
		}
	}

	// If this singer already has the most songs, insert at end
	if thisSingerCount >= maxCount && maxCount > 0 {
		return len(m.songs)
	}

	// Otherwise, insert after the point where all singers have at least thisSingerCount songs
	// This ensures fair rotation
	insertPos := len(m.songs)
	countAtPos := make(map[string]int)

	for i := upcomingStart; i < len(m.songs); i++ {
		countAtPos[m.songs[i].AddedBy]++

		// Check if this singer now has more songs than we do
		if countAtPos[singerKey] > thisSingerCount {
			// Insert before this position
			insertPos = i
			break
		}
	}

	return insertPos
}

// Remove removes a song from the queue by ID (first matching entry)
// Returns (currentRemoved, error) - currentRemoved is true if the currently playing song was removed
func (m *Manager) Remove(songID string) (bool, error) {
	m.mu.Lock()
	var err error
	var found bool
	var currentRemoved bool
	for i, song := range m.songs {
		if song.ID == songID {
			// Check if this is the current song
			if i == m.position {
				currentRemoved = true
			}

			m.songs = append(m.songs[:i], m.songs[i+1:]...)

			// Adjust position if needed
			if i < m.position {
				m.position--
			}

			// If position is now out of bounds, adjust to last song (or 0 if empty)
			if m.position >= len(m.songs) && len(m.songs) > 0 {
				m.position = len(m.songs) - 1
			} else if len(m.songs) == 0 {
				m.position = 0
			}

			err = m.persist()
			found = true
			break
		}
	}
	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if found && onChange != nil {
		onChange()
	}
	return currentRemoved, err
}

// Current returns the current song
func (m *Manager) Current() *models.Song {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.position >= 0 && m.position < len(m.songs) {
		return &m.songs[m.position]
	}
	return nil
}

// Next advances to the next song and returns it
func (m *Manager) Next() *models.Song {
	m.mu.Lock()
	var result *models.Song
	var changed bool
	if m.position < len(m.songs)-1 {
		m.position++
		m.savePosition()
		result = &m.songs[m.position]
		changed = true
	}
	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if changed && onChange != nil {
		onChange()
	}
	return result
}

// Skip moves the current song to history (advances position even if at the last song)
// Returns the next song if there is one, nil otherwise
func (m *Manager) Skip() *models.Song {
	m.mu.Lock()
	var result *models.Song
	var changed bool

	if m.position < len(m.songs) {
		m.position++
		m.savePosition()
		changed = true
		// Return the new current song if there is one
		if m.position < len(m.songs) {
			result = &m.songs[m.position]
		}
	}

	onChange := m.onChange
	m.mu.Unlock()

	if changed && onChange != nil {
		onChange()
	}
	return result
}

// Previous goes back to the previous song
func (m *Manager) Previous() *models.Song {
	m.mu.Lock()
	var result *models.Song
	var changed bool
	if m.position > 0 {
		m.position--
		m.savePosition()
		result = &m.songs[m.position]
		changed = true
	}
	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if changed && onChange != nil {
		onChange()
	}
	return result
}

// Move moves a song from one position to another
func (m *Manager) Move(fromIndex, toIndex int) error {
	m.mu.Lock()
	if fromIndex < 0 || fromIndex >= len(m.songs) ||
		toIndex < 0 || toIndex >= len(m.songs) {
		m.mu.Unlock()
		return nil
	}

	song := m.songs[fromIndex]
	m.songs = append(m.songs[:fromIndex], m.songs[fromIndex+1:]...)

	// Insert at new position
	m.songs = append(m.songs[:toIndex], append([]models.Song{song}, m.songs[toIndex:]...)...)

	err := m.persist()
	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if onChange != nil {
		onChange()
	}
	return err
}

// Shuffle randomizes the order of songs after the current position
// The current song stays in place, only upcoming songs are shuffled
func (m *Manager) Shuffle() {
	m.mu.Lock()

	// Only shuffle songs after current position
	if m.position >= len(m.songs)-1 {
		m.mu.Unlock()
		return // Nothing to shuffle
	}

	// Get the upcoming songs (after current position)
	upcoming := m.songs[m.position+1:]

	// Fisher-Yates shuffle
	for i := len(upcoming) - 1; i > 0; i-- {
		j := rand.Intn(i + 1)
		upcoming[i], upcoming[j] = upcoming[j], upcoming[i]
	}

	m.persist()

	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if onChange != nil {
		onChange()
	}
}

// Requeue finds a song by ID (typically from history) and re-adds it to the queue with a new user
// Creates a new queue entry with a unique ID
func (m *Manager) Requeue(songID string, newAddedBy string) error {
	m.mu.Lock()

	// Find the song
	var songCopy models.Song
	found := false
	for _, song := range m.songs {
		if song.ID == songID {
			// Copy the song
			songCopy = song
			found = true
			break
		}
	}

	if !found {
		m.mu.Unlock()
		return nil // Song not found, silently ignore
	}

	m.clampPosition()

	// Check if queue was exhausted before adding
	wasExhausted := m.position >= len(m.songs)

	// Create a new song entry with a unique ID
	newSong := songCopy
	newSong.AddedBy = newAddedBy
	newSong.AddedAt = time.Now()

	// Generate a new unique ID by appending timestamp so the copy is
	// distinguishable from the original in the UI
	newSong.ID = songID + "_" + newSong.AddedAt.Format("20060102150405.000")

	// Add to end of queue
	m.songs = append(m.songs, newSong)

	// If the queue was exhausted, set position to the new song so it's playable
	if wasExhausted {
		m.position = len(m.songs) - 1
	}

	err := m.persist()

	onChange := m.onChange
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}
	return err
}

// BumpUserToEnd moves all songs by a user (after current position) to the end of the queue
// Used when a user marks themselves as AFK
func (m *Manager) BumpUserToEnd(martynKey string) {
	m.mu.Lock()

	// Find all songs by this user that are after current position
	var userSongs []models.Song
	var otherSongs []models.Song

	for i, song := range m.songs {
		if i <= m.position {
			// Keep songs at or before current position in place
			otherSongs = append(otherSongs, song)
		} else if song.AddedBy == martynKey {
			userSongs = append(userSongs, song)
		} else {
			otherSongs = append(otherSongs, song)
		}
	}

	// If no user songs found after current, nothing to do
	if len(userSongs) == 0 {
		m.mu.Unlock()
		return
	}

	// Rebuild queue: other songs first, then user songs at end
	m.songs = append(otherSongs, userSongs...)

	m.persist()

	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if onChange != nil {
		onChange()
	}
}

// GetState returns the current queue state
func (m *Manager) GetState() models.QueueState {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return models.QueueState{
		Songs:    m.songs,
		Position: m.position,
	}
}

// SetFairRotation enables or disables fair rotation mode
// When enabled, songs are inserted to ensure singers take fair turns
func (m *Manager) SetFairRotation(enabled bool) {
	m.mu.Lock()
	m.fairRotation = enabled
	m.mu.Unlock()
}

// GetFairRotation returns whether fair rotation is enabled
func (m *Manager) GetFairRotation() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fairRotation
}

// IsEmpty returns true if the queue is empty or exhausted
func (m *Manager) IsEmpty() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return len(m.songs) == 0 || m.position >= len(m.songs)
}

// Clear removes all songs from the queue
func (m *Manager) Clear() error {
	m.mu.Lock()
	m.songs = []models.Song{}
	m.position = 0

	err := m.persist()
	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if onChange != nil {
		onChange()
	}
	return err
}

// RemoveByUser removes all songs added by a specific user
// Returns true if the current song was removed (needs skip)
func (m *Manager) RemoveByUser(martynKey string) (bool, error) {
	m.mu.Lock()

	currentRemoved := false
	newSongs := make([]models.Song, 0, len(m.songs))
	newPosition := m.position
	removedCount := 0

	for i, song := range m.songs {
		if song.AddedBy == martynKey {
			// Check if this is the current song
			if i == m.position {
				currentRemoved = true
			}

			// Adjust position if this song was before current
			if i < m.position {
				newPosition--
			}
			removedCount++
		} else {
			newSongs = append(newSongs, song)
		}
	}

	m.songs = newSongs
	m.position = newPosition

	// If position is now invalid, reset to 0
	if m.position < 0 {
		m.position = 0
	}
	if m.position >= len(m.songs) && len(m.songs) > 0 {
		m.position = len(m.songs) - 1
	}

	var err error
	if removedCount > 0 {
		err = m.persist()
	}

	onChange := m.onChange
	m.mu.Unlock()

	// Call onChange AFTER releasing lock to avoid deadlock
	if removedCount > 0 && onChange != nil {
		onChange()
	}

	return currentRemoved, err
}

// UpdateVideoURL updates the video URL for a song (e.g. when YouTube download completes).
// All queue entries sharing the song ID are updated, since they refer to the same media.
func (m *Manager) UpdateVideoURL(songID, videoURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	updated := false
	for i := range m.songs {
		if m.songs[i].ID == songID {
			m.songs[i].VideoURL = videoURL
			updated = true
		}
	}
	if !updated {
		return nil
	}
	return m.persist()
}

// UpdateCurrentKeyChange updates the key change for the currently playing song
func (m *Manager) UpdateCurrentKeyChange(semitones int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.position >= 0 && m.position < len(m.songs) {
		m.songs[m.position].KeyChange = semitones
	}
}

// UpdateCurrentTempoChange updates the tempo for the currently playing song
func (m *Manager) UpdateCurrentTempoChange(speed float64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.position >= 0 && m.position < len(m.songs) {
		m.songs[m.position].TempoChange = speed
	}
}

// UpdateSongPaths updates the vocal/instrumental paths for a song.
// All queue entries sharing the song ID are updated, since they refer to the same media.
func (m *Manager) UpdateSongPaths(songID, vocalPath, instrPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	updated := false
	for i := range m.songs {
		if m.songs[i].ID == songID {
			m.songs[i].VocalPath = vocalPath
			m.songs[i].InstrPath = instrPath
			updated = true
		}
	}
	if !updated {
		return nil
	}
	return m.persist()
}

// OnChange sets the callback for queue changes
func (m *Manager) OnChange(fn func()) {
	m.onChange = fn
}

// insertEntrySQL inserts one queue entry; entry_id is assigned by SQLite.
const insertEntrySQL = `
	INSERT INTO queue
	(ordinal, id, title, artist, duration, thumbnail_url, video_url,
	 vocal_path, instr_path, vocal_assist, added_by, added_at,
	 cdg_path, audio_path)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`

// persist rewrites the entire queue table and the position in one transaction.
// Must be called with lock held.
func (m *Manager) persist() error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM queue`); err != nil {
		return err
	}

	stmt, err := tx.Prepare(insertEntrySQL)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i, song := range m.songs {
		if _, err := stmt.Exec(
			i,
			song.ID,
			song.Title,
			song.Artist,
			song.Duration,
			song.ThumbnailURL,
			song.VideoURL,
			song.VocalPath,
			song.InstrPath,
			string(song.VocalAssist),
			song.AddedBy,
			song.AddedAt.Format(time.RFC3339),
			song.CDGPath,
			song.AudioPath,
		); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`UPDATE queue_state SET position = ? WHERE id = 1`, m.position); err != nil {
		return err
	}

	return tx.Commit()
}

// savePosition persists only the queue position. Must be called with lock held.
func (m *Manager) savePosition() {
	m.db.Exec(`UPDATE queue_state SET position = ? WHERE id = 1`, m.position)
}

// Close closes the database connection
func (m *Manager) Close() error {
	return m.db.Close()
}

// ToJSON returns the queue as JSON for debugging
func (m *Manager) ToJSON() string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	data, _ := json.MarshalIndent(models.QueueState{
		Songs:    m.songs,
		Position: m.position,
	}, "", "  ")
	return string(data)
}
