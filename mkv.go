package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

var (
	audioQueue  chan string
	queuedAudio sync.Map
)

// startAudioScanner boots the worker that processes queued files one at a time.
// mkvpropedit edits files in place, so concurrent edits on the same file are unsafe.
func startAudioScanner() {
	audioQueue = make(chan string, 8192)
	go func() {
		for path := range audioQueue {
			scanFileAudio(path)
			queuedAudio.Delete(path)
		}
	}()
}

// queueAudioScan enqueues a file for the audio scan worker, deduping paths
// that are already queued or being processed.
func queueAudioScan(path string) {
	if _, loaded := queuedAudio.LoadOrStore(path, struct{}{}); loaded {
		return
	}
	audioQueue <- path
}

var (
	scanMu      sync.Mutex
	scanRunning bool
)

// scanLibraryFiles walks every series directory and enqueues all video files
// for the audio default-language scan. Never runs two library scans at once.
// The worker is drained before the summary line so the per-file results are
// logged before "queued N files", letting the UI fold the whole run as one
// collapsible block.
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

	series, err := getSeries()
	if err != nil {
		logf("MKV", tagError, "Could not fetch series list: %v", err)
		return
	}

	logf("MKV", tagLog, "Full library scan: checking %d series...", len(series))
	count := 0
	for _, s := range series {
		root := resolveLocalPath(s.Path)
		if root == "" {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					logf("MKV", tagWarning, "Skipping %s: path does not exist (series may have no files yet).", path)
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
				queueAudioScan(path)
				count++
			}
			return nil
		})
		if err != nil {
			logf("MKV", tagError, "Scanning %s: %v", root, err)
		}
	}

	for queueBusy() {
		time.Sleep(200 * time.Millisecond)
	}

	logf("MKV", tagLog, "Full library scan: queued %d files.", count)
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
func scanFileAudio(path string) {
	if !isMkvFile(path) {
		logf("MKV", tagSkip, "%s - not a Matroska file", path)
		return
	}

	if _, err := os.Stat(path); err != nil {
		logf("MKV", tagError, "%s - cannot access file: %v (check the container mounts the same media as Sonarr)", path, err)
		return
	}

	audio, err := identifyAudioTracks(path)
	if err != nil {
		logf("MKV", tagError, "%s - %v", path, err)
		return
	}

	if len(audio) == 0 {
		logf("MKV", tagSkip, "%s - no audio tracks found", path)
		return
	}
	if len(audio) == 1 {
		logf("MKV", tagSkip, "%s - only one audio track (%s), leaving default as-is",
			path, langDisplay(audio[0].Properties.Language))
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
		return
	}

	if err := setDefaultAudioTrack(path, jpnIdx, toClear); err != nil {
		logf("MKV", tagError, "%s - failed to set default audio: %v", path, err)
		return
	}
	logf("MKV", tagUpdate, "%s - default audio set to %s (track a%d)",
		path, langDisplay(audio[jpnIdx].Properties.Language), jpnIdx+1)
}

// identifyAudioTracks runs mkvmerge to list the file's audio tracks.
func identifyAudioTracks(path string) ([]mkvTrack, error) {
	cmd := exec.Command("mkvmerge", "-J", path)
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

	cmd := exec.Command("mkvpropedit", args...)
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
