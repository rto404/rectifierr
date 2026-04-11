package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

type Config struct {
	SonarrURL       string
	APIKey          string
	TargetProfile   string
	TargetProfileId int
	CronSchedule    string
}

type QualityProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Series struct {
	ID               int     `json:"id"`
	Title            string  `json:"title"`
	QualityProfileId int     `json:"qualityProfileId"`
	SeriesType       string  `json:"seriesType"`
	NextAiring       *string `json:"nextAiring"`
	LastAired        *string `json:"lastAired"`
}

type SeriesType string

const (
	Anime    SeriesType = "anime"
	Standard SeriesType = "standard"
)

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

func getQualityProfiles(config Config) ([]QualityProfile, error) {
	data, err := doRequest("GET", config.SonarrURL+"/api/v3/qualityprofile", config.APIKey, nil)
	if err != nil {
		return nil, err
	}

	var profiles []QualityProfile
	return profiles, json.Unmarshal(data, &profiles)
}

func getSeries(config Config) ([]Series, error) {
	data, err := doRequest("GET", config.SonarrURL+"/api/v3/series", config.APIKey, nil)
	if err != nil {
		return nil, err
	}

	var series []Series
	return series, json.Unmarshal(data, &series)
}

func getSeriesByID(id int, config Config) (Series, error) {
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

func updateSeriesType(id int, newType SeriesType, config Config) error {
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

func processSeries(s Series, config Config) {

	now := time.Now()
	inOneWeek := now.Add(7 * 24 * time.Hour)
	oneMonthAgo := now.Add(-30 * 24 * time.Hour)

	if s.NextAiring != nil {
		nextAiring, err := time.Parse(time.RFC3339, *s.NextAiring)
		if err != nil {
			fmt.Printf("[ERROR]  %s - failed to parse date: %v\n", s.Title, err)
			return
		}

		if nextAiring.After(now) && nextAiring.Before(inOneWeek) {
			if s.SeriesType == string(Anime) {
				fmt.Printf("[SKIP]   %s - series type already anime\n", s.Title)
				return
			}
			if err := updateSeriesType(s.ID, Anime, config); err != nil {
				fmt.Printf("[ERROR]  %s - %v\n", s.Title, err)
				return
			}
			fmt.Printf("[UPDATE] %s - set type to anime (next airing: %s)\n", s.Title, nextAiring.Format("02 Jan, 2006"))
			return
		}
	}
	if s.LastAired != nil {
		lastAired, err := time.Parse(time.RFC3339, *s.LastAired)
		if err != nil {
			fmt.Printf("[ERROR]  %s - failed to parse date: %v\n", s.Title, err)
			return
		}

		if lastAired.Before(oneMonthAgo) {
			if s.SeriesType == string(Standard) {
				fmt.Printf("[SKIP]   %s - series type already standard\n", s.Title)
				return
			}
			if err := updateSeriesType(s.ID, Standard, config); err != nil {
				fmt.Printf("[ERROR]  %s - %v\n", s.Title, err)
				return
			}
			fmt.Printf("[UPDATE] %s - set type to standard (no next airing)\n", s.Title)
		} else {
			if s.SeriesType == string(Anime) {
				fmt.Printf("[SKIP]   %s - series type already anime\n", s.Title)
				return
			}
			if err := updateSeriesType(s.ID, Anime, config); err != nil {
				fmt.Printf("[ERROR]  %s - %v\n", s.Title, err)
				return
			}
			fmt.Printf("[UPDATE] %s - set type to anime (recently ended)\n", s.Title)
			return
		}
	}
}

func executeJob(config Config) {
	series, err := getSeries(config)
	if err != nil {
		fmt.Printf("Error fetching series: %v\n", err)
		return
	}

	fmt.Printf("Processing %d series...\n\n", len(series))

	for _, s := range series {
		processSeries(s, config)
	}
}

func main() {
	config := Config{
		SonarrURL:       os.Getenv("SONARR_URL"),
		APIKey:          os.Getenv("SONARR_API_KEY"),
		TargetProfile:   strings.ToLower(os.Getenv("TARGET_PROFILE")),
		TargetProfileId: -1,
		CronSchedule:    os.Getenv("EXECUTE_SCHEDULE"),
	}

	if config.SonarrURL == "" || config.APIKey == "" {
		fmt.Println("Missing SONARR_URL or SONARR_API_KEY")
		os.Exit(1)
	}

	if config.TargetProfile != "" {
		profiles, err := getQualityProfiles(config)
		if err != nil {
			fmt.Printf("Error fetching profiles: %v\n", err)
			return
		}

		for _, p := range profiles {
			if strings.ToLower(p.Name) == config.TargetProfile {
				fmt.Printf("Profile '%s' has ID: %d\n", p.Name, p.ID)
				config.TargetProfileId = p.ID
			}
		}
		if config.TargetProfile != "" && config.TargetProfileId == -1 {
			fmt.Println("Profile not found")
			os.Exit(1)
		}
	}

	series, err := getSeries(config)
	if err != nil {
		fmt.Printf("Error fetching series: %v\n", err)
		return
	}
	for _, s := range series {
		var lastAired time.Time
		if s.LastAired != nil {
			t, err := time.Parse(time.RFC3339, *s.LastAired)
			if err != nil {
				panic(err)
			}
			lastAired = t
		}

		var timeSince time.Duration = time.Since(lastAired)

		fmt.Println(s.ID, s.Title, lastAired, timeSince)
	}

	s, err := getSeriesByID(172, config)
	if err != nil {
		fmt.Printf("Something went wrong fetching single series: %v\n", err)
		return
	}

	processSeries(s, config)
	if config.CronSchedule == "" {
		fmt.Println("Missing EXECUTE_SCHEDULE")
		os.Exit(1)
	}

	c := cron.New()
	c.AddFunc(config.CronSchedule, func() { // every hour
		println("this is jsut temp, ignore for now")
	})
	c.Start()

	select {}
}
