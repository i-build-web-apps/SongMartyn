// Package ytdl wraps the yt-dlp command line tool to download YouTube videos
// into a local cache directory, with a small concurrency-limited scheduler,
// structured progress reporting and human-readable error capture.
package ytdl

import (
	"bufio"
	"bytes"
	"context"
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
)

// DownloadStatus represents the coarse state of a download.
type DownloadStatus string

const (
	StatusPending     DownloadStatus = "pending"
	StatusDownloading DownloadStatus = "downloading"
	StatusReady       DownloadStatus = "ready"
	StatusFailed      DownloadStatus = "failed"
)

// Phase is the fine-grained stage a download is in.
type Phase string

const (
	PhaseQueued  Phase = "queued"  // waiting for a free scheduler slot
	PhaseVideo   Phase = "video"   // downloading the (first / video) stream
	PhaseAudio   Phase = "audio"   // downloading the second (audio) stream
	PhaseMerging Phase = "merging" // ffmpeg merge / post-processing
	PhaseReady   Phase = "ready"
	PhaseFailed  Phase = "failed"
)

const (
	// DefaultBinary is the executable used when SetBinary has not been called.
	DefaultBinary = "yt-dlp"
	// DefaultMaxConcurrent is the default number of simultaneous yt-dlp processes.
	DefaultMaxConcurrent = 2

	staleAfter      = 90 * 24 * time.Hour
	outputTailLines = 20
	searchTimeout   = 20 * time.Second
	defaultSearch   = 10
	maxSearch       = 50
)

// DownloadState tracks the progress of a single video download.
type DownloadState struct {
	VideoID    string         `json:"video_id"`
	Status     DownloadStatus `json:"status"`
	Phase      Phase          `json:"phase"`
	Progress   float64        `json:"progress"` // 0-100, overall, never decreases
	ETASeconds int            `json:"eta_seconds,omitempty"`
	Speed      string         `json:"speed,omitempty"` // as printed by yt-dlp, e.g. "1.23MiB/s"
	FilePath   string         `json:"file_path,omitempty"`
	Error      string         `json:"error,omitempty"` // human-readable, from yt-dlp's own ERROR/WARNING output
}

// ProgressCallback is called when download state changes. The pointer refers
// to a private snapshot; callers may keep or mutate it freely.
type ProgressCallback func(videoID string, state *DownloadState)

// VersionInfo describes the installed yt-dlp binary.
type VersionInfo struct {
	Installed bool   `json:"installed"`
	Version   string `json:"version"`
	Path      string `json:"path"`
	Stale     bool   `json:"stale"`
	Warning   string `json:"warning,omitempty"`
}

// SearchResult is one YouTube search hit.
type SearchResult struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Channel         string `json:"channel"`
	DurationSeconds int    `json:"duration_seconds"`
	Thumbnail       string `json:"thumbnail"`
}

// job is one running yt-dlp process.
type job struct {
	videoID string
	binary  string
	ctx     context.Context
	cancel  context.CancelFunc
}

// Downloader manages YouTube video downloads via yt-dlp.
type Downloader struct {
	mu            sync.Mutex
	cacheDir      string
	binary        string
	maxConcurrent int
	states        map[string]*DownloadState
	waiting       []string        // FIFO of pending video IDs not yet started
	jobs          map[string]*job // currently running downloads
	onProgress    ProgressCallback

	// Test seams.
	versionRunner func(bin string) (string, error)
	now           func() time.Time
}

var (
	// [download]  40.2% of 12.34MiB at 1.23MiB/s ETA 00:12
	progressRegex = regexp.MustCompile(`^\[download\]\s+([\d.]+)%`)
	speedRegex    = regexp.MustCompile(`\bat\s+(Unknown\s+\S+|\S+)`)
	etaRegex      = regexp.MustCompile(`\bETA\s+(\S+)`)
	// [info] abc123: Downloading 1 format(s): 137+140
	formatsRegex = regexp.MustCompile(`Downloading \d+ format\(s\):\s*(\S+)`)
	// yt-dlp version strings are dates: 2025.12.08 (nightlies add .HHMMSS)
	versionRegex = regexp.MustCompile(`\b(\d{4})\.(\d{2})\.(\d{2})\b`)
	// fragmentRegex matches yt-dlp per-format intermediates like ID.f137.mp4
	fragmentRegex = regexp.MustCompile(`\.f\d+\.`)
)

