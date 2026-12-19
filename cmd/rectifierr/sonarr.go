package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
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

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("Failed to read response: %w", err)
	}
	// A 200 with an HTML body means we reached *something* that isn't the
	// *arr API (wrong port/app, reverse-proxy login page, url base, Plex's
	// XML, …). Say so plainly instead of leaking a JSON syntax error.
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '<' {
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "unknown content type"
		}
		return nil, fmt.Errorf("Unexpected HTML response from %s %s (HTTP %d, %s) — not the *arr API; check the URL (wrong port or app? reverse-proxy login page? url base?)",
			method, url, resp.StatusCode, ct)
	}

	return data, nil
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

// webhookInfo is one Webhook-type notification configured in Sonarr/Radarr:
// its target URL, whether that URL points at this app, and which event
// toggles are on (raw `on*` keys, e.g. onDownload/onRename/onSeriesAdd).
type webhookInfo struct {
	Name   string   `json:"name"`
	URL    string   `json:"url"`
	Ours   bool     `json:"ours"`
	Events []string `json:"events"`
}

// getWebhookNotifications lists the Webhook implementations in a service's
// notification settings (Sonarr and Radarr share the /api/v3/notification
// shape: `implementation` names the type, `fields` holds the URL, top-level
// `on*` booleans are the event toggles). Decoding is generic so version
// differences in toggle names can't break it.
func getWebhookNotifications(base, key string) ([]webhookInfo, error) {
	data, err := doRequest("GET", strings.TrimRight(base, "/")+"/api/v3/notification", key, nil)
	if err != nil {
		return nil, err
	}
	var raw []map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]webhookInfo, 0, len(raw))
	for _, m := range raw {
		impl, _ := m["implementation"].(string)
		if !strings.EqualFold(impl, "Webhook") {
			if in, _ := m["implementationName"].(string); !strings.EqualFold(in, "Webhook") {
				continue
			}
		}
		name, _ := m["name"].(string)
		url := ""
		if fields, ok := m["fields"].([]any); ok {
			for _, f := range fields {
				fm, ok := f.(map[string]any)
				if !ok {
					continue
				}
				if n, _ := fm["name"].(string); strings.EqualFold(n, "url") {
					url, _ = fm["value"].(string)
					break
				}
			}
		}
		var events []string
		for k, v := range m {
			if on, ok := v.(bool); ok && on && len(k) > 2 && k[0] == 'o' && k[1] == 'n' {
				events = append(events, k)
			}
		}
		sort.Strings(events)
		out = append(out, webhookInfo{
			Name:   name,
			URL:    strings.TrimSpace(url),
			Ours:   webhookURLIsOurs(url),
			Events: events,
		})
	}
	return out, nil
}

// webhookURLIsOurs reports whether a configured webhook URL targets this app:
// the path (ignoring query/fragment and trailing slashes) ends in /webhook.
// The host can't be matched — Sonarr sees this app under a different address
// (container name, LAN IP, …) than the browser does.
func webhookURLIsOurs(u string) bool {
	u = strings.TrimSpace(u)
	if u == "" {
		return false
	}
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	u = strings.TrimRight(u, "/")
	return strings.HasSuffix(strings.ToLower(u), "/webhook")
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
