package ytdl

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"
)

// newTestDownloader builds a Downloader that will never spawn a process
// (maxConcurrent 0 keeps everything in the waiting queue).
func newTestDownloader(t *testing.T) *Downloader {
	t.Helper()
	d := newDownloader(t.TempDir(), "/nonexistent/yt-dlp")
	d.maxConcurrent = 0
	return d
}

func requireSh(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh not available")
	}
}

func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-yt-dlp")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	return p
}

// --- progress parsing -------------------------------------------------------

func TestProgressLineParsing(t *testing.T) {
	p := newProgressParser()
	if !p.feed("[download]  40.2% of 12.34MiB at 1.23MiB/s ETA 00:12") {
		t.Fatal("expected progress line to be recognised")
	}
	if p.speed != "1.23MiB/s" {
		t.Errorf("speed = %q, want 1.23MiB/s", p.speed)
	}
	if p.eta != 12 {
		t.Errorf("eta = %d, want 12", p.eta)
	}
	// Streams unknown -> assume two, so 40.2% of video maps to 0-70.
	if want := 40.2 * 0.70; p.progress < want-0.01 || p.progress > want+0.01 {
		t.Errorf("progress = %.2f, want %.2f", p.progress, want)
	}

	p.feed("[download] 100% of 12.34MiB in 00:00:05 at 2.50MiB/s")
	if p.eta != 0 {
		t.Errorf("eta should reset when absent, got %d", p.eta)
	}
	if p.speed != "2.50MiB/s" {
		t.Errorf("speed = %q", p.speed)
	}

	p.feed("[download]  55.0% of ~ 9.00MiB at Unknown B/s ETA Unknown")
	if p.speed != "" {
		t.Errorf("unknown speed should be empty, got %q", p.speed)
	}
	if p.eta != 0 {
		t.Errorf("unknown ETA should be 0, got %d", p.eta)
	}
	if p.progress != 70 {
		t.Errorf("progress must never go backwards: got %.2f, want 70", p.progress)
	}
}