// CheckInstalled checks if the default yt-dlp binary is on PATH and returns its version.
func CheckInstalled() (string, error) {
	out, err := exec.Command(DefaultBinary, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("yt-dlp not found: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// NewDownloader creates a Downloader using the default "yt-dlp" binary on PATH.
// It returns an error if yt-dlp is not installed so callers can disable
// YouTube features gracefully.
func NewDownloader(cacheDir string) (*Downloader, error) {
	return NewDownloaderWithBinary(cacheDir, DefaultBinary)
}

// NewDownloaderWithBinary is like NewDownloader but uses the given executable
// (a bare name resolved via PATH, or an absolute/relative path).
func NewDownloaderWithBinary(cacheDir, binary string) (*Downloader, error) {
	if binary == "" {
		binary = DefaultBinary
	}
	d := newDownloader(cacheDir, binary)
	if _, err := resolveBinary(binary); err != nil {
		return nil, fmt.Errorf("yt-dlp not found: %w", err)
	}
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create cache dir: %w", err)
	}
	if n := d.CleanupFragments(); n > 0 {
		log.Printf("[ytdl] Removed %d stale fragment/partial file(s) from %s", n, cacheDir)
	}
	return d, nil
}

// newDownloader builds a Downloader without touching the filesystem or PATH.
func newDownloader(cacheDir, binary string) *Downloader {
	return &Downloader{
		cacheDir:      cacheDir,
		binary:        binary,
		maxConcurrent: DefaultMaxConcurrent,
		states:        make(map[string]*DownloadState),
		jobs:          make(map[string]*job),
		versionRunner: runVersion,
		now:           time.Now,
	}
}

// SetBinary overrides the yt-dlp executable (default "yt-dlp"). Takes effect
// for downloads started after the call.
func (d *Downloader) SetBinary(path string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if path == "" {
		path = DefaultBinary
	}
	d.binary = path
}

// SetMaxConcurrent limits how many yt-dlp processes run at once (default 2).
// Values below 1 are clamped to 1. Raising the limit starts waiting downloads.
func (d *Downloader) SetMaxConcurrent(n int) {
	if n < 1 {
		n = 1
	}
	d.mu.Lock()
	d.maxConcurrent = n
	notify := d.pump()
	cb := d.onProgress
	d.mu.Unlock()
	fire(cb, notify)
}

// IsAvailable reports whether the configured binary can be found.
func (d *Downloader) IsAvailable() bool {
	_, err := resolveBinary(d.binaryName())
	return err == nil
}

// OnProgress sets the callback for download state updates.
func (d *Downloader) OnProgress(cb ProgressCallback) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onProgress = cb
}

// GetState returns a snapshot of the download state for a video, or nil if
// the video is unknown and not present in the cache. The returned pointer is
// a private copy and is safe to read without synchronisation.
func (d *Downloader) GetState(videoID string) *DownloadState {
	d.mu.Lock()
	if st, ok := d.states[videoID]; ok {
		cp := *st
		d.mu.Unlock()
		return &cp
	}
	d.mu.Unlock()

	// Check filesystem for a cached file even without in-memory state.
	fp := d.findCachedFile(videoID)
	if fp == "" {
		return nil
	}
	d.mu.Lock()
	st, ok := d.states[videoID]
	if !ok {
		st = readyState(videoID, fp)
		d.states[videoID] = st
	}
	cp := *st
	d.mu.Unlock()
	return &cp
}

// GetFilePath returns the file path if the video is downloaded, empty string otherwise.
func (d *Downloader) GetFilePath(videoID string) string {
	if st := d.GetState(videoID); st != nil && st.Status == StatusReady {
		return st.FilePath
	}
	return ""
}

// StartDownload enqueues an async download of the given video ID. It is
// non-blocking and idempotent: already queued, running or ready videos are a
// no-op; failed ones are retried. At most MaxConcurrent downloads run at once,
// the rest wait in FIFO order (Phase "queued") until a slot frees up.
func (d *Downloader) StartDownload(videoID string) {
	if videoID == "" {
		return
	}
	d.mu.Lock()

	if st, ok := d.states[videoID]; ok && st.Status != StatusFailed {
		d.mu.Unlock()
		return
	}

	// Cache hit?
	if fp := d.findCachedFile(videoID); fp != "" {
		st := readyState(videoID, fp)
		d.states[videoID] = st
		cp := *st
		cb := d.onProgress
		d.mu.Unlock()
		fire(cb, []DownloadState{cp})
		return
	}

	d.states[videoID] = &DownloadState{
		VideoID: videoID,
		Status:  StatusPending,
		Phase:   PhaseQueued,
	}
	if !contains(d.waiting, videoID) {
		d.waiting = append(d.waiting, videoID)
	}
	notify := d.pump()
	cb := d.onProgress
	d.mu.Unlock()
	fire(cb, notify)
}

// Prioritize moves the given pending (not yet started) downloads to the front
// of the waiting queue, in the order given. Unknown or already-running IDs are
// ignored.
func (d *Downloader) Prioritize(videoIDs ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.waiting) == 0 {
		return
	}
	front := make([]string, 0, len(videoIDs))
	seen := make(map[string]bool, len(videoIDs))
	for _, id := range videoIDs {
		if seen[id] || !contains(d.waiting, id) {
			continue
		}
		seen[id] = true
		front = append(front, id)
	}
	if len(front) == 0 {
		return
	}
	rest := make([]string, 0, len(d.waiting))
	for _, id := range d.waiting {
		if !seen[id] {
			rest = append(rest, id)
		}
	}
	d.waiting = append(front, rest...)
}

