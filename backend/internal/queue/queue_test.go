package queue

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"songmartyn/pkg/models"
)

func TestNewManager(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatalf("Failed to create manager: %v", err)
	}
	defer manager.Close()

	if manager == nil {
		t.Fatal("Manager should not be nil")
	}

	// Queue should be empty initially
	if !manager.IsEmpty() {
		t.Error("New queue should be empty")
	}
}

func createTestSong(id, title, artist, addedBy string) models.Song {
	return models.Song{
		ID:          id,
		Title:       title,
		Artist:      artist,
		Duration:    180,
		VocalAssist: models.VocalOff,
		AddedBy:     addedBy,
		AddedAt:     time.Now(),
	}
}

func TestAddSong(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	song := createTestSong("song1", "Test Song", "Test Artist", "user1")
	err = manager.Add(song)
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}

	if manager.IsEmpty() {
		t.Error("Queue should not be empty after adding song")
	}

	state := manager.GetState()
	if len(state.Songs) != 1 {
		t.Errorf("Expected 1 song, got %d", len(state.Songs))
	}

	if state.Songs[0].Title != "Test Song" {
		t.Errorf("Expected title 'Test Song', got '%s'", state.Songs[0].Title)
	}
}

func TestAddMultipleSongs(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	songs := []models.Song{
		createTestSong("song1", "Song One", "Artist A", "user1"),
		createTestSong("song2", "Song Two", "Artist B", "user2"),
		createTestSong("song3", "Song Three", "Artist C", "user3"),
	}

	for _, song := range songs {
		if err := manager.Add(song); err != nil {
			t.Fatalf("Add failed: %v", err)
		}
	}

	state := manager.GetState()
	if len(state.Songs) != 3 {
		t.Errorf("Expected 3 songs, got %d", len(state.Songs))
	}

	// Check order
	if state.Songs[0].Title != "Song One" {
		t.Errorf("First song should be 'Song One', got '%s'", state.Songs[0].Title)
	}
	if state.Songs[2].Title != "Song Three" {
		t.Errorf("Third song should be 'Song Three', got '%s'", state.Songs[2].Title)
	}
}

func TestRemoveSong(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))

	currentRemoved, err := manager.Remove("song1")
	if err != nil {
		t.Fatalf("Remove failed: %v", err)
	}

	if !currentRemoved {
		t.Error("Should indicate current song was removed")
	}

	state := manager.GetState()
	if len(state.Songs) != 1 {
		t.Errorf("Expected 1 song after removal, got %d", len(state.Songs))
	}

	if state.Songs[0].ID != "song2" {
		t.Errorf("Remaining song should be 'song2', got '%s'", state.Songs[0].ID)
	}
}

func TestCurrent(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Empty queue
	if manager.Current() != nil {
		t.Error("Current should be nil for empty queue")
	}

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))

	current := manager.Current()
	if current == nil {
		t.Fatal("Current should not be nil")
	}

	if current.Title != "Song One" {
		t.Errorf("Current should be 'Song One', got '%s'", current.Title)
	}
}

func TestNext(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))
	manager.Add(createTestSong("song3", "Song Three", "Artist", "user1"))

	// Advance to next
	next := manager.Next()
	if next == nil {
		t.Fatal("Next should not be nil")
	}

	if next.Title != "Song Two" {
		t.Errorf("Next should be 'Song Two', got '%s'", next.Title)
	}

	// Current should now be Song Two
	current := manager.Current()
	if current.Title != "Song Two" {
		t.Errorf("Current should be 'Song Two', got '%s'", current.Title)
	}

	// Position should be 1
	state := manager.GetState()
	if state.Position != 1 {
		t.Errorf("Position should be 1, got %d", state.Position)
	}
}

