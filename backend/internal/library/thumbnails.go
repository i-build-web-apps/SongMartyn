package library

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"songmartyn/pkg/models"
)

// ThumbnailURLPrefix is the public route under which video previews are
// served; the HTTP layer maps /thumbnails/{id}.jpg to Manager.Thumbnail(id).
const ThumbnailURLPrefix = "/thumbnails/"

// Preview JPEGs smaller than this are treated as broken (0-byte/aborted
// ffmpeg output) and regenerated once.
const minThumbnailBytes = 512

const thumbnailWidth = 320

var (
	ErrThumbnailsDisabled = errors.New("thumbnails disabled (ffmpeg not available)")
	ErrInvalidThumbnailID = errors.New("invalid thumbnail id")
	ErrNoVideo            = errors.New("song has no video to preview")
)

// Video extensions that ffmpeg can render a preview frame from. Audio-only
// songs (MP3, CDG+MP3, ...) get no thumbnail and the UI shows a placeholder.
var videoExtensions = map[string]bool{
	".mp4":  true,
	".mkv":  true,
	".webm": true,
	".avi":  true,
}

// Library song IDs are md5 hex digests of the file path (see ScanLocation).
var thumbnailIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

var (
	ptsTimePattern = regexp.MustCompile(`pts_time:([0-9.]+)`)
	yavgPattern    = regexp.MustCompile(`YAVG=([0-9.]+)`)
)

// thumbnailer renders preview frames with ffmpeg, on demand, into dir.
type thumbnailer struct {
	dir    string
	ffmpeg string
	sem    chan struct{} // bounds concurrent ffmpeg processes

	mu          sync.Mutex
	inflight    map[string]chan struct{} // id -> closed when generation finishes
	failed      map[string]error         // id -> why generation failed (logged once)
	regenerated map[string]bool          // ids whose tiny output we already retried
}

// EnableThumbnails turns on video preview generation into dir. Previews are
// rendered lazily by Thumbnail() the first time a client asks for one. If
// ffmpeg is not on PATH this logs once and leaves thumbnails disabled; songs
// then carry no thumbnail_url and the UI shows its placeholder artwork.
func (m *Manager) EnableThumbnails(dir string) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		log.Printf("[Thumbnails] ffmpeg not found — no video previews will be generated (install ffmpeg to enable)")
		return
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		log.Printf("[Thumbnails] cannot create %s: %v — video previews disabled", dir, err)
		return
	}
	m.thumbs = &thumbnailer{
		dir:         dir,
		ffmpeg:      ffmpegPath,
		sem:         make(chan struct{}, 2),
		inflight:    make(map[string]chan struct{}),
		failed:      make(map[string]error),
		regenerated: make(map[string]bool),
	}
	log.Printf("[Thumbnails] video previews enabled: %s (ffmpeg: %s)", dir, ffmpegPath)
}

// ThumbnailsEnabled reports whether video previews can be generated.
func (m *Manager) ThumbnailsEnabled() bool {
	return m.thumbs != nil
}

// hasVideo reports whether a library song is a video file we can frame-grab.
func hasVideo(song *models.LibrarySong) bool {
	if song.CDGPath != "" {
		return false
	}
	return videoExtensions[strings.ToLower(filepath.Ext(song.FilePath))]
}

// fillThumbnailURL points video songs at the preview route. The DB column is
// left untouched so existing libraries get previews without a rescan; an
// explicit stored URL always wins.
func (m *Manager) fillThumbnailURL(song *models.LibrarySong) {
	if song.ThumbnailURL != "" || m.thumbs == nil {
		return
	}
	if hasVideo(song) {
		song.ThumbnailURL = ThumbnailURLPrefix + song.ID + ".jpg"
	}
}

// Thumbnail returns the on-disk JPEG preview for a library song, rendering it
// with ffmpeg on first use. Generation failures are cached for the life of
// the process (and logged once per file) so a bad file is not re-tried on
// every page load.
func (m *Manager) Thumbnail(id string) (string, error) {
	if m.thumbs == nil {
		return "", ErrThumbnailsDisabled
	}
	if !thumbnailIDPattern.MatchString(id) {
		return "", ErrInvalidThumbnailID
	}
	song, err := m.GetSong(id)
	if err != nil {
		return "", err
	}
	if !hasVideo(song) {
		return "", ErrNoVideo
	}
	return m.thumbs.get(id, song.FilePath)
}

