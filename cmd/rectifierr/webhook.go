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

// RadarrMovie is the `movie` object in Radarr webhook payloads. Radarr reports
// the movie folder as `folderPath` (older payloads/docs say `path`), so both
// are accepted.
type RadarrMovie struct {
	ID         int    `json:"id"`
	Title      string `json:"title"`
	FolderPath string `json:"folderPath"`
	Path       string `json:"path"`
}

// Dir returns the movie folder on Radarr's side.
func (m RadarrMovie) Dir() string {
	if m.FolderPath != "" {
		return m.FolderPath
	}
	return m.Path
}

// RadarrFile is one file in Radarr webhook payloads (`movieFile`,
// `renamedMovieFiles`). Rename entries carry the new `relativePath` plus the
// previous location.
type RadarrFile struct {
	Path                 string `json:"path"`
	RelativePath         string `json:"relativePath"`
	PreviousPath         string `json:"previousPath"`
	PreviousRelativePath string `json:"previousRelativePath"`
}

type WebhookPayload struct {
	EventType           string        `json:"eventType"`
	Series              Series        `json:"series"`
	EpisodeFile         *EpisodeFile  `json:"episodeFile"`
	EpisodeFiles        []EpisodeFile `json:"episodeFiles"`
	RenamedEpisodeFiles []EpisodeFile `json:"renamedEpisodeFiles"`
	Movie               *RadarrMovie  `json:"movie"`
	MovieFile           *RadarrFile   `json:"movieFile"`
	MovieFiles          []RadarrFile  `json:"movieFiles"`
	RenamedMovieFiles   []RadarrFile  `json:"renamedMovieFiles"`
}

// isRadarrPayload reports whether the payload came from Radarr (presence of
// any movie-scoped field) rather than Sonarr.
func (p WebhookPayload) isRadarrPayload() bool {
	return p.Movie != nil || p.MovieFile != nil || len(p.MovieFiles) > 0 || len(p.RenamedMovieFiles) > 0
}

// webhookHandler receives Sonarr and Radarr webhook events and dispatches
// them: SeriesAdd runs the series-type fix (Sonarr only); Download/Rename
// queue an audio scan for either source.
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
	case "MovieAdded":
		// Radarr has no series-type scan; just acknowledge.
		title := ""
		if payload.Movie != nil {
			title = payload.Movie.Title
		}
		logf("WEBHOOK", tagWebhook, "MovieAdded event: %s", title)
		w.WriteHeader(http.StatusOK)
	case "Download":
		if payload.isRadarrPayload() {
			logf("WEBHOOK", tagWebhook, "Download event received from Radarr, queueing mkv scan.")
			go enqueueMovieFile(payload)
		} else {
			logf("WEBHOOK", tagWebhook, "Download event received, queueing mkv scan.")
			go enqueueEpisodeFile(payload)
		}
		w.WriteHeader(http.StatusOK)
	case "Rename":
		if payload.isRadarrPayload() {
			logf("WEBHOOK", tagWebhook, "Rename event received from Radarr, queueing mkv scan.")
			go enqueueRenamedMovies(payload)
		} else {
			logf("WEBHOOK", tagWebhook, "Rename event received, queueing mkv scan.")
			go enqueueRenamedFiles(payload)
		}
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
// is translated onto local storage via the Sonarr path mapping (direct mode
// uses it verbatim; otherwise unmapped paths pass through unchanged).
func queueResolvedAudioPath(path, relativePath string, s Series) {
	p := path
	if p == "" && relativePath != "" && s.Path != "" {
		p = filepath.Join(s.Path, relativePath)
	}
	if p == "" {
		return
	}
	// Webhook imports are new/changed by definition, so they always scan.
	queueAudioScan(resolveSonarrPath(p), false, false)
}

// enqueueMovieFile resolves the imported movie file's absolute path and queues
// it for the audio scan. Radarr sends this for the `Download` event as a
// singular `movieFile`; a plural `movieFiles` shape is also accepted.
func enqueueMovieFile(p WebhookPayload) {
	folder := ""
	title := ""
	if p.Movie != nil {
		folder, title = p.Movie.Dir(), p.Movie.Title
		if p.Movie.ID != 0 && config.RadarrURL != "" {
			if m, err := getMovieByID(p.Movie.ID); err == nil {
				folder = m.MoviePath()
			} else if folder == "" {
				logf("WEBHOOK", tagError, "Failed to fetch movie %d for audio scan: %v", p.Movie.ID, err)
				return
			}
		}
	}

	if p.MovieFile == nil && len(p.MovieFiles) == 0 {
		logf("WEBHOOK", tagLog, "No movie file in Download payload, skipping audio scan.")
		return
	}
	if title != "" {
		logf("WEBHOOK", tagLog, "Queueing audio scan for %s...", title)
	}
	if p.MovieFile != nil {
		queueResolvedMoviePath(p.MovieFile.Path, p.MovieFile.RelativePath, folder)
	}
	for _, mf := range p.MovieFiles {
		queueResolvedMoviePath(mf.Path, mf.RelativePath, folder)
	}
}

// enqueueRenamedMovies resolves each renamed movie file and queues them for
// the audio scan.
func enqueueRenamedMovies(p WebhookPayload) {
	folder := ""
	title := ""
	if p.Movie != nil {
		folder, title = p.Movie.Dir(), p.Movie.Title
		if p.Movie.ID != 0 && config.RadarrURL != "" {
			if m, err := getMovieByID(p.Movie.ID); err == nil {
				folder = m.MoviePath()
			} else if folder == "" {
				logf("WEBHOOK", tagError, "Failed to fetch movie %d for audio scan: %v", p.Movie.ID, err)
				return
			}
		}
	}

	if len(p.RenamedMovieFiles) == 0 {
		logf("WEBHOOK", tagLog, "No renamed movie files in Rename payload, skipping audio scan.")
		return
	}
	if title != "" {
		logf("WEBHOOK", tagLog, "Queueing audio scan for %d renamed file(s) in %s...",
			len(p.RenamedMovieFiles), title)
	}
	for _, rf := range p.RenamedMovieFiles {
		queueResolvedMoviePath(rf.Path, rf.RelativePath, folder)
	}
}

// queueResolvedMoviePath queues a Radarr file for the audio scan, preferring
// Radarr's full path and falling back to the movie folder + relative path. The
// resolved path is translated onto local storage via the Radarr path mapping
// (direct mode uses it verbatim; otherwise unmapped paths pass through unchanged).
func queueResolvedMoviePath(path, relativePath, folder string) {
	p := path
	if p == "" && relativePath != "" && folder != "" {
		p = filepath.Join(folder, relativePath)
	}
	if p == "" {
		return
	}
	// Webhook imports are new/changed by definition, so they always scan.
	queueAudioScan(resolveRadarrPath(p), false, false)
}