func TestSkip(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))

	// Skip first song
	next := manager.Skip()
	if next == nil {
		t.Fatal("Skip should return next song")
	}

	if next.Title != "Song Two" {
		t.Errorf("Next should be 'Song Two', got '%s'", next.Title)
	}

	// Skip second (last) song - should return nil
	next = manager.Skip()
	if next != nil {
		t.Error("Skip on last song should return nil")
	}

	// Queue should be exhausted (position past last song)
	if !manager.IsEmpty() {
		t.Error("Queue should be empty (exhausted) after skipping last song")
	}
}

func TestMove(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))
	manager.Add(createTestSong("song3", "Song Three", "Artist", "user1"))

	// Move song3 to position 1 (second slot)
	err = manager.Move(2, 1)
	if err != nil {
		t.Fatalf("Move failed: %v", err)
	}

	state := manager.GetState()
	if state.Songs[0].Title != "Song One" {
		t.Errorf("First song should be 'Song One', got '%s'", state.Songs[0].Title)
	}
	if state.Songs[1].Title != "Song Three" {
		t.Errorf("Second song should be 'Song Three', got '%s'", state.Songs[1].Title)
	}
	if state.Songs[2].Title != "Song Two" {
		t.Errorf("Third song should be 'Song Two', got '%s'", state.Songs[2].Title)
	}
}

func TestShuffle(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Add many songs
	for i := 0; i < 10; i++ {
		manager.Add(createTestSong(
			string(rune('a'+i)),
			"Song "+string(rune('A'+i)),
			"Artist",
			"user1",
		))
	}

	// Current song should stay at position 0
	firstSong := manager.Current().Title

	manager.Shuffle()

	// First song should remain the same (current song)
	state := manager.GetState()
	if state.Songs[0].Title != firstSong {
		t.Errorf("First song should remain '%s' after shuffle, got '%s'", firstSong, state.Songs[0].Title)
	}

	// Total should still be 10
	if len(state.Songs) != 10 {
		t.Errorf("Should still have 10 songs after shuffle, got %d", len(state.Songs))
	}
}

func TestClear(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))

	err = manager.Clear()
	if err != nil {
		t.Fatalf("Clear failed: %v", err)
	}

	if !manager.IsEmpty() {
		t.Error("Queue should be empty after clear")
	}

	state := manager.GetState()
	if len(state.Songs) != 0 {
		t.Errorf("Expected 0 songs, got %d", len(state.Songs))
	}
}

// TestAutoplay removed: autoplay is now managed by App, not Queue

func TestRemoveByUser(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user2"))
	manager.Add(createTestSong("song3", "Song Three", "Artist", "user1"))
	manager.Add(createTestSong("song4", "Song Four", "Artist", "user2"))

	// Remove all songs by user1
	currentRemoved, err := manager.RemoveByUser("user1")
	if err != nil {
		t.Fatalf("RemoveByUser failed: %v", err)
	}

	if !currentRemoved {
		t.Error("Current song (by user1) should be reported as removed")
	}

	state := manager.GetState()
	if len(state.Songs) != 2 {
		t.Errorf("Expected 2 songs after removal, got %d", len(state.Songs))
	}

	// All remaining should be from user2
	for _, song := range state.Songs {
		if song.AddedBy != "user2" {
			t.Errorf("All remaining songs should be by user2, got '%s'", song.AddedBy)
		}
	}
}

func TestBumpUserToEnd(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))
	manager.Add(createTestSong("song3", "Song Three", "Artist", "user2"))
	manager.Add(createTestSong("song4", "Song Four", "Artist", "user1"))

	// Bump user1's songs to end (but not current song at position 0)
	manager.BumpUserToEnd("user1")

	state := manager.GetState()

	// Song One should still be at position 0 (current song)
	if state.Songs[0].Title != "Song One" {
		t.Errorf("Current song should remain 'Song One', got '%s'", state.Songs[0].Title)
	}

	// Song Three (user2) should be second (position 1)
	if state.Songs[1].Title != "Song Three" {
		t.Errorf("Second song should be 'Song Three', got '%s'", state.Songs[1].Title)
	}

	// User1's other songs should be at end
	if state.Songs[2].AddedBy != "user1" || state.Songs[3].AddedBy != "user1" {
		t.Error("User1's songs should be bumped to end")
	}
}