func (t *thumbnailer) get(id, src string) (string, error) {
	out := filepath.Join(t.dir, id+".jpg")

	t.mu.Lock()
	if err, ok := t.failed[id]; ok {
		t.mu.Unlock()
		return "", err
	}
	if ch, ok := t.inflight[id]; ok {
		// Someone else is rendering this one — wait for them, then re-check.
		t.mu.Unlock()
		<-ch
		return t.get(id, src)
	}
	if fi, err := os.Stat(out); err == nil && (fi.Size() >= minThumbnailBytes || t.regenerated[id]) {
		t.mu.Unlock()
		return out, nil
	}
	ch := make(chan struct{})
	t.inflight[id] = ch
	t.mu.Unlock()

	err := t.render(src, out)

	t.mu.Lock()
	delete(t.inflight, id)
	if err != nil {
		t.failed[id] = err
		log.Printf("[Thumbnails] no preview for %s: %v", filepath.Base(src), err)
	} else {
		t.regenerated[id] = true
	}
	t.mu.Unlock()
	close(ch)

	if err != nil {
		return "", err
	}
	return out, nil
}

// render writes a preview JPEG for src to out. Karaoke videos usually open
// on (and spend most of their time on) a black screen, so rather than a fixed
// offset we scan the keyframes for the brightest one — typically the title
// card or a lyrics screen — and grab that.
func (t *thumbnailer) render(src, out string) error {
	t.sem <- struct{}{}
	defer func() { <-t.sem }()

	if _, err := os.Stat(src); err != nil {
		return err
	}

	candidates := []float64{10, 0}
	if ts, err := t.bestFrameTime(src); err == nil {
		candidates = append([]float64{ts}, candidates...)
	}

	tmp := out + ".tmp"
	defer os.Remove(tmp)
	var lastErr error
	for _, ts := range candidates {
		if err := t.extractFrame(src, tmp, ts); err != nil {
			lastErr = err
			continue
		}
		if fi, err := os.Stat(tmp); err != nil || fi.Size() == 0 {
			lastErr = fmt.Errorf("ffmpeg produced no output at %.1fs", ts)
			continue
		}
		return os.Rename(tmp, out)
	}
	if lastErr == nil {
		lastErr = errors.New("no frame could be extracted")
	}
	return lastErr
}

// bestFrameTime decodes only keyframes (fast: no P/B-frame decoding),
// measures each one's average luma and returns the timestamp of the
// brightest frame in the first 90% of the video (the tail is usually fade-out
// or credits).
func (t *thumbnailer) bestFrameTime(src string) (float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, t.ffmpeg,
		"-hide_banner", "-v", "error", "-nostats",
		"-skip_frame", "nokey",
		"-i", src,
		"-frames:v", "600",
		"-vf", "scale=32:18,signalstats,metadata=mode=print:key=lavfi.signalstats.YAVG:file=-",
		"-f", "null", "-",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("ffmpeg sampling failed: %v: %s", err, strings.TrimSpace(stderr.String()))
	}

	times, lumas := parseFrameLuma(&stdout)
	if len(times) == 0 {
		return 0, errors.New("no keyframes sampled")
	}
	return pickBrightest(times, lumas), nil
}

// parseFrameLuma reads the metadata filter's "frame: ... pts_time:X" /
// "lavfi.signalstats.YAVG=Y" line pairs.
func parseFrameLuma(r *bytes.Buffer) (times, lumas []float64) {
	scanner := bufio.NewScanner(r)
	var cur float64
	haveTime := false
	for scanner.Scan() {
		line := scanner.Text()
		if m := ptsTimePattern.FindStringSubmatch(line); m != nil {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				cur, haveTime = v, true
			}
			continue
		}
		if m := yavgPattern.FindStringSubmatch(line); m != nil && haveTime {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				times = append(times, cur)
				lumas = append(lumas, v)
			}
			haveTime = false
		}
	}
	return times, lumas
}

// pickBrightest returns the timestamp with the highest luma, ignoring the
// final 10% of the sampled range. Ties go to the earliest frame.
func pickBrightest(times, lumas []float64) float64 {
	end := times[len(times)-1] * 0.9
	best := 0
	for i := range times {
		if i > 0 && times[i] > end {
			break
		}
		if lumas[i] > lumas[best] {
			best = i
		}
	}
	return times[best]
}

func (t *thumbnailer) extractFrame(src, out string, ts float64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, t.ffmpeg,
		"-hide_banner", "-v", "error", "-nostats", "-y",
		"-ss", strconv.FormatFloat(ts, 'f', 3, 64),
		"-i", src,
		"-frames:v", "1",
		"-vf", fmt.Sprintf("scale=%d:-2", thumbnailWidth),
		"-q:v", "4",
		"-f", "image2", out,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg frame grab at %.1fs failed: %v: %s", ts, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
