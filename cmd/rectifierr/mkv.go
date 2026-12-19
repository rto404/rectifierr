package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

type mkvIdentify struct {
	Container struct {
		Type string `json:"type"`
	} `json:"container"`
	Tracks []mkvTrack `json:"tracks"`
}

type mkvTrack struct {
	ID         int    `json:"id"`
	Type       string `json:"type"`
	Codec      string `json:"codec"`
	Properties struct {
		Language     string `json:"language"`
		DefaultTrack bool   `json:"default_track"`
	} `json:"properties"`
}

// audioJob is one file for the audio scan worker. honorState carries the
// driver's decision to consult the scan-state DB (quick scans with a current
// settings epoch); full scans and webhook imports always scan. quick marks
// jobs belonging to a quick-scan run so its summary counters stay accurate
// even when the settings epoch forces a full re-check.
type audioJob struct {
	path       string
	honorState bool
	quick      bool
}

var (
	audioQueue  chan audioJob
	queuedAudio sync.Map
)

// Quick-scan counters, reset at the start of each scanChangedFiles run and
// reported in its summary line.
var (
	qcIgnored atomic.Int64
	qcScanned atomic.Int64
	qcUpdated atomic.Int64
	qcErrors  atomic.Int64
)

// exeDir returns the folder holding this binary ("" when it can't be
// determined). Portable MKVToolNix installs dropped next to the exe are found
// here — a bare PATH lookup would never see them.
func exeDir() string {
	if p, err := os.Executable(); err == nil {
		if dir := filepath.Dir(p); dir != "" && dir != "." {
			return dir
		}
	}
	return ""
}

// isRunnable reports whether p is an existing executable file (exec-bit
// checked on Unix; on Windows existence is enough since executability comes
// from the extension).
func isRunnable(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return st.Mode()&0111 != 0
}

// resolveMkvTool locates one MKVToolNix binary: the configured portable
// folder first, then the app's own folder, then PATH. Returns the path to
// exec plus whether it was found.
func resolveMkvTool(name string) (string, bool) {
	return resolveMkvToolIn(config.MkvToolsDir, name)
}

// resolveMkvToolIn is resolveMkvTool for an explicit folder, so the
// Check-tools endpoint can probe a freshly typed path without applying it
// (and without touching the live config, which other handlers read).
func resolveMkvToolIn(dir, name string) (string, bool) {
	files := []string{name}
	if runtime.GOOS == "windows" {
		files = []string{name + ".exe", name}
	}
	for _, d := range []string{dir, exeDir()} {
		if d == "" {
			continue
		}
		for _, f := range files {
			if p := filepath.Join(d, f); isRunnable(p) {
				return p, true
			}
		}
	}
	for _, f := range files {
		if p, err := exec.LookPath(f); err == nil {
			return p, true
		}
	}
	return "", false
}

// resolveMkvTools locates mkvmerge and mkvpropedit and records the results on
// config for the scan worker and the settings UI. A nil error means both were
// found; otherwise it names what's missing and where we looked.
func resolveMkvTools() error {
	merge, okMerge := resolveMkvTool("mkvmerge")
	propedit, okPropedit := resolveMkvTool("mkvpropedit")
	config.MkvMergePath, config.MkvPropeditPath = merge, propedit
	if okMerge && okPropedit {
		return nil
	}
	var missing []string
	if !okMerge {
		missing = append(missing, "mkvmerge")
	}
	if !okPropedit {
		missing = append(missing, "mkvpropedit")
	}
	where := "PATH and the app's own folder"
	if config.MkvToolsDir != "" {
		where = fmt.Sprintf("%q, the app's own folder and PATH", config.MkvToolsDir)
	}
	return fmt.Errorf("%s not found (looked in %s) — install MKVToolNix or set its folder in Settings",
		strings.Join(missing, " and "), where)
}

// mkvMergeBin / mkvPropeditBin return the resolved tool path, falling back to
// the bare binary name when resolution hasn't run (so the exec error still
// names the tool instead of an empty string).
func mkvMergeBin() string {
	if config.MkvMergePath != "" {
		return config.MkvMergePath
	}
	return "mkvmerge"
}

func mkvPropeditBin() string {
	if config.MkvPropeditPath != "" {
		return config.MkvPropeditPath
	}
	return "mkvpropedit"
}

