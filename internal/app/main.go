package app

import (
	"net"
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
	Port              int
	AudioLanguages    string
	LogMaxMB          int
	NextAiringDays    int
	LastAiredDays     int
	AllowShutdown     bool
	RootFolders       []string
	SonarrSameMachine bool
	PathMappings      []PathMapping
	RadarrURL         string
	RadarrAPIKey      string
	RadarrRootFolders []string
	RadarrSameMachine bool
	RadarrPathMapping []PathMapping
	MkvToolsDir       string
	HideMkvWarning    bool
	MkvMergePath      string
	MkvPropeditPath   string
}

var config Config

// webPort is the resolved bind port: the PORT env override if set, else the
// persisted config `port`, else 8080 (see resolveWebPort). It is decided once
// at startup; changing the config port applies on the next start.
var (
	webPort string // resolved from PORT / config.Port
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

// Run starts the application: it loads configuration, initializes persistence
// and logging, starts the HTTP server and scan worker, and blocks until a
// termination signal arrives.
func Run() {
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
		def := defaultSettings()
		if werr := writeSettings(def); werr != nil {
			logf("SYSTEM", tagError, "Could not create default config: %v", werr)
		}
		// Apply the defaults to the running config too; otherwise a first
		// boot would run on zero values until the next restart.
		applySettings(def)
	default:
		hadConfig = false
		hadReadErr = err
	}

	initLogFile(logFilePath)
	loadLogHistory(logFilePath)
	logf("SYSTEM", tagLog, "Rectifierr %s starting.", Version)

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

	http.HandleFunc("/webhook", webhookHandler)
	http.HandleFunc("/", indexHandler)
	http.HandleFunc("/api/logs", logsHandler)
	http.HandleFunc("/api/job", jobHandler)
	http.HandleFunc("/api/scan-files", scanFilesHandler)
	http.HandleFunc("/api/scan-changed", scanChangedHandler)
	http.HandleFunc("/api/scan-errors", scanErrorsHandler)
	http.HandleFunc("/api/settings", settingsHandler)
	http.HandleFunc("/api/settings/apply", applySettingsHandler)
	http.HandleFunc("/api/shutdown", shutdownHandler)
	http.HandleFunc("/api/sonarr-roots", sonarrRootsHandler)
	http.HandleFunc("/api/radarr-roots", radarrRootsHandler)
	http.HandleFunc("/api/sonarr-webhooks", sonarrWebhooksHandler)
	http.HandleFunc("/api/radarr-webhooks", radarrWebhooksHandler)
	http.HandleFunc("/api/local-dirs", localDirsHandler)
	http.HandleFunc("/api/mkv-tools", mkvToolsHandler)
	// Resolve the bind port now that settings are loaded: PORT env (ops
	// override) > saved config port > 8080. Bound once here, so a port change
	// from the UI applies on the next start, not live.
	webPort = resolveWebPort()
	// Bind before serving so a second copy detects the running instance:
	// with a desktop window enabled it just opens the existing UI and exits
	// (stacking two schedulers could concurrently mkvpropedit the same
	// file); headless it fails fast instead of limping along without a UI.
	ln, err := net.Listen("tcp", ":"+webPort)
	if err != nil {
		if desktopOpenEnabled() {
			logf("SYSTEM", tagLog, "Port :%s is already in use; opening the running instance.", webPort)
			openAppWindow("http://localhost:" + webPort)
			os.Exit(0)
		}
		logf("SYSTEM", tagError, "Could not listen on :%s: %v", webPort, err)
		os.Exit(1)
	}
	go func() {
		logf("SYSTEM", tagLog, "Web UI and webhook listener started on :%s", webPort)
		if err := http.Serve(ln, nil); err != nil {
			logf("SYSTEM", tagError, "Web server error: %v", err)
		}
	}()
	maybeOpenDesktopUI(webPort)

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

// resolveLocalPath translates a Sonarr- or Radarr-reported path onto local storage
// using the explicit path-mapping tables (config.PathMappings +
// config.RadarrPathMapping, longest prefix wins):
// "/tv/Anime/x.mkv" with {"/tv" -> "/media/tv"} becomes
// "/media/tv/Anime/x.mkv". An exact root match returns the local dir itself.
// Paths with no matching mapping pass through unchanged. Comparison is
// separator-insensitive so `C:\Media` and `C:/Media` match the same root.
//
// Prefer resolveSonarrPath/resolveRadarrPath at call sites: they honor the
// per-service direct (same-machine) flag and skip remapping entirely.
// resolveLocalPath consults both tables and exists for shared/legacy use.
func resolveLocalPath(src string) string {
	if src == "" {
		return src
	}
	cleaned := cleanPath(src)
	if local, rel, ok := matchMapping(cleaned, config.PathMappings, config.RadarrPathMapping); ok {
		if rel == "" {
			return cleanPath(local)
		}
		return filepath.Join(cleanPath(local), rel)
	}
	return src
}

// resolveSonarrPath translates a Sonarr-reported path onto local storage. In
// direct (same-machine) mode the path is returned verbatim — no cleaning, so
// Windows separators survive even when the binary runs elsewhere.
func resolveSonarrPath(src string) string {
	if src == "" || config.SonarrSameMachine {
		return src
	}
	cleaned := cleanPath(src)
	if local, rel, ok := matchMapping(cleaned, config.PathMappings); ok {
		if rel == "" {
			return cleanPath(local)
		}
		return filepath.Join(cleanPath(local), rel)
	}
	return src
}

// resolveRadarrPath translates a Radarr-reported path onto local storage. In
// direct (same-machine) mode the path is returned verbatim.
func resolveRadarrPath(src string) string {
	if src == "" || config.RadarrSameMachine {
		return src
	}
	cleaned := cleanPath(src)
	if local, rel, ok := matchMapping(cleaned, config.RadarrPathMapping); ok {
		if rel == "" {
			return cleanPath(local)
		}
		return filepath.Join(cleanPath(local), rel)
	}
	return src
}

// matchMapping finds the longest explicit mapping (across the given tables)
// whose Sonarr/Radarr root is a prefix of (or equal to) cleaned, returning
// the local dir and the relative remainder. Reports false when no mapping
// matches.
func matchMapping(cleaned string, tables ...[]PathMapping) (local, rel string, ok bool) {
	best := -1
	consider := func(m PathMapping) {
		if m.Sonarr == "" || m.Local == "" {
			return
		}
		r := cleanPath(m.Sonarr)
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
	for _, table := range tables {
		for _, m := range table {
			consider(m)
		}
	}
	return local, rel, ok
}
