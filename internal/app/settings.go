package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Settings is the user-editable configuration persisted to rectifierr.conf.
// Runtime concerns like the web port and config directory come from
// the environment (PORT, CONFIG_PATH).
//
// PathMappings is the explicit Sonarr-root -> local-dir table and
// RadarrPathMappings is the equivalent table for Radarr roots (MKV scans
// only; Radarr has no series-type scan). SonarrRoots/RadarrRoots are
// read-only API surface (populated on GET, ignored on POST) so the UI can
// suggest mapping rows from what Sonarr/Radarr actually report.
// SonarrSameMachine/RadarrSameMachine skip the mapping tables: the reported
// paths are used verbatim (native single-machine setups, no Docker remap).
// MediaPath is a deprecated reader for the removed single-folder mode: it is
// never written back, only used to warn once that explicit mappings are
// needed now.
type Settings struct {
	SonarrURL          string        `json:"sonarrUrl"`
	APIKey             string        `json:"apiKey"`
	TargetProfile      string        `json:"targetProfile"`
	CronSchedule       string        `json:"cronSchedule"`
	Port               int           `json:"port,omitempty"`
	AudioLanguages     string        `json:"audioLanguages"`
	MaxLogFileMB       int           `json:"maxLogFileMb"`
	NextAiringDays     int           `json:"nextAiringDays"`
	LastAiredDays      int           `json:"lastAiredDays"`
	MediaPath          string        `json:"mediaPath,omitempty"`
	AllowShutdown      *bool         `json:"allowShutdown,omitempty"`
	PathMappings       []PathMapping `json:"pathMappings,omitempty"`
	SonarrRoots        []string      `json:"sonarrRoots,omitempty"`
	SonarrSameMachine  bool          `json:"sonarrSameMachine,omitempty"`
	RadarrURL          string        `json:"radarrUrl,omitempty"`
	RadarrAPIKey       string        `json:"radarrApiKey,omitempty"`
	RadarrPathMappings []PathMapping `json:"radarrPathMappings,omitempty"`
	RadarrRoots        []string      `json:"radarrRoots,omitempty"`
	RadarrSameMachine  bool          `json:"radarrSameMachine,omitempty"`
	MkvToolsDir        string        `json:"mkvToolsDir,omitempty"`
	HideMkvWarning     bool          `json:"hideMkvWarning,omitempty"`
	// GET-only tool status (computed, ignored on POST, never persisted).
	// Note: MkvToolsOk has no omitempty so a miss serializes as false —
	// the UI tests `=== false` to show the banner.
	MkvToolsOk      bool   `json:"mkvToolsOk"`
	MkvToolsError   string `json:"mkvToolsError,omitempty"`
	MkvMergePath    string `json:"mkvMergePath,omitempty"`
	MkvPropeditPath string `json:"mkvPropeditPath,omitempty"`
	// GET-only application version (computed, ignored on POST, never persisted).
	Version string `json:"version,omitempty"`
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
		SonarrURL:         cleanBaseURL(s.SonarrURL),
		APIKey:            strings.TrimSpace(s.APIKey),
		TargetProfile:     strings.ToLower(strings.TrimSpace(s.TargetProfile)),
		TargetProfileId:   -1,
		CronSchedule:      s.CronSchedule,
		AudioLanguages:    cleanAudioLanguages(s.AudioLanguages),
		LogMaxMB:          s.MaxLogFileMB,
		NextAiringDays:    s.NextAiringDays,
		LastAiredDays:     s.LastAiredDays,
		Port:              cleanPort(s.Port),
		AllowShutdown:     allowShutdownDefault(s.AllowShutdown),
		SonarrSameMachine: s.SonarrSameMachine,
		PathMappings:      cleanPathMappings(s.PathMappings),
		RadarrURL:         cleanBaseURL(s.RadarrURL),
		RadarrAPIKey:      strings.TrimSpace(s.RadarrAPIKey),
		RadarrSameMachine: s.RadarrSameMachine,
		RadarrPathMapping: cleanPathMappings(s.RadarrPathMappings),
		MkvToolsDir:       strings.TrimSpace(s.MkvToolsDir),
		HideMkvWarning:    s.HideMkvWarning,
	}
	if strings.TrimSpace(s.MediaPath) != "" {
		// One-time migration hint for confs from the single-folder era.
		logf("SYSTEM", tagWarning, "The single mediaPath setting (%q) was removed; ignoring it — add explicit path mappings in Settings.", strings.TrimSpace(s.MediaPath))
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
	if config.SonarrSameMachine {
		logf("SYSTEM", tagLog, "Sonarr paths used directly (same machine, no remapping).")
	} else if len(config.PathMappings) > 0 {
		for _, m := range config.PathMappings {
			logf("SYSTEM", tagLog, "Path mapping: Sonarr %s -> local %s", m.Sonarr, m.Local)
		}
	} else {
		logf("SYSTEM", tagWarning, "No Sonarr path mappings are configured (add them in Settings); Sonarr paths will be used unchanged.")
	}
	if config.RadarrSameMachine {
		logf("SYSTEM", tagLog, "Radarr paths used directly (same machine, no remapping).")
	} else if len(config.RadarrPathMapping) > 0 {
		for _, m := range config.RadarrPathMapping {
			logf("SYSTEM", tagLog, "Path mapping: Radarr %s -> local %s", m.Sonarr, m.Local)
		}
	} else if config.RadarrURL != "" {
		logf("SYSTEM", tagWarning, "No Radarr path mappings are configured (add them in Settings); Radarr paths will be used unchanged.")
	}
	suggestDirectMode()
	if err := resolveMkvTools(); err != nil {
		logf("SYSTEM", tagError, "%v; audio scans will fail.", err)
	} else {
		logf("SYSTEM", tagLog, "MKV tools: mkvmerge at %s, mkvpropedit at %s", config.MkvMergePath, config.MkvPropeditPath)
	}
	radarrDesc := config.RadarrURL
	if radarrDesc == "" {
		radarrDesc = "(not configured)"
	}
	logf("SYSTEM", tagLog, "Settings applied. Sonarr: %s, Radarr: %s, profile: %q, schedule: %q, audio: %q, maxLog: %d MB, airing within %d days, standard after %d days",
		s.SonarrURL, radarrDesc, s.TargetProfile, s.CronSchedule, config.AudioLanguages, config.LogMaxMB, config.NextAiringDays, config.LastAiredDays)
}