// startAudioScanner boots the worker that processes queued files one at a time.
// mkvpropedit edits files in place, so concurrent edits on the same file are unsafe.
func startAudioScanner() {
	audioQueue = make(chan audioJob, 8192)
	go func() {
		for job := range audioQueue {
			scanFileAudio(job.path, job.honorState, job.quick)
			queuedAudio.Delete(job.path)
		}
	}()
}

// queueAudioScan enqueues a file for the audio scan worker, deduping paths
// that are already queued or being processed.
func queueAudioScan(path string, honorState, quick bool) {
	if _, loaded := queuedAudio.LoadOrStore(path, struct{}{}); loaded {
		return
	}
	audioQueue <- audioJob{path: path, honorState: honorState, quick: quick}
}

var (
	scanMu      sync.Mutex
	scanRunning bool
)

// scanLibraryFiles walks every series and movie directory and enqueues all
// video files for the audio default-language scan. Never runs two library
// scans at once. The worker is drained before the summary line so the per-file
// results are logged before "queued N files", letting the UI fold the whole
// run as one collapsible block. Radarr movies are covered alongside Sonarr
// series; either source may be unconfigured.
func scanLibraryFiles() {
	scanMu.Lock()
	if scanRunning {
		scanMu.Unlock()
		logf("MKV", tagLog, "Full library scan already running, skipping.")
		return
	}
	scanRunning = true
	scanMu.Unlock()
	defer func() {
		scanMu.Lock()
		scanRunning = false
		scanMu.Unlock()
	}()

	var series []Series
	var movies []Movie
	if config.SonarrURL != "" {
		var err error
		series, err = getSeries()
		if err != nil {
			logf("MKV", tagError, "Could not fetch series list: %v", err)
		}
	}
	if config.RadarrURL != "" {
		var err error
		movies, err = getMovies()
		if err != nil {
			logf("MKV", tagError, "Could not fetch movie list: %v", err)
		}
	}
	if config.SonarrURL == "" && config.RadarrURL == "" {
		logf("MKV", tagError, "Neither Sonarr nor Radarr is configured; nothing to scan.")
		return
	}

	logf("MKV", tagLog, "Full library scan: checking %d series, %d movies...", len(series), len(movies))
	count := 0
	visited := make(map[string]bool)
	for _, s := range series {
		root := resolveSonarrPath(s.Path)
		if root == "" {
			continue
		}
		count += walkScanRoot(root, s.Path, "Sonarr", visited, false, false)
	}
	for _, m := range movies {
		root := resolveRadarrPath(m.MoviePath())
		if root == "" {
			continue
		}
		count += walkScanRoot(root, m.MoviePath(), "Radarr", visited, false, false)
	}

	for queueBusy() {
		time.Sleep(200 * time.Millisecond)
	}

	if dropped, err := pruneScanState(visited); err != nil {
		logf("MKV", tagError, "Pruning scan state: %v", err)
	} else if dropped > 0 {
		logf("MKV", tagLog, "Pruned %d stale scan-state entries (deleted/renamed files).", dropped)
	}
	noteScanEpoch()

	logf("MKV", tagLog, "Full library scan: queued %d files.", count)
}

// walkScanRoot walks one series/movie root, queueing Matroska files for the
// audio scan and marking them visited. Returns the number of files queued.
func walkScanRoot(root, remote, source string, visited map[string]bool, honorState, quick bool) int {
	n := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				if path == root && root != remote {
					logf("MKV", tagWarning, "Skipping %s (%s %s): path does not exist (check path mappings; media may have no files yet).", path, source, remote)
				} else {
					logf("MKV", tagWarning, "Skipping %s: path does not exist (media may have no files yet).", path)
				}
			} else {
				logf("MKV", tagError, "Walking %s: %v", path, err)
			}
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if isMkvFile(path) {
			queueAudioScan(path, honorState, quick)
			if visited != nil {
				visited[filepath.Clean(path)] = true
			}
			n++
		}
		return nil
	})
	if err != nil {
		logf("MKV", tagError, "Scanning %s: %v", root, err)
	}
	return n
}