// Cancel stops a running or queued download for the video, removes its state
// and deletes any partial/fragment files. A completed <ID>.mp4 is never removed.
func (d *Downloader) Cancel(videoID string) {
	d.mu.Lock()
	d.waiting = remove(d.waiting, videoID)
	if j, ok := d.jobs[videoID]; ok {
		j.cancel()
		delete(d.jobs, videoID)
		log.Printf("[ytdl] Cancelled download for %s", videoID)
	}
	delete(d.states, videoID)
	notify := d.pump()
	cb := d.onProgress
	d.mu.Unlock()

	d.removePartials(videoID)
	fire(cb, notify)
}

// Invalidate drops the in-memory state for a video so the next GetState /
// StartDownload re-checks the cache and re-downloads if the file is gone.
// A download already in flight keeps running and re-attaches to the state
// created by a subsequent StartDownload.
func (d *Downloader) Invalidate(videoID string) {
	d.mu.Lock()
	d.waiting = remove(d.waiting, videoID)
	delete(d.states, videoID)
	d.mu.Unlock()
}

// CheckVersion runs `<bin> --version`, parses the YYYY.MM.DD version and
// flags it stale when older than 90 days (yt-dlp's own threshold — old builds
// routinely fail with HTTP 403). Warning is suitable for display in an admin UI.
func (d *Downloader) CheckVersion() VersionInfo {
	bin := d.binaryName()
	d.mu.Lock()
	runner, now := d.versionRunner, d.now
	d.mu.Unlock()

	var info VersionInfo
	path, err := resolveBinary(bin)
	if err != nil {
		info.Warning = fmt.Sprintf("yt-dlp was not found (%q). Install it to enable YouTube downloads, e.g. `brew install yt-dlp` or `pip install -U yt-dlp`.", bin)
		return info
	}
	info.Path = path

	out, err := runner(bin)
	if err != nil {
		info.Warning = fmt.Sprintf("yt-dlp at %s failed to run: %v", path, err)
		return info
	}
	info.Installed = true
	info.Version = firstLine(out)
	info.Stale, info.Warning = assessVersion(info.Version, now())
	if hint := jsRuntimeHint(); hint != "" {
		if info.Warning != "" {
			info.Warning += " "
		}
		info.Warning += hint
	}
	return info
}

