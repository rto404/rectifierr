package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Settings is the user-editable configuration persisted to rectifierr.conf.
// Runtime concerns like the web port, media path and config directory come from
// the environment (PORT, MEDIA_PATH, CONFIG_PATH).
//
// PathMappings is the explicit Sonarr-root -> local-dir table. When empty the
// legacy single MediaPath mode applies (kept so old confs work untouched).
// RadarrPathMappings is the equivalent table for Radarr roots (MKV scans only;
// Radarr has no series-type scan). SonarrRoots/RadarrRoots are read-only API
// surface (populated on GET, ignored on POST) so the UI can suggest mapping
// rows from what Sonarr/Radarr actually report.
type Settings struct {
	SonarrURL          string        `json:"sonarrUrl"`
	APIKey             string        `json:"apiKey"`
	TargetProfile      string        `json:"targetProfile"`
	CronSchedule       string        `json:"cronSchedule"`
	AudioLanguages     string        `json:"audioLanguages"`
	MaxLogFileMB       int           `json:"maxLogFileMb"`
	NextAiringDays     int           `json:"nextAiringDays"`
	LastAiredDays      int           `json:"lastAiredDays"`
	MediaPath          string        `json:"mediaPath"`
	MediaPathEditable  *bool         `json:"mediaPathEditable,omitempty"`
	PathMappings       []PathMapping `json:"pathMappings,omitempty"`
	SonarrRoots        []string      `json:"sonarrRoots,omitempty"`
	RadarrURL          string        `json:"radarrUrl,omitempty"`
	RadarrAPIKey       string        `json:"radarrApiKey,omitempty"`
	RadarrPathMappings []PathMapping `json:"radarrPathMappings,omitempty"`
	RadarrRoots        []string      `json:"radarrRoots,omitempty"`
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
		PathMappings:      cleanPathMappings(s.PathMappings),
		RadarrURL:         strings.TrimSpace(s.RadarrURL),
		RadarrAPIKey:      strings.TrimSpace(s.RadarrAPIKey),
		RadarrPathMapping: cleanPathMappings(s.RadarrPathMappings),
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
	validatePathMappings()
	if len(config.PathMappings) > 0 {
		for _, m := range config.PathMappings {
			logf("SYSTEM", tagLog, "Path mapping: Sonarr %s -> local %s", m.Sonarr, m.Local)
		}
	} else if config.MediaPath == "" {
		logf("SYSTEM", tagWarning, "Media path is not configured (add path mappings in Settings, or mount your media and set MEDIA_PATH).")
	} else {
		logf("SYSTEM", tagLog, "Media path: %s (editable in UI: %v) — no explicit mappings, using legacy single-folder mode", config.MediaPath, config.MediaPathEditable)
	}
	if len(config.RadarrPathMapping) > 0 {
		for _, m := range config.RadarrPathMapping {
			logf("SYSTEM", tagLog, "Path mapping: Radarr %s -> local %s", m.Sonarr, m.Local)
		}
	}
	radarrDesc := config.RadarrURL
	if radarrDesc == "" {
		radarrDesc = "(not configured)"
	}
	logf("SYSTEM", tagLog, "Settings applied. Sonarr: %s, Radarr: %s, profile: %q, schedule: %q, audio: %q, maxLog: %d MB, airing within %d days, standard after %d days",
		s.SonarrURL, radarrDesc, s.TargetProfile, s.CronSchedule, config.AudioLanguages, config.LogMaxMB, config.NextAiringDays, config.LastAiredDays)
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
	s.PathMappings = cleanPathMappings(s.PathMappings)
	s.RadarrPathMappings = cleanPathMappings(s.RadarrPathMappings)
	// SonarrRoots/RadarrRoots are GET-only UI sugar; never persist them.
	s.SonarrRoots = nil
	s.RadarrRoots = nil
}

// cleanPathMappings trims whitespace, drops rows with either side blank, and
// dedupes on the Sonarr side (last row wins) so the stored table stays valid.
func cleanPathMappings(in []PathMapping) []PathMapping {
	out := make([]PathMapping, 0, len(in))
	seen := map[string]int{}
	for _, m := range in {
		sonarr := strings.TrimSpace(m.Sonarr)
		local := strings.TrimSpace(m.Local)
		if sonarr == "" || local == "" {
			continue
		}
		if idx, dup := seen[filepath.Clean(sonarr)]; dup {
			out[idx] = PathMapping{Sonarr: sonarr, Local: local}
			continue
		}
		seen[filepath.Clean(sonarr)] = len(out)
		out = append(out, PathMapping{Sonarr: sonarr, Local: local})
	}
	return out
}