func TestRequeue(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist A", "user1"))

	// Requeue the song for a different user
	err = manager.Requeue("song1", "user2")
	if err != nil {
		t.Fatalf("Requeue failed: %v", err)
	}

	state := manager.GetState()
	if len(state.Songs) != 2 {
		t.Errorf("Expected 2 songs after requeue, got %d", len(state.Songs))
	}

	// Original should still exist
	if state.Songs[0].AddedBy != "user1" {
		t.Error("Original song should still be by user1")
	}

	// New copy should be by user2 with different ID
	if state.Songs[1].AddedBy != "user2" {
		t.Error("Requeued song should be by user2")
	}

	// IDs should be different
	if state.Songs[0].ID == state.Songs[1].ID {
		t.Error("Requeued song should have different ID")
	}
}

func TestRequeueWhenExhausted(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Add a song and skip past it (exhaust the queue)
	manager.Add(createTestSong("song1", "Song One", "Artist A", "user1"))
	manager.Skip() // Move position past the only song

	state := manager.GetState()
	if state.Position != 1 {
		t.Fatalf("Expected position 1 after skip, got %d", state.Position)
	}

	// Queue should be exhausted (position >= len(songs))
	if state.Position < len(state.Songs) {
		t.Fatal("Queue should be exhausted")
	}

	// Requeue the song - it should become the next playable song
	err = manager.Requeue("song1", "user2")
	if err != nil {
		t.Fatalf("Requeue failed: %v", err)
	}

	state = manager.GetState()

	// After requeue, the new song should be at the current position (upcoming, not history)
	if len(state.Songs) != 2 {
		t.Errorf("Expected 2 songs after requeue, got %d", len(state.Songs))
	}

	// Position should now point to the new song
	if state.Position != 1 {
		t.Errorf("Expected position 1 after requeue, got %d", state.Position)
	}

	// The song at position should be the requeued one (by user2)
	if state.Position < len(state.Songs) && state.Songs[state.Position].AddedBy != "user2" {
		t.Error("Requeued song should be at current position")
	}

	// Original should be in history (position 0, which is < current position 1)
	if state.Songs[0].AddedBy != "user1" {
		t.Error("Original song should still be in history")
	}
}

func TestRequeueOrderCollision(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Add multiple songs
	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))
	manager.Add(createTestSong("song3", "Song Three", "Artist", "user1"))

	// Remove the middle song to create a gap in queue_order
	manager.Remove("song2")

	// Requeue song1 - should get a unique queue_order, not collide with song3
	err = manager.Requeue("song1", "user2")
	if err != nil {
		t.Fatalf("Requeue failed: %v", err)
	}

	state := manager.GetState()
	if len(state.Songs) != 3 {
		t.Errorf("Expected 3 songs after requeue, got %d", len(state.Songs))
	}

	// All songs should have unique IDs
	ids := make(map[string]bool)
	for _, song := range state.Songs {
		if ids[song.ID] {
			t.Errorf("Duplicate song ID found: %s", song.ID)
		}
		ids[song.ID] = true
	}
}

func TestOnChange(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	changeCount := 0
	manager.OnChange(func() {
		changeCount++
	})

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	if changeCount != 1 {
		t.Errorf("Expected 1 change callback, got %d", changeCount)
	}

	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))
	if changeCount != 2 {
		t.Errorf("Expected 2 change callbacks, got %d", changeCount)
	}

	manager.Next()
	if changeCount != 3 {
		t.Errorf("Expected 3 change callbacks, got %d", changeCount)
	}
}

