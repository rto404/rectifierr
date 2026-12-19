package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Movie is a Radarr movie (MKV scans only; Radarr has no series-type scan).
// Radarr reports the movie folder as `folderPath` (older docs say `path`), so
// both are accepted.
type Movie struct {
	ID         int    `json:"id"`
	Title      string `json:"title"`
	Path       string `json:"path"`
	FolderPath string `json:"folderPath"`
}

// MoviePath returns the movie's folder on Radarr's side.
func (m Movie) MoviePath() string {
	if strings.TrimSpace(m.FolderPath) != "" {
		return m.FolderPath
	}
	return m.Path
}

func getMovies() ([]Movie, error) {
	if strings.TrimSpace(config.RadarrURL) == "" {
		return nil, fmt.Errorf("Radarr URL not configured")
	}
	data, err := doRequest("GET", strings.TrimRight(config.RadarrURL, "/")+"/api/v3/movie", config.RadarrAPIKey, nil)
	if err != nil {
		return nil, err
	}

	var movies []Movie
	return movies, json.Unmarshal(data, &movies)
}

func getMovieByID(id int) (Movie, error) {
	data, err := doRequest("GET", fmt.Sprintf("%s/api/v3/movie/%d", strings.TrimRight(config.RadarrURL, "/"), id), config.RadarrAPIKey, nil)
	if err != nil {
		return Movie{}, fmt.Errorf("failed to fetch movie %d: %w", id, err)
	}

	var movie Movie
	if err := json.Unmarshal(data, &movie); err != nil {
		return Movie{}, fmt.Errorf("failed to unmarshal movie %d: %w", id, err)
	}

	return movie, nil
}

// getRadarrRootFolders returns Radarr's configured root folder paths
// (absolute), used to map Radarr-reported paths onto local storage.
func getRadarrRootFolders() ([]string, error) {
	if strings.TrimSpace(config.RadarrURL) == "" {
		return nil, fmt.Errorf("Radarr URL not configured")
	}
	data, err := doRequest("GET", strings.TrimRight(config.RadarrURL, "/")+"/api/v3/rootfolder", config.RadarrAPIKey, nil)
	if err != nil {
		return nil, err
	}
	var roots []rootFolder
	if err := json.Unmarshal(data, &roots); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		if r.Path != "" {
			out = append(out, r.Path)
		}
	}
	return out, nil
}
