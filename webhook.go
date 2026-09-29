package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
)

type Series struct {
	ID               int     `json:"id"`
	Title            string  `json:"title"`
	Path             string  `json:"path"`
	QualityProfileId int     `json:"qualityProfileId"`
	SeriesType       string  `json:"seriesType"`
	NextAiring       *string `json:"nextAiring"`
	LastAired        *string `json:"lastAired"`
}

type EpisodeFile struct {
	Path         string `json:"path"`
	RelativePath string `json:"relativePath"`
}

type WebhookPayload struct {
	EventType           string        `json:"eventType"`
	Series              Series        `json:"series"`
	EpisodeFile         *EpisodeFile  `json:"episodeFile"`
	EpisodeFiles        []EpisodeFile `json:"episodeFiles"`
	RenamedEpisodeFiles []EpisodeFile `json:"renamedEpisodeFiles"`
}

// webhookHandler receives Sonarr webhook events and dispatches them:
// SeriesAdd runs the series-type fix; Download/Rename queue an audio scan.
func webhookHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload WebhookPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		logf("WEBHOOK", tagError, "Failed to decode payload: %v", err)
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if payload.EventType == "Test" {
		w.WriteHeader(http.StatusOK)
		logf("WEBHOOK", tagWebhook, "Testing, webhook is working.")
		return
	}

	switch payload.EventType {
	case "SeriesAdd":
		logf("WEBHOOK", tagWebhook, "SeriesAdd event: %s (ID %d)", payload.Series.Title, payload.Series.ID)
		s, err := getSeriesByID(payload.Series.ID)
		if err != nil {
			logf("WEBHOOK", tagError, "Failed to fetch series %d: %v", payload.Series.ID, err)
			http.Error(w, "Internal error", http.StatusInternalServerError)
			return
		}
		processSeries(s)
		w.WriteHeader(http.StatusOK)
	case "Download":
		logf("WEBHOOK", tagWebhook, "Download event received, queueing mkv scan.")
		go enqueueEpisodeFile(payload)
		w.WriteHeader(http.StatusOK)
	case "Rename":
		logf("WEBHOOK", tagWebhook, "Rename event received, queueing mkv scan.")
		go enqueueRenamedFiles(payload)
		w.WriteHeader(http.StatusOK)
	default:
		logf("WEBHOOK", tagWebhook, "Ignoring event type: %s", payload.EventType)
		w.WriteHeader(http.StatusOK)
	}
}

// enqueueEpisodeFile resolves the imported file's absolute path and queues it
// for the audio scan. Sonarr sends this for the `Download` event in two shapes:
// a singular `episodeFile` (download-client import) or a plural `episodeFiles`
// (manual/untracked import). Both are handled.
func enqueueEpisodeFile(p WebhookPayload) {
	s := p.Series
	if ps, err := getSeriesByID(p.Series.ID); err == nil {
		s = ps
	} else if p.Series.Path == "" {
		logf("WEBHOOK", tagError, "Failed to fetch series %d for audio scan: %v", p.Series.ID, err)
		return
	}

	if p.EpisodeFile == nil && len(p.EpisodeFiles) == 0 {
		logf("WEBHOOK", tagLog, "No episode file in Download payload, skipping audio scan.")
		return
	}
	if p.Series.Title != "" {
		logf("WEBHOOK", tagLog, "Queueing audio scan for %s...", p.Series.Title)
	}
	if p.EpisodeFile != nil {
		queueResolvedAudioPath(p.EpisodeFile.Path, p.EpisodeFile.RelativePath, s)
	}
	for _, ef := range p.EpisodeFiles {
		queueResolvedAudioPath(ef.Path, ef.RelativePath, s)
	}
}

// enqueueRenamedFiles resolves each renamed file and queues them for the audio
// scan.
func enqueueRenamedFiles(p WebhookPayload) {
	s := p.Series
	if ps, err := getSeriesByID(p.Series.ID); err == nil {
		s = ps
	} else if p.Series.Path == "" {
		logf("WEBHOOK", tagError, "Failed to fetch series %d for audio scan: %v", p.Series.ID, err)
		return
	}

	if len(p.RenamedEpisodeFiles) == 0 {
		logf("WEBHOOK", tagLog, "No renamed episode files in Rename payload, skipping audio scan.")
		return
	}
	if p.Series.Title != "" {
		logf("WEBHOOK", tagLog, "Queueing audio scan for %d renamed file(s) in %s...",
			len(p.RenamedEpisodeFiles), p.Series.Title)
	}
	for _, rf := range p.RenamedEpisodeFiles {
		queueResolvedAudioPath(rf.Path, rf.RelativePath, s)
	}
}

// queueResolvedAudioPath queues a file for the audio scan, preferring Sonarr's
// full path and falling back to series path + relative path. The resolved path
// is translated onto the configured local media folder (config.MediaPath).
func queueResolvedAudioPath(path, relativePath string, s Series) {
	p := path
	if p == "" && relativePath != "" && s.Path != "" {
		p = filepath.Join(s.Path, relativePath)
	}
	if p == "" {
		return
	}
	// Webhook imports are new/changed by definition, so they always scan.
	queueAudioScan(resolveLocalPath(p), false, false)
}