func TestPersistence(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	// Create manager and add songs
	manager1, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}

	manager1.Add(createTestSong("song1", "Persisted Song One", "Artist", "user1"))
	manager1.Add(createTestSong("song2", "Persisted Song Two", "Artist", "user1"))
	manager1.Next() // Move to position 1
	manager1.Close()

	// Reopen manager
	manager2, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager2.Close()

	state := manager2.GetState()

	if len(state.Songs) != 2 {
		t.Errorf("Expected 2 songs after reload, got %d", len(state.Songs))
	}

	if state.Songs[0].Title != "Persisted Song One" {
		t.Errorf("First song should be 'Persisted Song One', got '%s'", state.Songs[0].Title)
	}

	if state.Position != 1 {
		t.Errorf("Position should be persisted as 1, got %d", state.Position)
	}
}

func TestUpdateSongPaths(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))

	err = manager.UpdateSongPaths("song1", "/path/to/vocals.wav", "/path/to/instr.wav")
	if err != nil {
		t.Fatalf("UpdateSongPaths failed: %v", err)
	}

	current := manager.Current()
	if current.VocalPath != "/path/to/vocals.wav" {
		t.Errorf("VocalPath should be updated, got '%s'", current.VocalPath)
	}
	if current.InstrPath != "/path/to/instr.wav" {
		t.Errorf("InstrPath should be updated, got '%s'", current.InstrPath)
	}
}

// =============================================================================
// History-Related Tests
// =============================================================================

// TestHistoryTracking verifies that position tracks history correctly
func TestHistoryTracking(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Add 3 songs
	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))
	manager.Add(createTestSong("song3", "Song Three", "Artist", "user1"))

	state := manager.GetState()

	// Initially: position=0, history count=0, upcoming=3
	if state.Position != 0 {
		t.Errorf("Initial position should be 0, got %d", state.Position)
	}
	historyCount := state.Position
	upcomingCount := len(state.Songs) - state.Position
	if historyCount != 0 {
		t.Errorf("History count should be 0, got %d", historyCount)
	}
	if upcomingCount != 3 {
		t.Errorf("Upcoming count should be 3, got %d", upcomingCount)
	}

	// Skip to second song
	manager.Skip()
	state = manager.GetState()

	// Now: position=1, history count=1, upcoming=2
	if state.Position != 1 {
		t.Errorf("Position should be 1, got %d", state.Position)
	}
	historyCount = state.Position
	upcomingCount = len(state.Songs) - state.Position
	if historyCount != 1 {
		t.Errorf("History count should be 1, got %d", historyCount)
	}
	if upcomingCount != 2 {
		t.Errorf("Upcoming count should be 2, got %d", upcomingCount)
	}

	// Skip to third song
	manager.Skip()
	state = manager.GetState()

	// Now: position=2, history count=2, upcoming=1
	if state.Position != 2 {
		t.Errorf("Position should be 2, got %d", state.Position)
	}
	historyCount = state.Position
	upcomingCount = len(state.Songs) - state.Position
	if historyCount != 2 {
		t.Errorf("History count should be 2, got %d", historyCount)
	}
	if upcomingCount != 1 {
		t.Errorf("Upcoming count should be 1, got %d", upcomingCount)
	}
}

// TestQueueExhaustion verifies behavior when queue is exhausted
func TestQueueExhaustion(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))

	// Queue not empty initially
	if manager.IsEmpty() {
		t.Error("Queue should not be empty")
	}

	// Skip past the only song
	manager.Skip()

	// Queue should now be considered empty (exhausted)
	if !manager.IsEmpty() {
		t.Error("Queue should be empty after skipping last song")
	}

	state := manager.GetState()
	if state.Position != 1 {
		t.Errorf("Position should be 1, got %d", state.Position)
	}

	// Current should be nil when exhausted
	if manager.Current() != nil {
		t.Error("Current should be nil when queue is exhausted")
	}
}