// validatePathMappings warns about mappings that look wrong: a local dir that
// does not exist on disk (the mount problem behind "stat ... no such file or
// directory"), or a Sonarr/Radarr side Sonarr/Radarr does not report (typo / stale root).
// Validation is log-only; scans still run so one bad row can't block the rest.
func validatePathMappings() {
	validateMappingTable("Sonarr", config.PathMappings, config.RootFolders)
	validateMappingTable("Radarr", config.RadarrPathMapping, config.RadarrRootFolders)
}

// validateMappingTable checks one mapping table against its known roots.
func validateMappingTable(name string, mappings []PathMapping, roots []string) {
	if len(mappings) == 0 {
		return
	}
	known := map[string]bool{}
	for _, r := range roots {
		known[filepath.Clean(r)] = true
	}
	for _, m := range mappings {
		if len(roots) > 0 && !known[filepath.Clean(m.Sonarr)] {
			logf("SYSTEM", tagWarning, "Path mapping %s %q does not match any %s root folder %v (typo or stale root?).", name, m.Sonarr, name, roots)
		}
		if _, err := os.Stat(m.Local); err != nil {
			if os.IsNotExist(err) {
				logf("SYSTEM", tagWarning, "Path mapping local dir %q (for %s %q) does not exist (check container mounts).", m.Local, name, m.Sonarr)
			} else {
				logf("SYSTEM", tagWarning, "Path mapping local dir %q (for %s %q) is not accessible: %v", m.Local, name, m.Sonarr, err)
			}
		}
	}
}

// writeSettings persists a Settings struct to rectifierr.conf as JSON.
func writeSettings(s Settings) error {
	// SonarrRoots/RadarrRoots are live API data, not configuration.
	s.SonarrRoots = nil
	s.RadarrRoots = nil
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
	roots := append([]string(nil), config.RootFolders...)
	radarrRoots := append([]string(nil), config.RadarrRootFolders...)
	return Settings{
		SonarrURL:          config.SonarrURL,
		APIKey:             config.APIKey,
		TargetProfile:      config.TargetProfile,
		CronSchedule:       config.CronSchedule,
		AudioLanguages:     config.AudioLanguages,
		MaxLogFileMB:       config.LogMaxMB,
		NextAiringDays:     config.NextAiringDays,
		LastAiredDays:      config.LastAiredDays,
		MediaPath:          config.MediaPath,
		MediaPathEditable:  &editable,
		PathMappings:       append([]PathMapping(nil), config.PathMappings...),
		SonarrRoots:        roots,
		RadarrURL:          config.RadarrURL,
		RadarrAPIKey:       config.RadarrAPIKey,
		RadarrPathMappings: append([]PathMapping(nil), config.RadarrPathMapping...),
		RadarrRoots:        radarrRoots,
	}
}

// resolveRootFolders caches Sonarr's and Radarr's root folder paths for path mapping.
// Failures are logged but don't stop the app (resolveLocalPath falls back to
// swapping only the top-level directory).
func resolveRootFolders() {
	if config.SonarrURL == "" {
		config.RootFolders = nil
	} else if roots, err := getRootFolders(); err != nil {
		logf("SYSTEM", tagWarning, "Could not fetch Sonarr root folders for path mapping: %v", err)
		config.RootFolders = nil
	} else {
		config.RootFolders = roots
		logf("SYSTEM", tagLog, "Sonarr root folders: %v", roots)
	}
	if config.RadarrURL == "" {
		config.RadarrRootFolders = nil
		return
	}
	if roots, err := getRadarrRootFolders(); err != nil {
		logf("SYSTEM", tagWarning, "Could not fetch Radarr root folders for path mapping: %v", err)
		config.RadarrRootFolders = nil
		return
	} else {
		config.RadarrRootFolders = roots
		logf("SYSTEM", tagLog, "Radarr root folders: %v", roots)
	}
}