// jsRuntimeHint returns advice when no JavaScript runtime is available.
// Current yt-dlp needs one (deno preferred) to solve YouTube's signature
// challenges; without it some videos fail with HTTP 403.
func jsRuntimeHint() string {
	for _, rt := range []string{"deno", "node", "bun"} {
		if _, err := exec.LookPath(rt); err == nil {
			return ""
		}
	}
	return "No JavaScript runtime (deno/node) found: some YouTube videos may fail with HTTP 403. Install deno or nodejs."
}

// assessVersion decides whether a yt-dlp version string is stale as of now.
func assessVersion(version string, now time.Time) (stale bool, warning string) {
	date, ok := parseVersionDate(version)
	if !ok {
		return false, ""
	}
	age := now.Sub(date)
	if age <= staleAfter {
		return false, ""
	}
	days := int(age.Hours() / 24)
	return true, fmt.Sprintf("yt-dlp %s is %d days old. YouTube changes constantly and outdated versions usually fail with \"HTTP Error 403: Forbidden\". Update it (`yt-dlp -U`, `brew upgrade yt-dlp` or `pip install -U yt-dlp`) and retry.", version, days)
}

// parseVersionDate extracts the release date from a yt-dlp version string.
func parseVersionDate(version string) (time.Time, bool) {
	m := versionRegex.FindStringSubmatch(version)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse("2006.01.02", m[1]+"."+m[2]+"."+m[3])
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// CleanupFragments deletes yt-dlp leftovers in the cache dir: *.part, *.ytdl,
// *.temp.* and per-format intermediates like ID.f137.mp4. Files belonging to
// downloads currently in flight are left alone. Returns the number removed.
func (d *Downloader) CleanupFragments() int {
	entries, err := os.ReadDir(d.cacheDir)
	if err != nil {
		return 0
	}
	d.mu.Lock()
	active := make([]string, 0, len(d.jobs))
	for id := range d.jobs {
		active = append(active, id+".")
	}
	d.mu.Unlock()

	count := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !isFragmentName(name) {
			continue
		}
		busy := false
		for _, prefix := range active {
			if strings.HasPrefix(name, prefix) {
				busy = true
				break
			}
		}
		if busy {
			continue
		}
		if err := os.Remove(filepath.Join(d.cacheDir, name)); err == nil {
			count++
		}
	}
	return count
}

// Search runs a YouTube search through yt-dlp (ytsearchN:query) and returns
// up to limit results. It completes within 20 seconds or ctx, whichever is
// sooner. Partial results are returned if yt-dlp fails after printing some.
func (d *Downloader) Search(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("empty search query")
	}
	if limit <= 0 {
		limit = defaultSearch
	}
	if limit > maxSearch {
		limit = maxSearch
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	bin := d.binaryName()
	cmd := exec.CommandContext(ctx, bin,
		fmt.Sprintf("ytsearch%d:%s", limit, query),
		"--flat-playlist",
		"--no-warnings",
		"--print", "%(id)s\t%(title)s\t%(channel)s\t%(duration)s\t%(thumbnail)s",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	results := parseSearchOutput(stdout.String())
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return results, fmt.Errorf("yt-dlp search timed out after %s", searchTimeout)
		}
		if len(results) > 0 {
			return results, nil
		}
		if msg := lastErrorLine(stderr.String()); msg != "" {
			return nil, fmt.Errorf("yt-dlp search failed: %s", msg)
		}
		return nil, fmt.Errorf("yt-dlp search failed: %w", err)
	}
	return results, nil
}

// parseSearchOutput parses the tab-separated --print output. Malformed lines
// are skipped and "NA"/empty fields are tolerated.
func parseSearchOutput(out string) []SearchResult {
	var results []SearchResult
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 5 {
			continue
		}
		id := na(fields[0])
		if id == "" {
			continue
		}
		r := SearchResult{
			ID:        id,
			Title:     na(fields[1]),
			Channel:   na(fields[2]),
			Thumbnail: na(fields[4]),
		}
		if r.Thumbnail == "" {
			// --flat-playlist rarely yields a thumbnail; YouTube's CDN URL is deterministic.
			r.Thumbnail = "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg"
		}
		if dur := na(fields[3]); dur != "" {
			if f, err := strconv.ParseFloat(dur, 64); err == nil && f > 0 {
				r.DurationSeconds = int(f + 0.5)
			}
		}
		results = append(results, r)
	}
	return results
}

