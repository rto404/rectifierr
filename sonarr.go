package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

type QualityProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// doRequest performs an authed request against the Sonarr API.
func doRequest(method string, url string, apikey string, payload any) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("Failed to marshal payload: %w", err)
		}
		body = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, fmt.Errorf("Failed to create request: %w", err)
	}

	req.Header.Set("X-Api-key", apikey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Request failed: %w", err)
	}

	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Unexpected status code: %d", resp.StatusCode)
	}

	return io.ReadAll(resp.Body)
}

func getQualityProfiles() ([]QualityProfile, error) {
	data, err := doRequest("GET", config.SonarrURL+"/api/v3/qualityprofile", config.APIKey, nil)
	if err != nil {
		return nil, err
	}

	var profiles []QualityProfile
	return profiles, json.Unmarshal(data, &profiles)
}

func getSeries() ([]Series, error) {
	data, err := doRequest("GET", config.SonarrURL+"/api/v3/series", config.APIKey, nil)
	if err != nil {
		return nil, err
	}

	var series []Series
	return series, json.Unmarshal(data, &series)
}

func getSeriesByID(id int) (Series, error) {
	data, err := doRequest("GET", fmt.Sprintf("%s/api/v3/series/%d", config.SonarrURL, id), config.APIKey, nil)
	if err != nil {
		return Series{}, fmt.Errorf("failed to fetch series %d: %w", id, err)
	}

	var series Series
	if err := json.Unmarshal(data, &series); err != nil {
		return Series{}, fmt.Errorf("failed to unmarshal series %d: %w", id, err)
	}

	return series, nil
}

type rootFolder struct {
	Path string `json:"path"`
}

// getRootFolders returns Sonarr's configured root folder paths (absolute), used
// to map Sonarr-reported paths onto the locally mounted media folder.
func getRootFolders() ([]string, error) {
	data, err := doRequest("GET", config.SonarrURL+"/api/v3/rootfolder", config.APIKey, nil)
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

// updateSeriesType flips a series' seriesType via a GET-then-PUT roundtrip of
// the full series object.
func updateSeriesType(id int, newType SeriesType) error {
	data, err := doRequest("GET", fmt.Sprintf("%s/api/v3/series/%d", config.SonarrURL, id), config.APIKey, nil)
	if err != nil {
		return fmt.Errorf("Fetch series %d: %w", id, err)
	}

	var full map[string]any
	if err := json.Unmarshal(data, &full); err != nil {
		return fmt.Errorf("Unmarshal series %d: %w", id, err)
	}

	full["seriesType"] = newType

	_, err = doRequest("PUT", fmt.Sprintf("%s/api/v3/series/%d", config.SonarrURL, id), config.APIKey, full)
	return err
}