// resolveTargetProfile looks up the configured quality-profile name (case
// insensitive) and stores its ID. A missing profile is logged but does not stop
// the app; all series are processed in that case.
func resolveTargetProfile() {
	config.TargetProfileId = -1
	if config.TargetProfile == "" {
		return
	}
	if config.SonarrURL == "" {
		logf("SYSTEM", tagWarning, "Target profile %q is set but Sonarr is not configured; processing all series.", config.TargetProfile)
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

// sonarrRootsHandler live-fetches Sonarr's root folders for the mappings UI so
// rows can be auto-built from what Sonarr actually reports instead of hand-typed.
//
// Optional ?url= and ?key= query params let the UI fetch with the credentials
// currently typed in the form (not yet saved); otherwise the saved config is
// used. A successful fetch with the saved credentials also refreshes the
// in-memory cache used by resolveLocalPath.
func sonarrRootsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := strings.TrimSpace(r.URL.Query().Get("url"))
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	override := base != "" || key != ""
	if base == "" {
		base = config.SonarrURL
	}
	if key == "" {
		key = config.APIKey
	}
	if base == "" {
		http.Error(w, "Sonarr URL not configured", http.StatusBadRequest)
		return
	}
	data, err := doRequest("GET", strings.TrimRight(base, "/")+"/api/v3/rootfolder", key, nil)
	if err != nil {
		msg := "Could not reach Sonarr: " + err.Error()
		if isConnectivityError(err) {
			msg += " (the URL must resolve inside the rectifiarr container, not just your browser — use the Sonarr container/service name on a shared Docker network, or map host.docker.internal via extra_hosts)"
		}
		http.Error(w, msg, http.StatusBadGateway)
		return
	}
	var raw []rootFolder
	if err := json.Unmarshal(data, &raw); err != nil {
		http.Error(w, "Could not parse Sonarr response", http.StatusBadGateway)
		return
	}
	roots := make([]string, 0, len(raw))
	for _, rf := range raw {
		if p := strings.TrimSpace(rf.Path); p != "" {
			roots = append(roots, p)
		}
	}
	if !override {
		config.RootFolders = append([]string(nil), roots...)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"roots": roots})
}

// radarrRootsHandler live-fetches Radarr's root folders for the mappings UI so
// rows can be auto-built from what Radarr actually reports instead of hand-typed.
//
// Optional ?url= and ?key= query params let the UI fetch with the credentials
// currently typed in the form (not yet saved); otherwise the saved config is
// used. A successful fetch with the saved credentials also refreshes the
// in-memory cache used by resolveLocalPath.
func radarrRootsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := strings.TrimSpace(r.URL.Query().Get("url"))
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	override := base != "" || key != ""
	if base == "" {
		base = config.RadarrURL
	}
	if key == "" {
		key = config.RadarrAPIKey
	}
	if base == "" {
		http.Error(w, "Radarr URL not configured", http.StatusBadRequest)
		return
	}
	data, err := doRequest("GET", strings.TrimRight(base, "/")+"/api/v3/rootfolder", key, nil)
	if err != nil {
		msg := "Could not reach Radarr: " + err.Error()
		if isConnectivityError(err) {
			msg += " (the URL must resolve inside the rectifiarr container, not just your browser — use the Radarr container/service name on a shared Docker network, or map host.docker.internal via extra_hosts)"
		}
		http.Error(w, msg, http.StatusBadGateway)
		return
	}
	var raw []rootFolder
	if err := json.Unmarshal(data, &raw); err != nil {
		http.Error(w, "Could not parse Radarr response", http.StatusBadGateway)
		return
	}
	roots := make([]string, 0, len(raw))
	for _, rf := range raw {
		if p := strings.TrimSpace(rf.Path); p != "" {
			roots = append(roots, p)
		}
	}
	if !override {
		config.RadarrRootFolders = append([]string(nil), roots...)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"roots": roots})
}

// isConnectivityError reports whether err looks like a DNS/dial failure (wrong
// hostname, container DNS, Sonarr down) as opposed to an HTTP-level error.
func isConnectivityError(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, s := range []string{
		"no such host", "dial tcp", "connection refused", "i/o timeout",
		"network is unreachable", "temporary failure", "no route to host",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// localDirsHandler lists subdirectories of a local path so the mappings UI can
// offer the local side as a selectable suggestion list instead of a blind text
// field. ?path= defaults to the configured media path (else /media).
// Missing dirs return exists:false with 200 so the UI can hint accordingly;
// other failures are 500s.
func localDirsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := strings.TrimSpace(r.URL.Query().Get("path"))
	if base == "" {
		base = config.MediaPath
	}
	if base == "" {
		base = "/media"
	}
	if !filepath.IsAbs(base) {
		http.Error(w, "Path must be absolute", http.StatusBadRequest)
		return
	}
	clean := filepath.Clean(base)
	entries, err := os.ReadDir(clean)
	if err != nil {
		if os.IsNotExist(err) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"path": clean, "exists": false, "dirs": []string{}})
			return
		}
		http.Error(w, "Could not list directory: "+err.Error(), http.StatusInternalServerError)
		return
	}
	dirs := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(clean, e.Name()))
		}
		if len(dirs) >= 200 {
			break
		}
	}
	sort.Strings(dirs)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"path": clean, "exists": true, "dirs": dirs})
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