// ---------------------------------------------------------------------------
// Scheduler internals
// ---------------------------------------------------------------------------

// pump starts waiting downloads while slots are free. Must be called with
// d.mu held. Returns state snapshots to notify once the lock is released.
func (d *Downloader) pump() []DownloadState {
	var notify []DownloadState
	for len(d.jobs) < d.maxConcurrent && len(d.waiting) > 0 {
		id := d.waiting[0]
		d.waiting = d.waiting[1:]
		st, ok := d.states[id]
		if !ok || st.Status != StatusPending {
			continue
		}
		if _, running := d.jobs[id]; running {
			// An in-flight process (e.g. after Invalidate + StartDownload)
			// will adopt this state when it reports progress.
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		j := &job{videoID: id, binary: d.binary, ctx: ctx, cancel: cancel}
		d.jobs[id] = j
		st.Status = StatusDownloading
		st.Phase = PhaseVideo
		notify = append(notify, *st)
		go d.runJob(j)
	}
	return notify
}

// runJob executes yt-dlp for one video and reports progress.
func (d *Downloader) runJob(j *job) {
	defer d.finishJob(j)

	videoURL := "https://www.youtube.com/watch?v=" + j.videoID
	outputTemplate := filepath.Join(d.cacheDir, j.videoID+".%(ext)s")

	cmd := exec.CommandContext(j.ctx, j.binary,
		"-f", "bv*[height<=720][vcodec^=avc1]+ba[ext=m4a]/b[height<=720]/b",
		"--merge-output-format", "mp4",
		"--retries", "3",
		"--fragment-retries", "3",
		"--socket-timeout", "15",
		"--no-update",
		"--no-playlist",
		"--newline",
		"-o", outputTemplate,
		videoURL,
	)
	// Ask yt-dlp to stop gracefully first so it can tear down ffmpeg children;
	// fall back to SIGKILL after WaitDelay.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		d.failJob(j, fmt.Sprintf("failed to create stdout pipe: %v", err))
		return
	}
	cmd.Stderr = cmd.Stdout // merge stderr into stdout

	if err := cmd.Start(); err != nil {
		d.failJob(j, fmt.Sprintf("failed to start %s: %v", j.binary, err))
		return
	}
	log.Printf("[ytdl] Download started for %s (%s)", j.videoID, j.binary)

	p := newProgressParser()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		if p.feed(scanner.Text()) {
			d.updateProgress(j, p)
		}
	}
	waitErr := cmd.Wait()

	if j.ctx.Err() != nil {
		// Cancelled: state already removed by Cancel; just tidy up.
		d.removePartialsUnlessSuperseded(j)
		return
	}

	if waitErr != nil {
		msg := p.errorMessage(fmt.Sprintf("yt-dlp exited with error: %v", waitErr))
		log.Printf("[ytdl] Download failed for %s: %s (%v)\n[ytdl] yt-dlp output tail for %s:\n%s",
			j.videoID, msg, waitErr, j.videoID, indent(p.tail))
		d.removePartialsUnlessSuperseded(j)
		d.failJob(j, msg)
		return
	}

	fp := d.findCachedFile(j.videoID)
	if fp == "" {
		log.Printf("[ytdl] yt-dlp exited 0 for %s but no final file found. Output tail:\n%s", j.videoID, indent(p.tail))
		d.removePartialsUnlessSuperseded(j)
		d.failJob(j, "download completed but file not found")
		return
	}
	// yt-dlp normally removes intermediates after merging; be sure.
	d.removePartialsUnlessSuperseded(j)

	d.mu.Lock()
	st, ok := d.states[j.videoID]
	if !ok {
		st = &DownloadState{VideoID: j.videoID}
		d.states[j.videoID] = st
	}
	st.Status = StatusReady
	st.Phase = PhaseReady
	st.Progress = 100
	st.FilePath = fp
	st.Speed = ""
	st.ETASeconds = 0
	st.Error = ""
	cp := *st
	cb := d.onProgress
	d.mu.Unlock()

	log.Printf("[ytdl] Download complete for %s -> %s", j.videoID, fp)
	fire(cb, []DownloadState{cp})
}

