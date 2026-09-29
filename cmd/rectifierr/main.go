package main

import (
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/robfig/cron/v3"
)

// PathMapping maps one Sonarr or Radarr root folder onto its local counterpart.
// E.g. {Sonarr: "/tv", Local: "/media/tv"} rewrites
// "/tv/Anime/MAO/file.mkv" to "/media/tv/Anime/MAO/file.mkv".
// Longest-prefix wins so nested roots ("/data" + "/data/anime") resolve
// correctly. The same struct backs Radarr mappings (Sonarr field = Radarr root).
type PathMapping struct {
	Sonarr string `json:"sonarr"`
	Local  string `json:"local"`
}

type Config struct {
	SonarrURL         string
	APIKey            string
	TargetProfile     string
	TargetProfileId   int
	CronSchedule      string
	AudioLanguages    string
	LogMaxMB          int
	NextAiringDays    int
	LastAiredDays     int
	MediaPath         string
	MediaPathEditable bool
	RootFolders       []string
	PathMappings      []PathMapping
	RadarrURL         string
	RadarrAPIKey      string
	RadarrRootFolders []string
	RadarrPathMapping []PathMapping
}

var config Config

// webPort (PORT) is the only always-runtime env value; everything else
// (Sonarr URL, API key, target profile, cron schedule, media path) lives in
// rectifierr.conf under configDir.
var (
	webPort string // PORT
	croner  *cron.Cron
)

// configDir holds rectifierr.conf. It defaults to the OS user-config dir joined
// with "rectifierr" (Linux ~/.config/rectifierr, Windows %AppData%\rectifierr);
// the CONFIG_PATH env overrides it (the Docker image sets CONFIG_PATH=/data).
// The log file location is independent (LOG_FILE; per-platform defaults), so
// logs don't live in the config directory on standalone systems.
var configDir string

const defaultCronSchedule = "0 6 * * *"

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// defaultConfigDir returns the per-platform user config directory. CONFIG_PATH
// is honored by main() before this is consulted.
func defaultConfigDir() string {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = "."
	}
	return filepath.Join(base, "rectifierr")
}

// defaultLogFilePath returns a per-platform log location that is *not* the
// config directory: Linux $XDG_STATE_HOME|~/.local/state/rectifierr, macOS
// ~/Library/Logs/rectifierr, Windows %LOCALAPPDATA%\rectifierr (falling back to
// the config dir). LOG_FILE is honored by main() before this is consulted.
func defaultLogFilePath() string {
	switch runtime.GOOS {
	case "linux":
		if v := os.Getenv("XDG_STATE_HOME"); v != "" {
			return filepath.Join(v, "rectifierr", "rectifierr.log")
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, ".local", "state", "rectifierr", "rectifierr.log")
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, "Library", "Logs", "rectifierr", "rectifierr.log")
		}
	default:
		if v := os.Getenv("LOCALAPPDATA"); v != "" {
			return filepath.Join(v, "rectifierr", "rectifierr.log")
		}
	}
	return filepath.Join(configDir, "rectifierr.log")
}

func main() {
	webPort = envOr("PORT", "8080")
	configDir = envOr("CONFIG_PATH", defaultConfigDir())
	logFilePath := envOr("LOG_FILE", defaultLogFilePath())

	if err := os.MkdirAll(configDir, 0755); err != nil {
		logf("SYSTEM", tagError, "Could not create config directory %s: %v", configDir, err)
	}
	if err := os.MkdirAll(filepath.Dir(logFilePath), 0755); err != nil {
		logf("SYSTEM", tagError, "Could not create log directory %s: %v", filepath.Dir(logFilePath), err)
	}

	// Load settings before opening the log file so the configured rotation cap
	// applies from the first write (and to an oversized file at startup).
	var hadConfig = true
	var hadReadErr error
	switch err := loadSettings(); {
	case err == nil:
		// loaded
	case os.IsNotExist(err):
		hadConfig = false
		if werr := writeSettings(defaultSettings()); werr != nil {
			logf("SYSTEM", tagError, "Could not create default config: %v", werr)
		}
	default:
		hadConfig = false
		hadReadErr = err
	}

	initLogFile(logFilePath)
	loadLogHistory(logFilePath)

	if err := ensureConfigDirForState(); err != nil {
		logf("SYSTEM", tagError, "Could not create config directory for scan state: %v", err)
	} else if err := openScanState(); err != nil {
		logf("SYSTEM", tagError, "Scan state unavailable (%v); file scans will check everything.", err)
	} else if seen, errs := stateCounts(); seen+errs > 0 {
		logf("SYSTEM", tagLog, "Scan state loaded: %d files checked, %d errors recorded.", seen, errs)
	}

	switch {
	case hadReadErr != nil:
		logf("SYSTEM", tagLog, "Could not read config at %s: %v (check it in the UI).", configFilePath(), hadReadErr)
	case !hadConfig:
		logf("SYSTEM", tagLog, "Created default config at %s.", configFilePath())
	default:
		logf("SYSTEM", tagLog, "Loaded settings from %s.", configFilePath())
	}

	startAudioScanner()

	go func() {
		http.HandleFunc("/webhook", webhookHandler)
		http.HandleFunc("/", indexHandler)
		http.HandleFunc("/api/logs", logsHandler)
		http.HandleFunc("/api/job", jobHandler)
		http.HandleFunc("/api/scan-files", scanFilesHandler)
		http.HandleFunc("/api/scan-changed", scanChangedHandler)
		http.HandleFunc("/api/scan-errors", scanErrorsHandler)
		http.HandleFunc("/api/settings", settingsHandler)
		http.HandleFunc("/api/settings/apply", applySettingsHandler)
		http.HandleFunc("/api/sonarr-roots", sonarrRootsHandler)
		http.HandleFunc("/api/radarr-roots", radarrRootsHandler)
		http.HandleFunc("/api/local-dirs", localDirsHandler)
		logf("SYSTEM", tagLog, "Web UI and webhook listener started on :%s", webPort)
		if err := http.ListenAndServe(":"+webPort, nil); err != nil {
			logf("SYSTEM", tagError, "Web server error: %v", err)
		}
	}()

	restartCron()

	// Flush the scan-state DB on shutdown (bbolt commits are atomic, so an
	// unclean kill loses nothing already written; this just closes cleanly).
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	if err := closeScanState(); err != nil {
		logf("SYSTEM", tagError, "Could not close scan state: %v", err)
	}
}

