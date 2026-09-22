package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Settings is the user-editable configuration persisted to rectifierr.conf.
// Runtime concerns like the web port, media path and config directory come from
// the environment (PORT, MEDIA_PATH, CONFIG_PATH).
type Settings struct {
	SonarrURL         string `json:"sonarrUrl"`
	APIKey            string `json:"apiKey"`
	TargetProfile     string `json:"targetProfile"`
	CronSchedule      string `json:"cronSchedule"`
	AudioLanguages    string `json:"audioLanguages"`
	MaxLogFileMB      int    `json:"maxLogFileMb"`
	NextAiringDays    int    `json:"nextAiringDays"`
	LastAiredDays     int    `json:"lastAiredDays"`
	MediaPath         string `json:"mediaPath"`
	MediaPathEditable *bool  `json:"mediaPathEditable,omitempty"`
}

// defaultAudioLanguages is the fallback set (Japanese) used when the setting is
// blank.
const defaultAudioLanguages = "jpn, jap, ja, jp, japanese, jajp, ja_jp, 日本語, 日本"

func configFilePath() string {
	return filepath.Join(configDir, "rectifierr.conf")
}

// loadSettings reads rectifierr.conf (if present) and applies it.
func loadSettings() error {
	data, err := os.ReadFile(configFilePath())
	if err != nil {
		return err
	}
	var s Settings
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	applySettings(s)
	return nil
}

// applySettings swaps the running config and resolves the target profile.
// restartCron is called by the caller (main or the apply handler) so startup
// doesn't recreate the scheduler twice.
func applySettings(s Settings) {
	config = Config{
		SonarrURL:         s.SonarrURL,
		APIKey:            s.APIKey,
		TargetProfile:     strings.ToLower(strings.TrimSpace(s.TargetProfile)),
		TargetProfileId:   -1,
		CronSchedule:      s.CronSchedule,
		AudioLanguages:    cleanAudioLanguages(s.AudioLanguages),
		LogMaxMB:          s.MaxLogFileMB,
		NextAiringDays:    s.NextAiringDays,
		LastAiredDays:     s.LastAiredDays,
		MediaPath:         strings.TrimSpace(s.MediaPath),
		MediaPathEditable: mediaPathEditableDefault(s.MediaPathEditable),
	}
	if config.MediaPath == "" {
		// Fall back to the env seed (the Docker image sets MEDIA_PATH=/media) so
		// confs written before the media path lived in the config still work.
		config.MediaPath = envOr("MEDIA_PATH", "")
	}
	logFileMu.Lock()
	if s.MaxLogFileMB > 0 {
		logMaxBytes = int64(s.MaxLogFileMB) << 20
	} else {
		logMaxBytes = defaultLogMaxBytes
	}
	logFileMu.Unlock()
	resolveTargetProfile()
	resolveRootFolders()
	if config.MediaPath == "" {
		logf("SYSTEM", tagWarning, "Media path is not configured (set it in Settings, or mount your media and set MEDIA_PATH).")
	} else {
		logf("SYSTEM", tagLog, "Media path: %s (editable in UI: %v)", config.MediaPath, config.MediaPathEditable)
	}
	logf("SYSTEM", tagLog, "Settings applied. Sonarr: %s, profile: %q, schedule: %q, audio: %q, maxLog: %d MB, airing within %d days, standard after %d days",
		s.SonarrURL, s.TargetProfile, s.CronSchedule, config.AudioLanguages, config.LogMaxMB, config.NextAiringDays, config.LastAiredDays)
}

// mediaPathEditableDefault resolves the UI-visibility flag: the config value if
// set, otherwise the MEDIA_PATH_EDITABLE env seed (default true).
func mediaPathEditableDefault(v *bool) bool {
	if v != nil {
		return *v
	}
	return envOr("MEDIA_PATH_EDITABLE", "true") == "true"
}

// cleanAudioLanguages returns the comma-separated list, or the Japanese default
// when blank.
func cleanAudioLanguages(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return defaultAudioLanguages
	}
	return v
}