func TestParseETA(t *testing.T) {
	cases := map[string]int{"00:12": 12, "01:02:03": 3723, "Unknown": 0, "12": 0, "a:b": 0}
	for in, want := range cases {
		if got := parseETA(in); got != want {
			t.Errorf("parseETA(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestPhaseMappingTwoStreams(t *testing.T) {
	p := newProgressParser()
	lines := []struct {
		line  string
		phase Phase
		min   float64
		max   float64
	}{
		{"[youtube] abc: Downloading webpage", PhaseVideo, 0, 0},
		{"[info] abc: Downloading 1 format(s): 137+140", PhaseVideo, 0, 0},
		{"[download] Destination: /cache/abc.f137.mp4", PhaseVideo, 0, 0},
		{"[download]  50.0% of 100MiB at 5MiB/s ETA 00:10", PhaseVideo, 35, 35},
		{"[download] 100% of 100MiB in 00:00:20 at 5MiB/s", PhaseVideo, 70, 70},
		{"[download] Destination: /cache/abc.f140.m4a", PhaseAudio, 70, 70},
		{"[download]  50.0% of 10MiB at 5MiB/s ETA 00:01", PhaseAudio, 82.5, 82.5},
		{"[download] 100% of 10MiB in 00:00:02 at 5MiB/s", PhaseAudio, 95, 95},
		{"[Merger] Merging formats into \"/cache/abc.mp4\"", PhaseMerging, 95, 95},
		{"Deleting original file /cache/abc.f137.mp4 (pass -k to keep)", PhaseMerging, 95, 95},
	}
	prev := 0.0
	for _, c := range lines {
		p.feed(c.line)
		if p.phase != c.phase {
			t.Errorf("after %q: phase = %q, want %q", c.line, p.phase, c.phase)
		}
		if p.progress < c.min-0.01 || p.progress > c.max+0.01 {
			t.Errorf("after %q: progress = %.2f, want %.2f-%.2f", c.line, p.progress, c.min, c.max)
		}
		if p.progress < prev {
			t.Errorf("after %q: progress went backwards %.2f -> %.2f", c.line, prev, p.progress)
		}
		prev = p.progress
	}
	if !p.twoStreams {
		t.Error("expected twoStreams to be detected")
	}
}

func TestPhaseMappingSingleStream(t *testing.T) {
	p := newProgressParser()
	p.feed("[info] abc: Downloading 1 format(s): 18")
	p.feed("[download] Destination: /cache/abc.mp4")
	p.feed("[download]  50.0% of 20MiB at 1MiB/s ETA 00:10")
	if p.phase != PhaseVideo {
		t.Errorf("phase = %q, want video", p.phase)
	}
	if want := 47.5; p.progress < want-0.01 || p.progress > want+0.01 {
		t.Errorf("progress = %.2f, want %.2f (single stream maps 0-95)", p.progress, want)
	}
	p.feed("[download] 100% of 20MiB in 00:00:20 at 1MiB/s")
	if p.progress != 95 {
		t.Errorf("progress = %.2f, want 95", p.progress)
	}
}

func TestMapProgressBounds(t *testing.T) {
	if got := mapProgress(PhaseVideo, 150, true); got != 70 {
		t.Errorf("clamped video = %.2f, want 70", got)
	}
	if got := mapProgress(PhaseVideo, -5, false); got != 0 {
		t.Errorf("negative pct = %.2f, want 0", got)
	}
	if got := mapProgress(PhaseAudio, 100, true); got != 95 {
		t.Errorf("audio 100%% = %.2f, want 95", got)
	}
	if got := mapProgress(PhaseMerging, 100, true); got != 99 {
		t.Errorf("merging 100%% = %.2f, want 99", got)
	}
	if got := mapProgress(PhaseReady, 0, true); got != 100 {
		t.Errorf("ready = %.2f, want 100", got)
	}
}

// --- error extraction -------------------------------------------------------

func TestErrorMessageWithOutdatedHint(t *testing.T) {
	p := newProgressParser()
	for _, l := range []string{
		"WARNING: Your yt-dlp version (2025.12.08) is older than 90 days! Please update to the latest version.",
		"[youtube] abc: Downloading webpage",
		"[download] Destination: /cache/abc.f616.mp4",
		"[download]   0.0% of 146.00MiB at Unknown B/s ETA Unknown",
		"ERROR: unable to download video data: HTTP Error 403: Forbidden",
		"",
	} {
		p.feed(l)
	}
	got := p.errorMessage("yt-dlp exited with error: exit status 1")
	want := "unable to download video data: HTTP Error 403: Forbidden (yt-dlp 2025.12.08 is outdated — update it)"
	if got != want {
		t.Errorf("errorMessage =\n  %q\nwant\n  %q", got, want)
	}
	if !p.sawOutdated || p.outdatedVersion != "2025.12.08" {
		t.Errorf("outdated warning not captured: saw=%v version=%q", p.sawOutdated, p.outdatedVersion)
	}
}

func TestErrorMessageFallbacks(t *testing.T) {
	// No ERROR line: use the last WARNING.
	p := newProgressParser()
	p.feed("[youtube] abc: Downloading webpage")
	p.feed("WARNING: [youtube] Signature extraction failed")
	if got := p.errorMessage("fallback"); got != "[youtube] Signature extraction failed" {
		t.Errorf("warning fallback = %q", got)
	}

	// No ERROR/WARNING: last non-empty line.
	p = newProgressParser()
	p.feed("[youtube] abc: Downloading webpage")
	p.feed("Killed")
	if got := p.errorMessage("fallback"); got != "Killed" {
		t.Errorf("last-line fallback = %q", got)
	}

	// Nothing at all: the fallback.
	p = newProgressParser()
	if got := p.errorMessage("yt-dlp exited with error: exit status 1"); got != "yt-dlp exited with error: exit status 1" {
		t.Errorf("empty fallback = %q", got)
	}

	// Only the outdated warning: hint without a duplicated warning line.
	p = newProgressParser()
	p.feed("WARNING: Your yt-dlp version (2025.12.08) is older than 90 days!")
	if got := p.errorMessage("exit status 1"); got != "exit status 1 (yt-dlp 2025.12.08 is outdated — update it)" {
		t.Errorf("outdated-only = %q", got)
	}
}

func TestTailRingBuffer(t *testing.T) {
	p := newProgressParser()
	for i := 0; i < 50; i++ {
		p.feed("line")
	}
	if len(p.tail) != outputTailLines {
		t.Errorf("tail len = %d, want %d", len(p.tail), outputTailLines)
	}
}

// --- filesystem -------------------------------------------------------------

func TestCleanupFragments(t *testing.T) {
	dir := t.TempDir()
	d := newDownloader(dir, "yt-dlp")
	for _, name := range []string{"abc.mp4", "abc.f137.mp4", "abc.part", "abc.temp.mp4", "xyz.ytdl", "def.webm.part"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if n := d.CleanupFragments(); n != 5 {
		t.Errorf("CleanupFragments removed %d, want 5", n)
	}
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !reflect.DeepEqual(left, []string{"abc.mp4"}) {
		t.Errorf("surviving files = %v, want [abc.mp4]", left)
	}
	if fp := d.findCachedFile("abc"); filepath.Base(fp) != "abc.mp4" {
		t.Errorf("findCachedFile = %q", fp)
	}
}

func TestRemovePartialsKeepsFinal(t *testing.T) {
	dir := t.TempDir()
	d := newDownloader(dir, "yt-dlp")
	for _, name := range []string{"abc.mp4", "abc.f137.mp4", "abc.mp4.part", "abc.ytdl", "abc.temp.mp4", "abcd.f1.mp4", "other.part"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if n := d.removePartials("abc"); n != 4 {
		t.Errorf("removePartials removed %d, want 4", n)
	}
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	sort.Strings(left)
	if !reflect.DeepEqual(left, []string{"abc.mp4", "abcd.f1.mp4", "other.part"}) {
		t.Errorf("surviving files = %v", left)
	}
}

func TestFindCachedFileRejectsFragments(t *testing.T) {
	dir := t.TempDir()
	d := newDownloader(dir, "yt-dlp")
	for _, name := range []string{"abc.f616.mp4", "abc.mp4.part", "abc.ytdl", "abc.temp.mp4"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if fp := d.findCachedFile("abc"); fp != "" {
		t.Errorf("fragments must not count as cached, got %q", fp)
	}
	if st := d.GetState("abc"); st != nil {
		t.Errorf("GetState should be nil with only fragments, got %+v", st)
	}
}

// --- version ----------------------------------------------------------------

func TestAssessVersion(t *testing.T) {
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	if stale, warn := assessVersion("2025.12.08", now); !stale || warn == "" {
		t.Errorf("2025.12.08 should be stale as of 2026-12-31 (stale=%v warn=%q)", stale, warn)
	}
	if stale, _ := assessVersion("2026.12.01", now); stale {
		t.Error("30-day-old version should not be stale")
	}
	if stale, _ := assessVersion("2026.10.02", now); stale {
		t.Error("exactly 90 days should not be stale")
	}
	if stale, _ := assessVersion("2026.10.01", now); !stale {
		t.Error("91 days should be stale")
	}
	if stale, _ := assessVersion("2026.11.15.232815", now); stale {
		t.Error("nightly suffix should still parse")
	}
	if stale, warn := assessVersion("garbage", now); stale || warn != "" {
		t.Errorf("unparseable version: stale=%v warn=%q", stale, warn)
	}
}

func TestCheckVersionInjectedRunner(t *testing.T) {
	requireSh(t)
	script := writeScript(t, "echo 2025.12.08")
	d := newDownloader(t.TempDir(), script)
	d.now = func() time.Time { return time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC) }

	info := d.CheckVersion()
	if !info.Installed {
		t.Fatalf("expected Installed, got %+v", info)
	}
	if info.Version != "2025.12.08" {
		t.Errorf("Version = %q", info.Version)
	}
	if info.Path != script {
		t.Errorf("Path = %q, want %q", info.Path, script)
	}
	if !info.Stale || info.Warning == "" {
		t.Errorf("expected stale with warning, got %+v", info)
	}

	// Injected runner path (no process spawned).
	d.versionRunner = func(string) (string, error) { return "2026.12.20\n", nil }
	info = d.CheckVersion()
	if info.Stale || info.Version != "2026.12.20" || info.Warning != "" {
		t.Errorf("fresh version: %+v", info)
	}
}

func TestCheckVersionMissingBinary(t *testing.T) {
	d := newDownloader(t.TempDir(), "/definitely/not/here/yt-dlp")
	info := d.CheckVersion()
	if info.Installed || info.Warning == "" {
		t.Errorf("expected not installed with warning, got %+v", info)
	}
	if d.IsAvailable() {
		t.Error("IsAvailable should be false")
	}
}

// --- scheduler --------------------------------------------------------------

func TestPrioritizeReordersWaitingQueue(t *testing.T) {
	d := newTestDownloader(t)
	for _, id := range []string{"a", "b", "c", "d"} {
		d.StartDownload(id)
	}
	if !reflect.DeepEqual(d.waiting, []string{"a", "b", "c", "d"}) {
		t.Fatalf("waiting = %v", d.waiting)
	}
	for _, id := range []string{"a", "d"} {
		st := d.GetState(id)
		if st == nil || st.Status != StatusPending || st.Phase != PhaseQueued {
			t.Errorf("state %s = %+v, want pending/queued", id, st)
		}
	}

	d.Prioritize("c", "zzz", "b", "c")
	if !reflect.DeepEqual(d.waiting, []string{"c", "b", "a", "d"}) {
		t.Errorf("after Prioritize: waiting = %v, want [c b a d]", d.waiting)
	}

	// Idempotent StartDownload does not duplicate entries.
	d.StartDownload("a")
	if !reflect.DeepEqual(d.waiting, []string{"c", "b", "a", "d"}) {
		t.Errorf("duplicate StartDownload changed queue: %v", d.waiting)
	}

	// Cancel removes from the queue and drops state.
	d.Cancel("b")
	if !reflect.DeepEqual(d.waiting, []string{"c", "a", "d"}) {
		t.Errorf("after Cancel: waiting = %v", d.waiting)
	}
	if d.GetState("b") != nil {
		t.Error("Cancel should drop state")
	}

	// Invalidate also drops a queued entry.
	d.Invalidate("d")
	if !reflect.DeepEqual(d.waiting, []string{"c", "a"}) {
		t.Errorf("after Invalidate: waiting = %v", d.waiting)
	}
}

func TestGetStateReturnsSnapshot(t *testing.T) {
	d := newTestDownloader(t)
	d.StartDownload("a")
	st := d.GetState("a")
	st.Status = StatusReady
	st.Progress = 100
	if again := d.GetState("a"); again.Status != StatusPending || again.Progress != 0 {
		t.Errorf("mutating the returned state leaked into the downloader: %+v", again)
	}
}

func TestStartDownloadCacheHit(t *testing.T) {
	dir := t.TempDir()
	d := newDownloader(dir, "/nonexistent/yt-dlp")
	d.maxConcurrent = 0
	if err := os.WriteFile(filepath.Join(dir, "hit.mp4"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	var got *DownloadState
	d.OnProgress(func(_ string, st *DownloadState) { got = st })
	d.StartDownload("hit")
	if got == nil || got.Status != StatusReady || got.Phase != PhaseReady || got.Progress != 100 {
		t.Errorf("cache hit callback = %+v", got)
	}
	if len(d.waiting) != 0 {
		t.Errorf("cache hit should not be queued: %v", d.waiting)
	}
	if fp := d.GetFilePath("hit"); filepath.Base(fp) != "hit.mp4" {
		t.Errorf("GetFilePath = %q", fp)
	}
}

func TestFailedDownloadViaFakeBinary(t *testing.T) {
	requireSh(t)
	script := writeScript(t, `echo "WARNING: Your yt-dlp version (2025.12.08) is older than 90 days!"
echo "[download] Destination: $PWD/ignored.f616.mp4"
echo "[download]   0.0% of 146.00MiB at Unknown B/s ETA Unknown"
echo "ERROR: unable to download video data: HTTP Error 403: Forbidden" >&2
exit 1`)
	dir := t.TempDir()
	d := newDownloader(dir, script)
	// Simulate a stray fragment left by this video.
	if err := os.WriteFile(filepath.Join(dir, "vid1.f616.mp4"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	done := make(chan DownloadState, 8)
	d.OnProgress(func(_ string, st *DownloadState) {
		if st.Status == StatusFailed || st.Status == StatusReady {
			done <- *st
		}
	})
	d.StartDownload("vid1")

	select {
	case st := <-done:
		if st.Status != StatusFailed || st.Phase != PhaseFailed {
			t.Fatalf("unexpected terminal state: %+v", st)
		}
		want := "unable to download video data: HTTP Error 403: Forbidden (yt-dlp 2025.12.08 is outdated — update it)"
		if st.Error != want {
			t.Errorf("Error = %q\nwant  %q", st.Error, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for failure callback")
	}

	// Slot released, fragment cleaned, state retrievable and retryable.
	deadline := time.Now().Add(2 * time.Second)
	for {
		d.mu.Lock()
		n := len(d.jobs)
		d.mu.Unlock()
		if n == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dir, "vid1.f616.mp4")); !os.IsNotExist(err) {
		t.Error("fragment should have been removed after failure")
	}
	if st := d.GetState("vid1"); st == nil || st.Status != StatusFailed {
		t.Errorf("GetState after failure = %+v", st)
	}
}

func TestConcurrencyCapAndCancel(t *testing.T) {
	requireSh(t)
	// A download that just sleeps until killed.
	script := writeScript(t, `echo "[download] Destination: x.f1.mp4"
sleep 30`)
	dir := t.TempDir()
	d := newDownloader(dir, script)
	d.SetMaxConcurrent(1)
	d.StartDownload("one")
	d.StartDownload("two")

	d.mu.Lock()
	running, waiting := len(d.jobs), append([]string(nil), d.waiting...)
	d.mu.Unlock()
	if running != 1 || !reflect.DeepEqual(waiting, []string{"two"}) {
		t.Fatalf("running=%d waiting=%v, want 1 / [two]", running, waiting)
	}
	if st := d.GetState("two"); st == nil || st.Phase != PhaseQueued {
		t.Errorf("second download should be queued, got %+v", st)
	}

	// Cancelling the running one promotes the queued one.
	d.Cancel("one")
	if d.GetState("one") != nil {
		t.Error("cancelled state should be gone")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := d.GetState("two")
		if st != nil && st.Status == StatusDownloading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued download was not promoted, state=%+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.Cancel("two")
}

// --- search -----------------------------------------------------------------

func TestParseSearchOutput(t *testing.T) {
	out := "id1\tTitle One\tChan\t215.0\thttp://x/1.jpg\r\n" +
		"id2\tTitle Two\tNA\tNA\tNA\n" +
		"malformed line without tabs\n" +
		"NA\tNo id\tc\t1\tt\n" +
		"\n"
	got := parseSearchOutput(out)
	want := []SearchResult{
		{ID: "id1", Title: "Title One", Channel: "Chan", DurationSeconds: 215, Thumbnail: "http://x/1.jpg"},
		{ID: "id2", Title: "Title Two", Thumbnail: "https://i.ytimg.com/vi/id2/hqdefault.jpg"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseSearchOutput =\n  %+v\nwant\n  %+v", got, want)
	}
}

func TestSearchViaFakeBinary(t *testing.T) {
	requireSh(t)
	script := writeScript(t, `case "$1" in
  ytsearch5:*) ;;
  *) echo "bad first arg: $1" >&2; exit 2 ;;
esac
printf 'id1\tTitle One\tChan\t215\thttp://x/1.jpg\n'
printf 'id2\tTitle Two\tNA\tNA\tNA\n'`)
	d := newDownloader(t.TempDir(), "yt-dlp")
	d.SetBinary(script)

	results, err := d.Search(context.Background(), "test query", 5)
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	want := []SearchResult{
		{ID: "id1", Title: "Title One", Channel: "Chan", DurationSeconds: 215, Thumbnail: "http://x/1.jpg"},
		{ID: "id2", Title: "Title Two", Thumbnail: "https://i.ytimg.com/vi/id2/hqdefault.jpg"},
	}
	if !reflect.DeepEqual(results, want) {
		t.Errorf("Search =\n  %+v\nwant\n  %+v", results, want)
	}

	if _, err := d.Search(context.Background(), "   ", 5); err == nil {
		t.Error("empty query should error")
	}
}

func TestSearchFailureReportsStderr(t *testing.T) {
	requireSh(t)
	script := writeScript(t, `echo "ERROR: Unable to extract search results" >&2; exit 1`)
	d := newDownloader(t.TempDir(), script)
	_, err := d.Search(context.Background(), "x", 3)
	if err == nil || err.Error() != "yt-dlp search failed: Unable to extract search results" {
		t.Errorf("err = %v", err)
	}
}