// finishJob releases the job's slot and starts the next waiting download.
func (d *Downloader) finishJob(j *job) {
	j.cancel()
	d.mu.Lock()
	if cur, ok := d.jobs[j.videoID]; ok && cur == j {
		delete(d.jobs, j.videoID)
	}
	notify := d.pump()
	cb := d.onProgress
	d.mu.Unlock()
	fire(cb, notify)
}

// updateProgress copies parser output into the shared state and notifies.
func (d *Downloader) updateProgress(j *job, p *progressParser) {
	d.mu.Lock()
	if cur, ok := d.jobs[j.videoID]; !ok || cur != j {
		d.mu.Unlock()
		return // cancelled or superseded
	}
	st, ok := d.states[j.videoID]
	if !ok {
		d.mu.Unlock()
		return // invalidated; a later StartDownload will re-attach
	}
	st.Status = StatusDownloading
	st.Phase = p.phase
	if p.progress > st.Progress {
		st.Progress = p.progress
	}
	st.Speed = p.speed
	st.ETASeconds = p.eta
	cp := *st
	cb := d.onProgress
	d.mu.Unlock()
	fire(cb, []DownloadState{cp})
}

// failJob marks the job's download as failed with a human-readable message.
func (d *Downloader) failJob(j *job, msg string) {
	d.mu.Lock()
	if cur, ok := d.jobs[j.videoID]; !ok || cur != j {
		d.mu.Unlock()
		return
	}
	st, ok := d.states[j.videoID]
	if !ok {
		st = &DownloadState{VideoID: j.videoID}
		d.states[j.videoID] = st
	}
	st.Status = StatusFailed
	st.Phase = PhaseFailed
	st.Error = msg
	st.Speed = ""
	st.ETASeconds = 0
	cp := *st
	cb := d.onProgress
	d.mu.Unlock()
	fire(cb, []DownloadState{cp})
}

// ---------------------------------------------------------------------------
// Output parsing
// ---------------------------------------------------------------------------

// progressParser turns yt-dlp's line output into phase/progress/speed/ETA and
// keeps a tail of recent lines for error reporting. It is deliberately pure
// (no I/O) so it can be unit-tested.
type progressParser struct {
	phase    Phase
	progress float64 // overall 0-100, monotonic
	speed    string
	eta      int

	destCount       int
	twoStreams      bool
	twoStreamsKnown bool
	outdatedVersion string
	sawOutdated     bool
	tail            []string
}

func newProgressParser() *progressParser {
	return &progressParser{phase: PhaseVideo}
}

// feed consumes one output line and reports whether progress state changed.
func (p *progressParser) feed(line string) bool {
	line = strings.TrimRight(line, "\r")
	if strings.TrimSpace(line) == "" {
		return false
	}
	p.pushTail(line)

	if strings.Contains(line, "older than 90 days") {
		p.sawOutdated = true
		if v := versionRegex.FindString(line); v != "" {
			p.outdatedVersion = v
		}
		return false
	}

	if m := formatsRegex.FindStringSubmatch(line); m != nil {
		p.twoStreamsKnown = true
		p.twoStreams = strings.Contains(m[1], "+")
		return false
	}

	if strings.HasPrefix(line, "[download] Destination:") ||
		(strings.HasPrefix(line, "[download]") && strings.Contains(line, "has already been downloaded")) {
		p.destCount++
		p.speed, p.eta = "", 0
		if p.destCount >= 2 {
			p.twoStreams, p.twoStreamsKnown = true, true
			p.phase = PhaseAudio
			p.bump(70)
		} else {
			p.phase = PhaseVideo
		}
		return true
	}

	if strings.HasPrefix(line, "[Merger]") {
		p.phase = PhaseMerging
		p.speed, p.eta = "", 0
		p.bump(95)
		return true
	}

	if m := progressRegex.FindStringSubmatch(line); m != nil {
		pct, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return false
		}
		if p.phase == PhaseQueued || p.phase == "" {
			p.phase = PhaseVideo
		}
		p.bump(mapProgress(p.phase, pct, p.twoStreams || !p.twoStreamsKnown))
		p.speed = ""
		if sm := speedRegex.FindStringSubmatch(line); sm != nil && !strings.HasPrefix(sm[1], "Unknown") {
			p.speed = sm[1]
		}
		p.eta = 0
		if em := etaRegex.FindStringSubmatch(line); em != nil {
			p.eta = parseETA(em[1])
		}
		return true
	}
	return false
}