// TestAddSongToExhaustedQueue verifies adding to exhausted queue
func TestAddSongToExhaustedQueue(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Add and exhaust
	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Skip()

	if !manager.IsEmpty() {
		t.Error("Queue should be exhausted")
	}

	// Add new song to exhausted queue
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))

	// Queue should no longer be empty
	if manager.IsEmpty() {
		t.Error("Queue should not be empty after adding song")
	}

	// Current should be the new song
	current := manager.Current()
	if current == nil {
		t.Fatal("Current should not be nil")
	}
	if current.Title != "Song Two" {
		t.Errorf("Current should be 'Song Two', got '%s'", current.Title)
	}
}

// TestSkipReturnsNilOnLastSong verifies Skip returns nil on last song
func TestSkipReturnsNilOnLastSong(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Only Song", "Artist", "user1"))

	// Skip the only song
	next := manager.Skip()

	// Should return nil (no more songs)
	if next != nil {
		t.Errorf("Skip on last song should return nil, got %+v", next)
	}
}

// TestNextVsSkipBehavior documents the difference between Next and Skip
func TestNextVsSkipBehavior(t *testing.T) {
	// This test documents the difference between Next() and Skip():
	//
	// Next(): Advances to next song WITHOUT removing current from queue
	//         Used for normal song progression (song plays, then moves to next)
	//         Returns next song or nil if no more
	//
	// Skip(): Similar to Next() but used when manually skipping
	//         Also returns nil if skipping past the last song
	//         The "skipped" song remains in history

	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager.Add(createTestSong("song2", "Song Two", "Artist", "user1"))

	// Use Next
	next := manager.Next()
	if next == nil || next.Title != "Song Two" {
		t.Error("Next should return Song Two")
	}

	state := manager.GetState()
	if len(state.Songs) != 2 {
		t.Error("Songs should still be in queue after Next")
	}
}

// TestFairRotation verifies fair rotation behavior
func TestFairRotation(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Enable fair rotation
	manager.SetFairRotation(true)
	if !manager.GetFairRotation() {
		t.Error("Fair rotation should be enabled")
	}

	// Disable fair rotation
	manager.SetFairRotation(false)
	if manager.GetFairRotation() {
		t.Error("Fair rotation should be disabled")
	}
}

// =============================================================================
// Edge Cases
// =============================================================================

// TestMoveInvalidIndices verifies Move handles invalid indices gracefully
func TestMoveInvalidIndices(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))

	// Move with invalid indices should silently succeed (no-op)
	err = manager.Move(5, 0)
	if err != nil {
		t.Errorf("Move with invalid indices should not return error: %v", err)
	}

	err = manager.Move(0, 5)
	if err != nil {
		t.Errorf("Move with invalid indices should not return error: %v", err)
	}

	// Queue should be unchanged
	state := manager.GetState()
	if len(state.Songs) != 1 || state.Songs[0].Title != "Song One" {
		t.Error("Queue should be unchanged after invalid move")
	}
}

// TestRemoveNonExistentSong verifies Remove handles non-existent songs gracefully
func TestRemoveNonExistentSong(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Song One", "Artist", "user1"))

	// Remove non-existent song should silently succeed (no-op)
	currentRemoved, err := manager.Remove("nonexistent")
	if err != nil {
		t.Errorf("Remove non-existent song should not return error: %v", err)
	}
	if currentRemoved {
		t.Error("currentRemoved should be false for non-existent song")
	}

	// Queue should be unchanged
	state := manager.GetState()
	if len(state.Songs) != 1 {
		t.Error("Queue should be unchanged after removing non-existent song")
	}
}

// TestRequeueNonExistentSong verifies Requeue handles non-existent songs gracefully
func TestRequeueNonExistentSong(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Requeue non-existent song should silently succeed (no-op)
	err = manager.Requeue("nonexistent", "user1")
	if err != nil {
		t.Errorf("Requeue non-existent song should not return error: %v", err)
	}

	// Queue should still be empty
	state := manager.GetState()
	if len(state.Songs) != 0 {
		t.Error("Queue should be empty after requeuing non-existent song")
	}
}

