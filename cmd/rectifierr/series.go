package main

import (
	"sync"
	"time"
)

type SeriesType string

const (
	Anime    SeriesType = "anime"
	Standard SeriesType = "standard"
)

var (
	jobMu      sync.Mutex
	jobRunning bool
)

// runJob executes the series scan once, refusing to overlap with itself.
func runJob() {
	jobMu.Lock()
	if jobRunning {
		jobMu.Unlock()
		logf("SYSTEM", tagLog, "Scan already running, skipping.")
		return
	}
	jobRunning = true
	jobMu.Unlock()

	defer func() {
		jobMu.Lock()
		jobRunning = false
		jobMu.Unlock()
	}()

	executeJob()
}

// executeJob fetches all series and applies the anime/standard logic per series
// whose quality profile matches TARGET_PROFILE (all series when unset).
// Radarr has no equivalent scan; movie audio is covered by the MKV scans.
func executeJob() {
	if config.SonarrURL == "" {
		logf("SERIES", tagLog, "Sonarr is not configured; series scan skipped.")
		return
	}
	series, err := getSeries()
	if err != nil {
		logf("SERIES", tagError, "Could not fetch series: %v", err)
		return
	}

	logf("SERIES", tagLog, "Processing %d series...", len(series))

	for _, s := range series {
		if s.QualityProfileId == config.TargetProfileId || config.TargetProfileId == -1 {
			processSeries(s)
		}
	}
	logf("SERIES", tagLog, "Finished processing %d series...", len(series))
}

// processSeries toggles a series' type using the configured windows: if the
// next airing is within config.NextAiringDays it is kept on `anime`; if it last
// aired over config.LastAiredDays ago it is set to `standard`; otherwise it is
// set to `anime` (recently ended / soon to return).
func processSeries(s Series) {
	now := time.Now()
	inAirSoon := now.Add(time.Duration(config.NextAiringDays) * 24 * time.Hour)
	cutoff := now.Add(-time.Duration(config.LastAiredDays) * 24 * time.Hour)

	if s.NextAiring != nil {
		nextAiring, err := time.Parse(time.RFC3339, *s.NextAiring)
		if err != nil {
			logf("SERIES", tagError, "%s - failed to parse date: %v", s.Title, err)
			return
		}

		if nextAiring.After(now) && nextAiring.Before(inAirSoon) {
			if s.SeriesType == string(Anime) {
				logf("SERIES", tagSkip, "%s - series type already anime", s.Title)
				return
			}
			if err := updateSeriesType(s.ID, Anime); err != nil {
				logf("SERIES", tagError, "%s - %v", s.Title, err)
				return
			}
			logf("SERIES", tagUpdate, "%s - set type to anime (next airing: %s)", s.Title, nextAiring.Format("02 Jan, 2006"))
			return
		}
	}
	if s.LastAired != nil {
		lastAired, err := time.Parse(time.RFC3339, *s.LastAired)
		if err != nil {
			logf("SERIES", tagError, "%s - failed to parse date: %v", s.Title, err)
			return
		}

		if lastAired.Before(cutoff) {
			if s.SeriesType == string(Standard) {
				logf("SERIES", tagSkip, "%s - series type already standard", s.Title)
				return
			}
			if err := updateSeriesType(s.ID, Standard); err != nil {
				logf("SERIES", tagError, "%s - %v", s.Title, err)
				return
			}
			logf("SERIES", tagUpdate, "%s - set type to standard (no next airing)", s.Title)
		} else {
			if s.SeriesType == string(Anime) {
				logf("SERIES", tagSkip, "%s - series type already anime", s.Title)
				return
			}
			if err := updateSeriesType(s.ID, Anime); err != nil {
				logf("SERIES", tagError, "%s - %v", s.Title, err)
				return
			}
			logf("SERIES", tagUpdate, "%s - set type to anime (recently ended)", s.Title)
			return
		}
	}
}