// scanChangedFiles walks every series and movie directory like
// scanLibraryFiles but only enqueues files the scan-state DB has not seen at
// their current size+mtime. Unchanged files are logged as IGNORED (never SKIP)
// and reported in the summary line. Never runs at the same time as another
// library scan.
func scanChangedFiles() {
	scanMu.Lock()
	if scanRunning {
		scanMu.Unlock()
		logf("MKV", tagLog, "Library scan already running, skipping.")
		return
	}
	scanRunning = true
	scanMu.Unlock()
	defer func() {
		scanMu.Lock()
		scanRunning = false
		scanMu.Unlock()
	}()

	var series []Series
	var movies []Movie
	if config.SonarrURL != "" {
		var err error
		series, err = getSeries()
		if err != nil {
			logf("MKV", tagError, "Could not fetch series list: %v", err)
		}
	}
	if config.RadarrURL != "" {
		var err error
		movies, err = getMovies()
		if err != nil {
			logf("MKV", tagError, "Could not fetch movie list: %v", err)
		}
	}
	if config.SonarrURL == "" && config.RadarrURL == "" {
		logf("MKV", tagError, "Neither Sonarr nor Radarr is configured; nothing to scan.")
		return
	}

	// honorState is decided once per run: state must exist and the preferences
	// epoch must be current, otherwise every file is (re-)checked.
	honorState := scanStateAvailable() && !scanEpochChanged()
	if scanStateAvailable() && !honorState {
		logf("MKV", tagLog, "Preferences changed since last scan, checking all files.")
	}

	qcIgnored.Store(0)
	qcScanned.Store(0)
	qcUpdated.Store(0)
	qcErrors.Store(0)

	logf("MKV", tagLog, "Quick scan: checking %d series, %d movies...", len(series), len(movies))
	count := 0
	for _, s := range series {
		root := resolveSonarrPath(s.Path)
		if root == "" {
			continue
		}
		count += walkScanRoot(root, s.Path, "Sonarr", nil, honorState, true)
	}
	for _, m := range movies {
		root := resolveRadarrPath(m.MoviePath())
		if root == "" {
			continue
		}
		count += walkScanRoot(root, m.MoviePath(), "Radarr", nil, honorState, true)
	}

	for queueBusy() {
		time.Sleep(200 * time.Millisecond)
	}

	noteScanEpoch()

	logf("MKV", tagLog, "Quick scan: checked %d files (%d unchanged, %d updated, %d errors).",
		count, qcIgnored.Load(), qcUpdated.Load(), qcErrors.Load())
}

// queueBusy reports whether any file is still queued or being processed.
func queueBusy() bool {
	busy := false
	queuedAudio.Range(func(_, _ any) bool {
		busy = true
		return false
	})
	return busy
}

func isMkvFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mkv", ".mk3d", ".mka":
		return true
	}
	return false
}

// scanFileAudio checks a single file's audio tracks and, if needed, changes the
// default audio track to Japanese. It never remuxes: setting flag-default via
// mkvpropedit is a header-only, in-place edit.
//
// When honorState is set (quick scans with a current settings epoch), files
// already seen at their current size+mtime are logged as IGNORED without
// spawning mkvmerge. Every other outcome funnels through success/failure so
// the scan-state DB mirrors what was logged: a failed fingerprint is never
// recorded, so errored files are retried by the next scan.
func scanFileAudio(path string, honorState, quick bool) {
	key := filepath.Clean(path)
	if !isMkvFile(path) {
		logf("MKV", tagSkip, "%s - not a Matroska file", path)
		return
	}

	fi, err := os.Stat(path)
	if err != nil {
		logf("MKV", tagError, "%s - cannot access file: %v (check path mappings in Settings and that the container mounts the same media as Sonarr/Radarr)", path, err)
		// Vanished files are log-only (nothing to retry); other access
		// failures are recorded so they show up in the errors list.
		if !os.IsNotExist(err) {
			recordError(key, err.Error())
			if quick {
				qcErrors.Add(1)
			}
		}
		return
	}
	size, nano := fi.Size(), fi.ModTime().UnixNano()

	if honorState && checkSeen(key, size, nano) {
		qcIgnored.Add(1)
		logf("MKV", tagIgnored, "%s - already checked, unchanged", path)
		return
	}
	if quick {
		qcScanned.Add(1)
	}

	success := func() {
		recordSuccess(key, size, nano)
	}
	failure := func(msg string) {
		recordError(key, msg)
		if quick {
			qcErrors.Add(1)
		}
	}

	audio, err := identifyAudioTracks(path)
	if err != nil {
		logf("MKV", tagError, "%s - %v", path, err)
		failure(err.Error())
		return
	}

	if len(audio) == 0 {
		logf("MKV", tagSkip, "%s - no audio tracks found", path)
		success()
		return
	}
	if len(audio) == 1 {
		logf("MKV", tagSkip, "%s - only one audio track (%s), leaving default as-is",
			path, langDisplay(audio[0].Properties.Language))
		success()
		return
	}

	jpnIdx := -1
	for i, t := range audio {
		if isWantedLanguage(t.Properties.Language) {
			jpnIdx = i
			break
		}
	}
	if jpnIdx == -1 {
		langs := make([]string, 0, len(audio))
		for _, t := range audio {
			langs = append(langs, langDisplay(t.Properties.Language))
		}
		logf("MKV", tagSkip, "%s - no preferred audio track (wanted: %s; found: %s)",
			path, wantedDisplay(), strings.Join(langs, ", "))
		success()
		return
	}

	alreadyDefault := audio[jpnIdx].Properties.DefaultTrack
	var toClear []int
	for i, t := range audio {
		if t.Properties.DefaultTrack && !isWantedLanguage(t.Properties.Language) {
			toClear = append(toClear, i)
		}
	}
	if alreadyDefault && len(toClear) == 0 {
		logf("MKV", tagSkip, "%s - default audio is already a preferred language (%s)",
			path, langDisplay(audio[jpnIdx].Properties.Language))
		success()
		return
	}

	if err := setDefaultAudioTrack(path, jpnIdx, toClear); err != nil {
		logf("MKV", tagError, "%s - failed to set default audio: %v", path, err)
		failure(err.Error())
		return
	}
	// The in-place edit changes size/mtime, so re-stat: the recorded
	// fingerprint must describe the file as it is now, not as it was.
	if rfi, rerr := os.Stat(path); rerr == nil {
		size, nano = rfi.Size(), rfi.ModTime().UnixNano()
	}
	recordSuccess(key, size, nano)
	if quick {
		qcUpdated.Add(1)
	}
	logf("MKV", tagUpdate, "%s - default audio set to %s (track a%d)",
		path, langDisplay(audio[jpnIdx].Properties.Language), jpnIdx+1)
}

