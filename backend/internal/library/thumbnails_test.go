package library

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"songmartyn/pkg/models"
)

func TestParseFrameLumaAndPickBrightest(t *testing.T) {
	// Output of: -vf "...,signalstats,metadata=mode=print:key=lavfi.signalstats.YAVG:file=-"
	out := bytes.NewBufferString(`frame:0    pts:0       pts_time:0
lavfi.signalstats.YAVG=23.1424
frame:1    pts:30720   pts_time:2.4
lavfi.signalstats.YAVG=32.8594
frame:2    pts:61440   pts_time:4.8
lavfi.signalstats.YAVG=23.6823
frame:3    pts:92160   pts_time:200
lavfi.signalstats.YAVG=250
`)
	times, lumas := parseFrameLuma(out)
	if len(times) != 4 || len(lumas) != 4 {
		t.Fatalf("parsed %d times / %d lumas, want 4/4", len(times), len(lumas))
	}
	// The 250-luma frame sits in the last 10% of the video and must be ignored.
	if got := pickBrightest(times, lumas); got != 2.4 {
		t.Errorf("pickBrightest = %v, want 2.4", got)
	}
	// Single-sample input must not panic and returns that sample.
	if got := pickBrightest([]float64{0}, []float64{1}); got != 0 {
		t.Errorf("pickBrightest(single) = %v, want 0", got)
	}
}

func TestFillThumbnailURLOnlyForVideos(t *testing.T) {
	m := &Manager{}
	video := models.LibrarySong{ID: "a", FilePath: "/x/Song.MP4"}
	m.fillThumbnailURL(&video)
	if video.ThumbnailURL != "" {
		t.Errorf("thumbnails disabled: expected no URL, got %q", video.ThumbnailURL)
	}

	m.thumbs = &thumbnailer{}
	m.fillThumbnailURL(&video)
	if want := ThumbnailURLPrefix + "a.jpg"; video.ThumbnailURL != want {
		t.Errorf("video URL = %q, want %q", video.ThumbnailURL, want)
	}

	audio := models.LibrarySong{ID: "b", FilePath: "/x/song.mp3"}
	m.fillThumbnailURL(&audio)
	if audio.ThumbnailURL != "" {
		t.Errorf("audio-only song should have no thumbnail, got %q", audio.ThumbnailURL)
	}

	cdg := models.LibrarySong{ID: "c", FilePath: "/x/song.cdg", CDGPath: "/x/song.cdg", AudioPath: "/x/song.mp3"}
	m.fillThumbnailURL(&cdg)
	if cdg.ThumbnailURL != "" {
		t.Errorf("CDG song should have no thumbnail, got %q", cdg.ThumbnailURL)
	}

	explicit := models.LibrarySong{ID: "d", FilePath: "/x/song.mp4", ThumbnailURL: "https://example/x.jpg"}
	m.fillThumbnailURL(&explicit)
	if explicit.ThumbnailURL != "https://example/x.jpg" {
		t.Errorf("stored URL must win, got %q", explicit.ThumbnailURL)
	}
}

func TestThumbnailRejectsBadIDs(t *testing.T) {
	m := &Manager{}
	if _, err := m.Thumbnail("0123456789abcdef0123456789abcdef"); err != ErrThumbnailsDisabled {
		t.Errorf("disabled: err = %v, want ErrThumbnailsDisabled", err)
	}
	m.thumbs = &thumbnailer{}
	for _, id := range []string{"", "../../etc/passwd", "ABCDEF0123456789ABCDEF0123456789", "short"} {
		if _, err := m.Thumbnail(id); err != ErrInvalidThumbnailID {
			t.Errorf("id %q: err = %v, want ErrInvalidThumbnailID", id, err)
		}
	}
}

// Renders a real preview from a synthetic ffmpeg test-pattern video, then
// checks caching, audio-only rejection and failure memoisation.
func TestThumbnailGeneration(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	tmp := t.TempDir()
	lib := filepath.Join(tmp, "lib")
	os.MkdirAll(lib, 0755)

	video := filepath.Join(lib, "Artist - Real Video.mp4")
	gen := exec.Command("ffmpeg", "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=3:size=160x90:rate=10", video)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("cannot synthesise test video: %v: %s", err, out)
	}
	// A bogus "video" that ffmpeg cannot decode, and an audio-only song.
	os.WriteFile(filepath.Join(lib, "Artist - Broken.mp4"), []byte("not a video"), 0644)
	os.WriteFile(filepath.Join(lib, "Artist - Audio Only.mp3"), []byte("not audio"), 0644)

	m, err := NewManager(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.EnableThumbnails(filepath.Join(tmp, "thumbs"))
	if !m.ThumbnailsEnabled() {
		t.Fatal("thumbnails should be enabled when ffmpeg is present")
	}

	loc, err := m.AddLocation(lib, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ScanLocation(loc.ID); err != nil {
		t.Fatal(err)
	}

	songs, err := m.SearchSongs("Artist", 10)
	if err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]models.LibrarySong{}
	for _, s := range songs {
		byTitle[s.Title] = s
	}

	real := byTitle["Real Video"]
	if real.ThumbnailURL != ThumbnailURLPrefix+real.ID+".jpg" {
		t.Fatalf("video song thumbnail_url = %q", real.ThumbnailURL)
	}
	if byTitle["Audio Only"].ThumbnailURL != "" {
		t.Errorf("audio-only song got thumbnail_url %q", byTitle["Audio Only"].ThumbnailURL)
	}

	path, err := m.Thumbnail(real.ID)
	if err != nil {
		t.Fatalf("Thumbnail(real): %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < minThumbnailBytes || !bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}) {
		t.Errorf("thumbnail is not a usable JPEG (%d bytes)", len(data))
	}
	if filepath.Dir(path) != filepath.Join(tmp, "thumbs") {
		t.Errorf("thumbnail written outside thumbnail dir: %s", path)
	}

	// Second call is served from disk (same path, no regeneration).
	stat1, _ := os.Stat(path)
	path2, err := m.Thumbnail(real.ID)
	if err != nil || path2 != path {
		t.Fatalf("cached Thumbnail: path=%q err=%v", path2, err)
	}
	stat2, _ := os.Stat(path)
	if !stat1.ModTime().Equal(stat2.ModTime()) {
		t.Error("thumbnail was regenerated although a valid file existed")
	}

	if _, err := m.Thumbnail(byTitle["Audio Only"].ID); err != ErrNoVideo {
		t.Errorf("audio-only Thumbnail err = %v, want ErrNoVideo", err)
	}

	broken := byTitle["Broken"]
	if _, err := m.Thumbnail(broken.ID); err == nil {
		t.Fatal("expected failure for undecodable video")
	}
	if _, memo := m.thumbs.failed[broken.ID]; !memo {
		t.Error("failure should be memoised so it is logged once")
	}
	if _, err := os.Stat(filepath.Join(tmp, "thumbs", broken.ID+".jpg")); err == nil {
		t.Error("failed render must not leave a thumbnail file behind")
	}
}