// TestClearEmptyQueue verifies Clear on empty queue works
func TestClearEmptyQueue(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Clear empty queue should not error
	err = manager.Clear()
	if err != nil {
		t.Errorf("Clear empty queue should not error: %v", err)
	}
}

// TestShuffleEmptyQueue verifies Shuffle on empty queue doesn't panic
func TestShuffleEmptyQueue(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// Shuffle empty queue should not panic
	manager.Shuffle()

	// No panic = success
}

// TestShuffleSingleSong verifies Shuffle with single song doesn't change anything
func TestShuffleSingleSong(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	manager.Add(createTestSong("song1", "Only Song", "Artist", "user1"))

	manager.Shuffle()

	state := manager.GetState()
	if len(state.Songs) != 1 {
		t.Error("Should still have 1 song after shuffle")
	}
	if state.Songs[0].Title != "Only Song" {
		t.Error("Single song should remain unchanged after shuffle")
	}
}

// =============================================================================
// Persistence Regression Tests (entry-based schema)
// =============================================================================

// TestPersistenceDuplicateSongIDs reproduces the bug where the same song ID appearing
// twice in the queue (once sung, once upcoming) collapsed to a single row on disk.
func TestPersistenceDuplicateSongIDs(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager1, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}

	// Sing song1, then song2 is skipped too, then song1 is re-added by another user
	manager1.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager1.Add(createTestSong("song2", "Song Two", "Artist", "user2"))
	manager1.Skip() // song1 -> history
	manager1.Skip() // song2 -> history, queue exhausted (position 2)
	manager1.Add(createTestSong("song1", "Song One", "Artist", "user3"))
	manager1.Add(createTestSong("song3", "Song Three", "Artist", "user1"))

	state := manager1.GetState()
	if len(state.Songs) != 4 || state.Position != 2 {
		t.Fatalf("Precondition failed: expected 4 songs at position 2, got %d at %d", len(state.Songs), state.Position)
	}
	if cur := manager1.Current(); cur == nil || cur.ID != "song1" || cur.AddedBy != "user3" {
		t.Fatalf("Precondition failed: current should be the re-added song1 by user3, got %+v", cur)
	}
	manager1.Close()

	// Reopen on the same DB file
	manager2, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager2.Close()

	state = manager2.GetState()
	if len(state.Songs) != 4 {
		t.Fatalf("Expected 4 entries after reload (both song1 copies), got %d", len(state.Songs))
	}
	if state.Position != 2 {
		t.Errorf("Position should be preserved as 2, got %d", state.Position)
	}

	// Order must be preserved exactly
	wantIDs := []string{"song1", "song2", "song1", "song3"}
	wantBy := []string{"user1", "user2", "user3", "user1"}
	for i := range wantIDs {
		if state.Songs[i].ID != wantIDs[i] || state.Songs[i].AddedBy != wantBy[i] {
			t.Errorf("Entry %d: want %s/%s, got %s/%s", i, wantIDs[i], wantBy[i], state.Songs[i].ID, state.Songs[i].AddedBy)
		}
	}

	// Current must be the upcoming copy of song1, not nil
	cur := manager2.Current()
	if cur == nil {
		t.Fatal("Current should not be nil after reload")
	}
	if cur.ID != "song1" || cur.AddedBy != "user3" {
		t.Errorf("Current should be the upcoming song1 copy by user3, got %s/%s", cur.ID, cur.AddedBy)
	}

	// A song added after restart must be reachable
	manager2.Add(createTestSong("song4", "Song Four", "Artist", "user2"))
	manager2.Skip() // -> song3
	manager2.Skip() // -> song4
	if cur := manager2.Current(); cur == nil || cur.ID != "song4" {
		t.Errorf("song4 should be reachable after restart, got %+v", cur)
	}
}