// restartCron tears down the previous cron scheduler and recreates it with the
// current config (defaults to daily at 6 AM). Safe to call at any time.
func restartCron() {
	if croner != nil {
		croner.Stop()
		croner = nil
	}
	schedule := config.CronSchedule
	if schedule == "" {
		schedule = defaultCronSchedule
	}
	croner = cron.New()
	if _, err := croner.AddFunc(schedule, func() {
		logf("SERIES", tagLog, "Starting job according to cron schedule.")
		runJob()
	}); err != nil {
		logf("SYSTEM", tagError, "Invalid cron schedule %q: %v", schedule, err)
	}
	croner.Start()
	logf("SYSTEM", tagLog, "Cron scheduled with %q.", schedule)
}

// resolveLocalPath translates a Sonarr- or Radarr-reported path onto local storage.
//
// Priority:
//  1. Explicit path mappings (config.PathMappings + config.RadarrPathMapping,
//     longest Sonarr/Radarr-prefix wins):
//     "/tv/Anime/x.mkv" with {"/tv" -> "/media/tv"} becomes
//     "/media/tv/Anime/x.mkv". An exact root match returns the local dir itself.
//  2. Legacy single-folder mode (config.MediaPath): strips Sonarr's/Radarr's actual
//     root folder (from /api/v3/rootfolder) so the mounted media folder — the
//     directory holding the series folders — is used directly. When no root
//     matches, or none are known, only the top-level directory is swapped.
//  3. No mapping configured: the path passes through unchanged.
//
// Mappings take precedence so split mounts (Sonarr /tv + /anime onto different
// local dirs) can be expressed; the legacy mode is kept so old confs work
// untouched until the user fills in the table.
func resolveLocalPath(src string) string {
	if src == "" {
		return src
	}
	cleaned := filepath.Clean(src)
	if local, rel, ok := matchMapping(cleaned); ok {
		if rel == "" {
			return filepath.Clean(local)
		}
		return filepath.Join(local, rel)
	}
	local := config.MediaPath
	if local == "" {
		return src
	}
	rel := ""
	matched := false
	for _, root := range config.RootFolders {
		r := filepath.Clean(root)
		switch {
		case cleaned == r:
			matched = true
		case strings.HasPrefix(cleaned, r+string(filepath.Separator)):
			rel = strings.TrimPrefix(cleaned, r+string(filepath.Separator))
			matched = true
		}
		if matched {
			break
		}
	}
	if !matched {
		for _, root := range config.RadarrRootFolders {
			r := filepath.Clean(root)
			switch {
			case cleaned == r:
				matched = true
			case strings.HasPrefix(cleaned, r+string(filepath.Separator)):
				rel = strings.TrimPrefix(cleaned, r+string(filepath.Separator))
				matched = true
			}
			if matched {
				break
			}
		}
	}
	if !matched {
		rel = strings.TrimPrefix(cleaned, sonarrRoot(cleaned))
		rel = strings.TrimPrefix(rel, string(filepath.Separator))
	}
	return filepath.Join(local, rel)
}

// matchMapping finds the longest explicit mapping whose Sonarr/Radarr root is
// a prefix of (or equal to) cleaned, returning the local dir and the relative
// remainder. Both the Sonarr and Radarr mapping tables are consulted.
// Reports false when no mapping matches.
func matchMapping(cleaned string) (local, rel string, ok bool) {
	best := -1
	consider := func(m PathMapping) {
		if m.Sonarr == "" || m.Local == "" {
			return
		}
		r := filepath.Clean(m.Sonarr)
		switch {
		case cleaned == r:
			if len(r) > best {
				best, local, rel, ok = len(r), m.Local, "", true
			}
		case strings.HasPrefix(cleaned, r+string(filepath.Separator)):
			if len(r) > best {
				best, local, rel, ok = len(r), m.Local, strings.TrimPrefix(cleaned, r+string(filepath.Separator)), true
			}
		}
	}
	for _, m := range config.PathMappings {
		consider(m)
	}
	for _, m := range config.RadarrPathMapping {
		consider(m)
	}
	return local, rel, ok
}

// sonarrRoot returns the top-level directory (Sonarr root folder) of an
// absolute path, e.g. "/tv" from "/tv/Show/Season 1/x.mkv".
func sonarrRoot(p string) string {
	cleaned := filepath.Clean(p)
	rest := strings.TrimPrefix(cleaned, string(filepath.Separator))
	idx := strings.Index(rest, string(filepath.Separator))
	if idx == -1 {
		return cleaned
	}
	return filepath.Join(string(filepath.Separator), rest[:idx])
}