// identifyAudioTracks runs mkvmerge to list the file's audio tracks.
func identifyAudioTracks(path string) ([]mkvTrack, error) {
	cmd := newToolCmd(mkvMergeBin(), "-J", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("mkvmerge failed: %v (%s)", err,
				abbrev(strings.TrimSpace(string(ee.Stderr))))
		}
		return nil, fmt.Errorf("mkvmerge failed: %w", err)
	}

	var id mkvIdentify
	if err := json.Unmarshal(out, &id); err != nil {
		return nil, fmt.Errorf("could not parse mkvmerge output: %w", err)
	}

	var audio []mkvTrack
	for _, t := range id.Tracks {
		if t.Type == "audio" {
			audio = append(audio, t)
		}
	}
	return audio, nil
}

// setDefaultAudioTrack makes the Japanese audio track the default and clears
// the default flag on the given other audio tracks, all in a single in-place
// edit. Audio tracks are addressed by their ordinal in the file (track:aN).
func setDefaultAudioTrack(path string, jpnIdx int, toClear []int) error {
	args := []string{path}
	for _, idx := range toClear {
		args = append(args, "--edit", fmt.Sprintf("track:a%d", idx+1), "--set", "flag-default=0")
	}
	args = append(args, "--edit", fmt.Sprintf("track:a%d", jpnIdx+1), "--set", "flag-default=1")

	cmd := newToolCmd(mkvPropeditBin(), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mkvpropedit failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// isWantedLanguage reports whether a track's language tag matches any of the
// configured preferred languages (Settings.AudioLanguages, comma-separated;
// defaults to Japanese). Matching ignores case, region suffixes and punctuation,
// so "ja_JP", "JPN", "[ja]" etc. all work.
func isWantedLanguage(lang string) bool {
	norm := normalizeLang(lang)
	for _, tag := range wantedTags() {
		if norm == tag {
			return true
		}
	}
	return false
}

// wantedTags returns the normalized list of preferred language tags.
func wantedTags() []string {
	var out []string
	for _, p := range strings.Split(config.AudioLanguages, ",") {
		if t := normalizeLang(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// wantedDisplay returns the raw comma-separated list for log messages.
func wantedDisplay() string {
	if strings.TrimSpace(config.AudioLanguages) == "" {
		return defaultAudioLanguages
	}
	return config.AudioLanguages
}

func normalizeLang(lang string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(lang)) {
		if unicode.IsLetter(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func langDisplay(lang string) string {
	if strings.TrimSpace(lang) == "" {
		return "und"
	}
	return lang
}

func abbrev(s string) string {
	const maxLen = 500
	if len(s) > maxLen {
		return s[:maxLen] + "..."
	}
	return s
}