// bump raises progress, never lowering it.
func (p *progressParser) bump(v float64) {
	if v > 100 {
		v = 100
	}
	if v > p.progress {
		p.progress = v
	}
}

func (p *progressParser) pushTail(line string) {
	p.tail = append(p.tail, line)
	if len(p.tail) > outputTailLines {
		p.tail = p.tail[len(p.tail)-outputTailLines:]
	}
}

// errorMessage derives a human-readable failure reason from the output tail:
// the last ERROR: line, else the last WARNING: line, else the last non-empty
// line, else fallback. If an "older than 90 days" warning was seen, an
// update hint is appended.
func (p *progressParser) errorMessage(fallback string) string {
	msg := ""
	for i := len(p.tail) - 1; i >= 0 && msg == ""; i-- {
		if s := strings.TrimSpace(p.tail[i]); strings.HasPrefix(s, "ERROR:") {
			msg = strings.TrimSpace(strings.TrimPrefix(s, "ERROR:"))
		}
	}
	for i := len(p.tail) - 1; i >= 0 && msg == ""; i-- {
		s := strings.TrimSpace(p.tail[i])
		if strings.HasPrefix(s, "WARNING:") && !strings.Contains(s, "older than 90 days") {
			msg = strings.TrimSpace(strings.TrimPrefix(s, "WARNING:"))
		}
	}
	for i := len(p.tail) - 1; i >= 0 && msg == ""; i-- {
		if s := strings.TrimSpace(p.tail[i]); s != "" && !strings.Contains(s, "older than 90 days") {
			msg = s
		}
	}
	if msg == "" {
		msg = fallback
	}
	if p.sawOutdated {
		msg += " (" + p.outdatedHint() + ")"
	}
	return msg
}

func (p *progressParser) outdatedHint() string {
	if p.outdatedVersion != "" {
		return "yt-dlp " + p.outdatedVersion + " is outdated — update it"
	}
	return "yt-dlp is outdated — update it"
}

// mapProgress maps a per-stream percentage to overall progress:
// two streams: video 0-70, audio 70-95, merging 95-99, ready 100;
// single stream: video 0-95.
func mapProgress(phase Phase, pct float64, twoStreams bool) float64 {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	switch phase {
	case PhaseVideo:
		if twoStreams {
			return pct * 0.70
		}
		return pct * 0.95
	case PhaseAudio:
		return 70 + pct*0.25
	case PhaseMerging:
		return 95 + pct*0.04
	case PhaseReady:
		return 100
	}
	return 0
}

// parseETA parses "MM:SS" or "HH:MM:SS"; anything else yields 0.
func parseETA(s string) int {
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0
	}
	total := 0
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return 0
		}
		total = total*60 + n
	}
	return total
}

// ---------------------------------------------------------------------------
// Filesystem helpers
// ---------------------------------------------------------------------------

// findCachedFile looks for a downloaded file matching the video ID.
// Only final outputs named exactly "<ID>.<ext>" are accepted; yt-dlp
// intermediates (ID.f137.mp4, ID.temp.mp4, *.part, *.ytdl) are rejected.
func (d *Downloader) findCachedFile(videoID string) string {
	pattern := filepath.Join(d.cacheDir, videoID+".*")
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}
	var candidates []string
	for _, m := range matches {
		if !isFinalName(videoID, filepath.Base(m)) {
			continue
		}
		if fi, err := os.Stat(m); err != nil || fi.IsDir() {
			continue
		}
		candidates = append(candidates, m)
	}
	if len(candidates) == 0 {
		return ""
	}
	// Prefer .mp4, fall back to first match
	for _, m := range candidates {
		if strings.HasSuffix(m, ".mp4") {
			return m
		}
	}
	return candidates[0]
}