// TestLoadClampsPosition verifies a stored position beyond the row count is clamped on load
// and that a subsequently added song is reachable.
func TestLoadClampsPosition(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	manager1, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	manager1.Add(createTestSong("song1", "Song One", "Artist", "user1"))
	manager1.Add(createTestSong("song2", "Song Two", "Artist", "user1"))
	manager1.Close()

	// Corrupt the stored position (simulates the pre-fix collapsed-rows state)
	db, err := sql.Open("sqlite", tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE queue_state SET position = 5 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	manager2, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager2.Close()

	state := manager2.GetState()
	if len(state.Songs) != 2 {
		t.Fatalf("Expected 2 songs, got %d", len(state.Songs))
	}
	if state.Position != 2 {
		t.Errorf("Position should be clamped to len(songs)=2, got %d", state.Position)
	}
	if !manager2.IsEmpty() {
		t.Error("Queue should report exhausted after clamp")
	}

	// Newly added song must become current
	manager2.Add(createTestSong("song3", "Song Three", "Artist", "user1"))
	cur := manager2.Current()
	if cur == nil || cur.ID != "song3" {
		t.Fatalf("Song added after clamped load should be current, got %+v", cur)
	}

	// Negative position is clamped to 0
	manager2.Close()
	db, err = sql.Open("sqlite", tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE queue_state SET position = -3 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	manager3, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager3.Close()
	if p := manager3.GetState().Position; p != 0 {
		t.Errorf("Negative position should clamp to 0, got %d", p)
	}
}

// TestMigrateLegacySchema builds the old song-keyed table by hand and verifies it is
// migrated into the entry-based schema with order and position preserved.
func TestMigrateLegacySchema(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	db, err := sql.Open("sqlite", tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE queue (
			id TEXT PRIMARY KEY,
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
			queue_order INTEGER,
			cdg_path TEXT DEFAULT '',
			audio_path TEXT DEFAULT ''
		)`,
		`CREATE TABLE queue_state (id INTEGER PRIMARY KEY CHECK (id = 1), position INTEGER DEFAULT 0)`,
		`INSERT INTO queue_state (id, position) VALUES (1, 1)`,
		// Inserted out of order on purpose; queue_order must win
		`INSERT INTO queue (id, title, artist, duration, thumbnail_url, video_url, vocal_path, instr_path, vocal_assist, added_by, added_at, queue_order, cdg_path, audio_path)
		 VALUES ('legacy3', 'Third', 'Artist C', 200, '', '/v/3.mp4', NULL, NULL, 'OFF', 'user3', '2025-01-01T00:00:03Z', 2, '/c/3.cdg', '/c/3.mp3')`,
		`INSERT INTO queue (id, title, artist, duration, thumbnail_url, video_url, vocal_path, instr_path, vocal_assist, added_by, added_at, queue_order, cdg_path, audio_path)
		 VALUES ('legacy1', 'First', 'Artist A', 180, '', '/v/1.mp4', '/vocals/1.wav', '/instr/1.wav', 'LOW', 'user1', '2025-01-01T00:00:01Z', 0, '', '')`,
		`INSERT INTO queue (id, title, artist, duration, thumbnail_url, video_url, vocal_path, instr_path, vocal_assist, added_by, added_at, queue_order, cdg_path, audio_path)
		 VALUES ('legacy2', 'Second', 'Artist B', 190, '', '/v/2.mp4', NULL, NULL, 'OFF', 'user2', '2025-01-01T00:00:02Z', 1, '', '')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	db.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatalf("NewManager on legacy DB failed: %v", err)
	}
	defer manager.Close()

	state := manager.GetState()
	if len(state.Songs) != 3 {
		t.Fatalf("Expected 3 migrated songs, got %d", len(state.Songs))
	}
	wantIDs := []string{"legacy1", "legacy2", "legacy3"}
	for i, id := range wantIDs {
		if state.Songs[i].ID != id {
			t.Errorf("Migrated entry %d: want %s, got %s", i, id, state.Songs[i].ID)
		}
	}
	if state.Position != 1 {
		t.Errorf("Position should be preserved as 1, got %d", state.Position)
	}
	if cur := manager.Current(); cur == nil || cur.ID != "legacy2" {
		t.Errorf("Current should be legacy2, got %+v", cur)
	}

	// Field fidelity
	s1 := state.Songs[0]
	if s1.Title != "First" || s1.Artist != "Artist A" || s1.Duration != 180 ||
		s1.VideoURL != "/v/1.mp4" || s1.VocalPath != "/vocals/1.wav" || s1.InstrPath != "/instr/1.wav" ||
		string(s1.VocalAssist) != "LOW" || s1.AddedBy != "user1" || s1.AddedAt.IsZero() {
		t.Errorf("Migrated fields mismatch: %+v", s1)
	}
	s3 := state.Songs[2]
	if s3.CDGPath != "/c/3.cdg" || s3.AudioPath != "/c/3.mp3" {
		t.Errorf("CDG/audio paths not migrated: %+v", s3)
	}

	// New schema must be in place and legacy table gone
	cols, err := tableColumns(manager.db, "queue")
	if err != nil {
		t.Fatal(err)
	}
	if !cols["entry_id"] || !cols["ordinal"] {
		t.Errorf("Migrated table should have entry_id and ordinal columns, got %v", cols)
	}
	var legacyCount int
	manager.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='queue_legacy'`).Scan(&legacyCount)
	if legacyCount != 0 {
		t.Error("queue_legacy table should be dropped after migration")
	}

	// Duplicate song IDs now persist as separate entries after migration
	manager.Add(createTestSong("legacy1", "First", "Artist A", "user9"))
	manager.Close()

	manager2, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer manager2.Close()
	if n := len(manager2.GetState().Songs); n != 4 {
		t.Errorf("Expected 4 entries after re-adding legacy1 and reloading, got %d", n)
	}
}

// TestMigrateLegacySchemaClampsPosition verifies an out-of-range legacy position is clamped.
func TestMigrateLegacySchemaClampsPosition(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "queue_test_*.db")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	db, err := sql.Open("sqlite", tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	// Minimal very-old schema without cdg/audio columns
	stmts := []string{
		`CREATE TABLE queue (id TEXT PRIMARY KEY, title TEXT, artist TEXT, duration INTEGER, thumbnail_url TEXT, video_url TEXT, vocal_path TEXT, instr_path TEXT, vocal_assist TEXT, added_by TEXT, added_at DATETIME, queue_order INTEGER)`,
		`CREATE TABLE queue_state (id INTEGER PRIMARY KEY CHECK (id = 1), position INTEGER DEFAULT 0)`,
		`INSERT INTO queue_state (id, position) VALUES (1, 5)`,
		`INSERT INTO queue (id, title, artist, duration, thumbnail_url, video_url, vocal_assist, added_by, added_at, queue_order) VALUES ('a', 'A', 'X', 1, '', '', 'OFF', 'u', '2025-01-01T00:00:00Z', 0)`,
		`INSERT INTO queue (id, title, artist, duration, thumbnail_url, video_url, vocal_assist, added_by, added_at, queue_order) VALUES ('b', 'B', 'X', 1, '', '', 'OFF', 'u', '2025-01-01T00:00:00Z', 1)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	db.Close()

	manager, err := NewManager(tmpFile.Name())
	if err != nil {
		t.Fatalf("NewManager on legacy DB failed: %v", err)
	}
	defer manager.Close()

	state := manager.GetState()
	if len(state.Songs) != 2 || state.Position != 2 {
		t.Errorf("Expected 2 songs with position clamped to 2, got %d songs at %d", len(state.Songs), state.Position)
	}

	manager.Add(createTestSong("c", "C", "X", "u"))
	if cur := manager.Current(); cur == nil || cur.ID != "c" {
		t.Errorf("Song added after clamped migration should be current, got %+v", cur)
	}
}
