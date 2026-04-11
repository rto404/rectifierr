package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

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
	ID               int     `json:"id"`
	Name             string  `json:"name"`
	QualityProfileId int     `json:"qualityProfileId"`
	SeriesType       string  `json:"seriesType"`
	NextAiring       *string `json:"nextAiring"`
	LastAired        *string `json:"lastAired"`
}

type Series struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

func doRequest(method string, config Config, payload any) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("Failed to marshal payload: %w", err)
		}
		body = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, config.SonarrURL, body)
	if err != nil {
		return nil, fmt.Errorf("Failed to create request: %w", err)
	}

	req.Header.Set("X-Api-key", config.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Request failed: %w", err)
	}

	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 300 {
		return nil, fmt.Errorf("Unexpected status code: %w", err)
	}

	return io.ReadAll(resp.Body)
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
		req, err := http.NewRequest("GET", config.SonarrURL+"/api/v3/qualityprofile", nil)
		if err != nil {
			panic(err)
		}

		req.Header.Set("X-Api-Key", config.APIKey)

		client := &http.Client{}
		resp, err := client.Do(req)
		if err != nil {
			panic(err)
		}
		defer resp.Body.Close()

		var profiles []QualityProfile
		if err := json.NewDecoder(resp.Body).Decode(&profiles); err != nil {
			panic(err)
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

	c := cron.New()
	c.AddFunc(config.CronSchedule, func() { // every hour
		println("this shit is kinda working")
	})
	c.Start()

	select {}
}