// defaultSettings returns a Settings struct with the shipped defaults. The
// media path and its UI-visibility flag are seeded from env (Dockerfile sets
// MEDIA_PATH=/media and MEDIA_PATH_EDITABLE=false) so the image's first boot
// gets the right values; standalone binaries default to editable and empty.
func defaultSettings() Settings {
	editable := mediaPathEditableDefault(nil)
	return Settings{
		MediaPath:         envOr("MEDIA_PATH", ""),
		MediaPathEditable: &editable,
		CronSchedule:      "0 6 * * *",
		AudioLanguages:    defaultAudioLanguages,
		MaxLogFileMB:      5,
		NextAiringDays:    7,
		LastAiredDays:     30,
	}
}

// normalizeSettings fills sensible defaults for blank fields.
func normalizeSettings(s *Settings) {
	if s.CronSchedule == "" {
		s.CronSchedule = "0 6 * * *"
	}
	s.AudioLanguages = cleanAudioLanguages(s.AudioLanguages)
	if s.MaxLogFileMB <= 0 {
		s.MaxLogFileMB = 5
	}
	if s.NextAiringDays <= 0 {
		s.NextAiringDays = 7
	}
	if s.LastAiredDays <= 0 {
		s.LastAiredDays = 30
	}
}

// writeSettings persists a Settings struct to rectifierr.conf as JSON.
func writeSettings(s Settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return err
	}
	return os.WriteFile(configFilePath(), data, 0644)
}

func currentSettings() Settings {
	editable := config.MediaPathEditable
	return Settings{
		SonarrURL:         config.SonarrURL,
		APIKey:            config.APIKey,
		TargetProfile:     config.TargetProfile,
		CronSchedule:      config.CronSchedule,
		AudioLanguages:    config.AudioLanguages,
		MaxLogFileMB:      config.LogMaxMB,
		NextAiringDays:    config.NextAiringDays,
		LastAiredDays:     config.LastAiredDays,
		MediaPath:         config.MediaPath,
		MediaPathEditable: &editable,
	}
}

// resolveRootFolders caches Sonarr's root folder paths for path mapping.
// Failures are logged but don't stop the app (resolveLocalPath falls back to
// swapping only the top-level directory).
func resolveRootFolders() {
	roots, err := getRootFolders()
	if err != nil {
		logf("SYSTEM", tagWarning, "Could not fetch Sonarr root folders for path mapping: %v", err)
		config.RootFolders = nil
		return
	}
	config.RootFolders = roots
	logf("SYSTEM", tagLog, "Sonarr root folders: %v", roots)
}

// resolveTargetProfile looks up the configured quality-profile name (case
// insensitive) and stores its ID. A missing profile is logged but does not stop
// the app; all series are processed in that case.
func resolveTargetProfile() {
	config.TargetProfileId = -1
	if config.TargetProfile == "" {
		return
	}
	profiles, err := getQualityProfiles()
	if err != nil {
		logf("SYSTEM", tagError, "Could not fetch quality profiles to resolve %q: %v", config.TargetProfile, err)
		return
	}
	for _, p := range profiles {
		if strings.ToLower(p.Name) == config.TargetProfile {
			config.TargetProfileId = p.ID
			logf("SYSTEM", tagLog, "Profile '%s' found with ID %d.", p.Name, p.ID)
			return
		}
	}
	logf("SYSTEM", tagError, "Provided profile '%s' does not exist; processing all series.", config.TargetProfile)
}

// settingsHandler serves GET (current settings) and POST (save settings to disk).
func settingsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(currentSettings())
	case http.MethodPost:
		var s Settings
		if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
		normalizeSettings(&s)
		if err := writeSettings(s); err != nil {
			logf("SYSTEM", tagError, "settings write: %v", err)
			http.Error(w, "Internal error", http.StatusInternalServerError)
			return
		}
		applySettings(s)
		restartCron()
		logf("SYSTEM", tagLog, "Settings saved and applied from %s.", configFilePath())
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "saved"})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// applySettingsHandler loads the settings file and applies it (the "Load" button).
func applySettingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := loadSettings(); err != nil {
		logf("SYSTEM", tagError, "Failed to load settings: %v", err)
		http.Error(w, "Failed to load settings", http.StatusBadRequest)
		return
	}
	restartCron()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "applied"})
}