// allowShutdownDefault resolves the UI shutdown-button flag: the config value
// if set, otherwise the ALLOW_SHUTDOWN env seed (default true). The Docker
// image seeds false so containers don't offer a shutdown button; a missing
// key in older confs also falls back to the env (true standalone), so
// existing desktop setups keep the button.
func allowShutdownDefault(v *bool) bool {
	if v != nil {
		return *v
	}
	return envOr("ALLOW_SHUTDOWN", "true") == "true"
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

// defaultSettings returns a Settings struct with the shipped defaults.
func defaultSettings() Settings {
	allowShutdown := allowShutdownDefault(nil)
	return Settings{
		AllowShutdown:  &allowShutdown,
		CronSchedule:   "0 6 * * *",
		Port:           8080,
		AudioLanguages: defaultAudioLanguages,
		MaxLogFileMB:   5,
		NextAiringDays: 7,
		LastAiredDays:  30,
	}
}

// normalizeSettings fills sensible defaults for blank fields.
func normalizeSettings(s *Settings) {
	if s.CronSchedule == "" {
		s.CronSchedule = "0 6 * * *"
	}
	s.Port = cleanPort(s.Port)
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
	s.MkvToolsDir = strings.TrimSpace(s.MkvToolsDir)
	// Computed GET-only fields; never persist them.
	s.SonarrRoots = nil
	s.RadarrRoots = nil
	s.MkvToolsOk = false
	s.MkvToolsError = ""
	s.MkvMergePath = ""
	s.MkvPropeditPath = ""
	s.Version = ""
}

// cleanBaseURL trims whitespace and trailing slashes off a service URL so
// callers can append "/api/..." unconditionally ("host:8989/" + "/api/…"
// would double-slash; trailing spaces break DNS).
func cleanBaseURL(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}

// cleanPort clamps a configured web port into the valid TCP range, falling
// back to the default 8080 for anything out of range (0/blank from old confs
// included).
func cleanPort(p int) int {
	if p < 1 || p > 65535 {
		return 8080
	}
	return p
}

// resolveWebPort returns the port the server should bind: the PORT env
// override if set (container/ops escape hatch), else the persisted config
// value, else 8080. Changing it takes effect on the next start — the listener
// is bound before serving and isn't rebound live.
func resolveWebPort() string {
	if v := strings.TrimSpace(os.Getenv("PORT")); v != "" {
		return v
	}
	return strconv.Itoa(cleanPort(config.Port))
}

// cleanPath normalizes a mapping-side or reported path so entries compare
// equal regardless of which separator style was typed: backslashes become the
// host separator before Clean (lossless on Windows, which accepts both; on
// Linux it lets Windows-style Sonarr roots match consistently as strings).
func cleanPath(p string) string {
	return filepath.Clean(strings.ReplaceAll(strings.TrimSpace(p), "\\", string(filepath.Separator)))
}

// cleanPathMappings trims whitespace, drops rows with either side blank, and
// dedupes on the Sonarr side (last row wins) so the stored table stays valid.
// Comparison is separator-insensitive so `C:\Media` and `C:/Media` count as
// the same root; stored values keep the user's original style.
func cleanPathMappings(in []PathMapping) []PathMapping {
	out := make([]PathMapping, 0, len(in))
	seen := map[string]int{}
	for _, m := range in {
		sonarr := strings.TrimSpace(m.Sonarr)
		local := strings.TrimSpace(m.Local)
		if sonarr == "" || local == "" {
			continue
		}
		if idx, dup := seen[cleanPath(sonarr)]; dup {
			out[idx] = PathMapping{Sonarr: sonarr, Local: local}
			continue
		}
		seen[cleanPath(sonarr)] = len(out)
		out = append(out, PathMapping{Sonarr: sonarr, Local: local})
	}
	return out
}

// validatePathMappings warns about mappings that look wrong: a local dir that
// does not exist on disk (the mount problem behind "stat ... no such file or
// directory"), or a Sonarr/Radarr side Sonarr/Radarr does not report (typo / stale root).
// Validation is log-only; scans still run so one bad row can't block the rest.
// Services in direct (same-machine) mode are skipped: their tables are unused.
func validatePathMappings() {
	if !config.SonarrSameMachine {
		validateMappingTable("Sonarr", config.PathMappings, config.RootFolders)
	}
	if !config.RadarrSameMachine {
		validateMappingTable("Radarr", config.RadarrPathMapping, config.RadarrRootFolders)
	}
}

// suggestDirectMode logs a one-time hint when a mapped service's roots are all
// accessible on this machine's filesystem: the user is likely on a native
// single-machine setup and could switch that service to direct mode instead
// of maintaining mappings. Log-only; nothing flips by itself.
func suggestDirectMode() {
	if !config.SonarrSameMachine && len(config.RootFolders) > 0 && rootsAccessible(config.RootFolders) {
		logf("SYSTEM", tagLog, "Sonarr root folders are all accessible locally — consider enabling 'paths directly accessible' for Sonarr in Settings.")
	}
	if config.RadarrURL != "" && !config.RadarrSameMachine && len(config.RadarrRootFolders) > 0 && rootsAccessible(config.RadarrRootFolders) {
		logf("SYSTEM", tagLog, "Radarr root folders are all accessible locally — consider enabling 'paths directly accessible' for Radarr in Settings.")
	}
}

// rootsAccessible reports whether every root exists as a directory on this
// machine. A single stat failure (missing mount, remote-only path) is enough
// to say no — this only gates a UI suggestion, never scan behavior.
func rootsAccessible(roots []string) bool {
	for _, r := range roots {
		st, err := os.Stat(cleanPath(r))
		if err != nil || !st.IsDir() {
			return false
		}
	}
	return true
}

// validateMappingTable checks one mapping table against its known roots.
func validateMappingTable(name string, mappings []PathMapping, roots []string) {
	if len(mappings) == 0 {
		return
	}
	known := map[string]bool{}
	for _, r := range roots {
		known[cleanPath(r)] = true
	}
	for _, m := range mappings {
		if len(roots) > 0 && !known[cleanPath(m.Sonarr)] {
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
	// SonarrRoots/RadarrRoots are live API data and the Mkv* fields are
	// computed tool status, not configuration.
	s.SonarrRoots = nil
	s.RadarrRoots = nil
	s.MkvToolsOk = false
	s.MkvToolsError = ""
	s.MkvMergePath = ""
	s.MkvPropeditPath = ""
	s.Version = ""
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
	allowShutdown := config.AllowShutdown
	roots := append([]string(nil), config.RootFolders...)
	radarrRoots := append([]string(nil), config.RadarrRootFolders...)
	mkvErr := ""
	mkvOk := config.MkvMergePath != "" && config.MkvPropeditPath != ""
	if !mkvOk {
		// Recompute so the UI banner/buttons reflect tools installed or
		// removed since the last apply (cheap: a few stats + PATH lookup).
		if rerr := resolveMkvTools(); rerr != nil {
			mkvErr = rerr.Error()
		} else {
			mkvOk = true
		}
	}
	return Settings{
		SonarrURL:          config.SonarrURL,
		APIKey:             config.APIKey,
		TargetProfile:      config.TargetProfile,
		CronSchedule:       config.CronSchedule,
		Port:               config.Port,
		AudioLanguages:     config.AudioLanguages,
		MaxLogFileMB:       config.LogMaxMB,
		NextAiringDays:     config.NextAiringDays,
		LastAiredDays:      config.LastAiredDays,
		AllowShutdown:      &allowShutdown,
		PathMappings:       append([]PathMapping(nil), config.PathMappings...),
		SonarrRoots:        roots,
		SonarrSameMachine:  config.SonarrSameMachine,
		RadarrURL:          config.RadarrURL,
		RadarrAPIKey:       config.RadarrAPIKey,
		RadarrPathMappings: append([]PathMapping(nil), config.RadarrPathMapping...),
		RadarrRoots:        radarrRoots,
		RadarrSameMachine:  config.RadarrSameMachine,
		MkvToolsDir:        config.MkvToolsDir,
		HideMkvWarning:     config.HideMkvWarning,
		MkvToolsOk:         mkvOk,
		MkvToolsError:      mkvErr,
		MkvMergePath:       config.MkvMergePath,
		MkvPropeditPath:    config.MkvPropeditPath,
		Version:            Version,
	}
}

// resolveRootFolders caches Sonarr's and Radarr's root folder paths for the
// mappings UI and mapping validation. Failures are logged but don't stop the
// app (unmapped paths simply pass through unchanged).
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
		if strconv.Itoa(cleanPort(s.Port)) != webPort {
			logf("SYSTEM", tagWarning, "Web port changed to %d; restart the app to apply it (still listening on :%s).", cleanPort(s.Port), webPort)
		}
		logf("SYSTEM", tagLog, "Settings saved and applied from %s.", configFilePath())
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "saved"})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// arrCreds resolves the base URL + API key query override (typed but unsaved
// form values) against the saved config, reporting whether the request
// overrides anything.
func arrCreds(r *http.Request, savedBase, savedKey string) (base, key string, override bool) {
	base = strings.TrimSpace(r.URL.Query().Get("url"))
	key = strings.TrimSpace(r.URL.Query().Get("key"))
	override = base != "" || key != ""
	if base == "" {
		base = savedBase
	}
	if key == "" {
		key = savedKey
	}
	return base, key, override
}

// sonarrWebhooksHandler lists Sonarr's Webhook notifications (URL + event
// toggles, flagged when they point here) so the Settings UI can show whether
// Sonarr actually notifies this app. Accepts the same ?url=&key= override as
// the roots handler for pre-save checks.
func sonarrWebhooksHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base, key, _ := arrCreds(r, config.SonarrURL, config.APIKey)
	if base == "" {
		http.Error(w, "Sonarr URL not configured", http.StatusBadRequest)
		return
	}
	hooks, err := getWebhookNotifications(base, key)
	if err != nil {
		http.Error(w, "Could not reach Sonarr: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"webhooks": hooks})
}

// radarrWebhooksHandler lists Radarr's Webhook notifications, same contract
// as sonarrWebhooksHandler.
func radarrWebhooksHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base, key, _ := arrCreds(r, config.RadarrURL, config.RadarrAPIKey)
	if base == "" {
		http.Error(w, "Radarr URL not configured", http.StatusBadRequest)
		return
	}
	hooks, err := getWebhookNotifications(base, key)
	if err != nil {
		http.Error(w, "Could not reach Radarr: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"webhooks": hooks})
}

// sonarrRootsHandler live-fetches Sonarr's root folders for the mappings UI so
// rows can be auto-built from what Sonarr actually reports instead of hand-typed.
//
// Optional ?url= and ?key= query params let the UI fetch with the credentials
// currently typed in the form (not yet saved); otherwise the saved config is
// used. A successful fetch with the saved credentials also refreshes the
// in-memory cache used by the service-aware path resolvers.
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
			msg += " (the URL must resolve inside the rectifierr container, not just your browser — use the Sonarr container/service name on a shared Docker network, or map host.docker.internal via extra_hosts)"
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
// in-memory cache used by the service-aware path resolvers.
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
			msg += " (the URL must resolve inside the rectifierr container, not just your browser — use the Radarr container/service name on a shared Docker network, or map host.docker.internal via extra_hosts)"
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

// isAbsPath reports whether p is absolute on either supported OS family:
// the host's own absolute form, a Windows drive path (C:\ or C:/), or a UNC
// path (\\server\share). The latter two can only be listed when the server
// itself runs on Windows; elsewhere they resolve to exists:false.
func isAbsPath(p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	if len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
}

// defaultBrowseRoots are probed in order when ?path= is empty so the mappings
// UI has a starting suggestion list without any configured path. Order is
// OS-aware: Windows probes drive roots first so "/" (the current drive's
// root, e.g. "\") can't shadow "C:\" as the suggested base; elsewhere the
// container mounts come first. Only entries that exist on the server are used.
func defaultBrowseRoots() []string {
	if runtime.GOOS == "windows" {
		return []string{`C:\`, "C:/", "/", "/media", "/data"}
	}
	return []string{"/media", "/data", "/", `C:\`, "C:/"}
}

// listWindowsDrives returns the existing logical drives ("C:\", ...) on
// Windows by probing each letter. Empty elsewhere. Used so an empty ?path=
// offers drive roots instead of a single drive-relative "\" base.
func listWindowsDrives() []string {
	if runtime.GOOS != "windows" {
		return nil
	}
	var drives []string
	for c := 'A'; c <= 'Z'; c++ {
		d := string(c) + `:\`
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			drives = append(drives, d)
		}
	}
	return drives
}

// normalizeDrivePath turns a bare drive letter ("C:") into its root ("C:\").
// Without this the path fails the absolute check and can never be browsed.
func normalizeDrivePath(p string) string {
	if len(p) == 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' {
		return p + string(filepath.Separator)
	}
	return p
}

// localDirsHandler lists subdirectories of a local path so the mappings UI can
// offer the local side as a selectable suggestion list instead of a blind text
// field. ?path= empty probes defaultBrowseRoots for the first dir that exists
// on the server (on Windows: the existing logical drives). Missing dirs return
// exists:false with 200 so the UI can hint accordingly; other failures are 500s.
func localDirsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := strings.TrimSpace(r.URL.Query().Get("path"))
	if base == "" {
		if drives := listWindowsDrives(); len(drives) > 0 {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"path": drives[0], "exists": true, "dirs": drives})
			return
		}
		for _, c := range defaultBrowseRoots() {
			if st, err := os.Stat(cleanPath(c)); err == nil && st.IsDir() {
				base = c
				break
			}
		}
		if base == "" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"path": "", "exists": false, "dirs": []string{}})
			return
		}
	}
	base = normalizeDrivePath(base)
	if !isAbsPath(base) {
		http.Error(w, "Path must be absolute", http.StatusBadRequest)
		return
	}
	clean := cleanPath(base)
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

// mkvToolsHandler re-runs MKVToolNix detection for the folder in ?dir=
// (the saved setting when blank) and reports the result without applying
// anything, so Settings' "Check tools" button can verify a freshly typed
// portable path before saving.
func mkvToolsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if dir == "" {
		dir = config.MkvToolsDir
	}
	merge, okMerge := resolveMkvToolIn(dir, "mkvmerge")
	propedit, okPropedit := resolveMkvToolIn(dir, "mkvpropedit")
	out := map[string]any{
		"dir": dir, "mkvToolsOk": okMerge && okPropedit,
		"mkvMergePath": merge, "mkvPropeditPath": propedit,
	}
	if !okMerge || !okPropedit {
		var missing []string
		if !okMerge {
			missing = append(missing, "mkvmerge")
		}
		if !okPropedit {
			missing = append(missing, "mkvpropedit")
		}
		where := "PATH and the app's own folder"
		if dir != "" {
			where = fmt.Sprintf("%q, the app's own folder and PATH", dir)
		}
		out["mkvToolsError"] = fmt.Sprintf("%s not found (looked in %s) — install MKVToolNix or set its folder in Settings",
			strings.Join(missing, " and "), where)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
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