// removePartials deletes this video's intermediates (ID.part, ID.fNNN.*,
// ID.temp.*, ID.ytdl, ID.ext.part) but never a final ID.<ext>.
func (d *Downloader) removePartials(videoID string) int {
	if videoID == "" {
		return 0
	}
	matches, err := filepath.Glob(filepath.Join(d.cacheDir, videoID+".*"))
	if err != nil {
		return 0
	}
	count := 0
	for _, m := range matches {
		name := filepath.Base(m)
		if isFinalName(videoID, name) {
			continue
		}
		if err := os.Remove(m); err == nil {
			count++
		}
	}
	if count > 0 {
		log.Printf("[ytdl] Removed %d partial file(s) for %s", count, videoID)
	}
	return count
}

// removePartialsUnlessSuperseded removes the job's partials unless a newer
// job for the same video has taken over (so we never delete a restart's
// in-progress files).
func (d *Downloader) removePartialsUnlessSuperseded(j *job) {
	d.mu.Lock()
	cur, running := d.jobs[j.videoID]
	d.mu.Unlock()
	if !running || cur == j {
		d.removePartials(j.videoID)
	}
}

// isFinalName reports whether name is a completed output for videoID
// ("<ID>.<ext>" with no intermediate markers).
func isFinalName(videoID, name string) bool {
	if !strings.HasPrefix(name, videoID+".") {
		return false
	}
	ext := strings.TrimPrefix(name, videoID+".")
	if ext == "" || strings.Contains(ext, ".") {
		return false // ID.f137.mp4, ID.temp.mp4, ID.mp4.part ...
	}
	for _, r := range ext {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return ext != "part" && ext != "ytdl"
}

// isFragmentName reports whether a file name is a yt-dlp intermediate.
func isFragmentName(name string) bool {
	return strings.HasSuffix(name, ".part") ||
		strings.HasSuffix(name, ".ytdl") ||
		strings.Contains(name, ".temp.") ||
		fragmentRegex.MatchString(name)
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

func (d *Downloader) binaryName() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.binary == "" {
		return DefaultBinary
	}
	return d.binary
}

// resolveBinary returns the absolute path of the executable, via PATH lookup
// for bare names or stat for explicit paths.
func resolveBinary(bin string) (string, error) {
	if strings.ContainsRune(bin, '/') || strings.ContainsRune(bin, filepath.Separator) {
		fi, err := os.Stat(bin)
		if err != nil {
			return "", err
		}
		if fi.IsDir() {
			return "", fmt.Errorf("%s is a directory", bin)
		}
		abs, err := filepath.Abs(bin)
		if err != nil {
			return bin, nil
		}
		return abs, nil
	}
	return exec.LookPath(bin)
}

func runVersion(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func readyState(videoID, fp string) *DownloadState {
	return &DownloadState{
		VideoID:  videoID,
		Status:   StatusReady,
		Phase:    PhaseReady,
		Progress: 100,
		FilePath: fp,
	}
}

// fire invokes the callback with a private copy of each snapshot. Must be
// called without d.mu held.
func fire(cb ProgressCallback, states []DownloadState) {
	if cb == nil {
		return
	}
	for i := range states {
		cp := states[i]
		cb(cp.VideoID, &cp)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func remove(list []string, s string) []string {
	out := list[:0]
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

func na(s string) string {
	s = strings.TrimSpace(s)
	if s == "NA" || s == "None" || s == "null" {
		return ""
	}
	return s
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func lastErrorLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "ERROR:") {
			return strings.TrimSpace(strings.TrimPrefix(l, "ERROR:"))
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

func indent(lines []string) string {
	if len(lines) == 0 {
		return "    (no output)"
	}
	return "    " + strings.Join(lines, "\n    ")
}
