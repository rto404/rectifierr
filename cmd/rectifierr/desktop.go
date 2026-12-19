package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// desktopOpenEnabled reports whether the app should pop a browser window on
// startup: every DESKTOP_OPEN value except explicit false-like strings.
// Default is enabled (Sonarr-like: the browser opens unless told otherwise);
// the Docker image and background units set DESKTOP_OPEN=0.
func desktopOpenEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DESKTOP_OPEN"))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

// maybeOpenDesktopUI opens the web UI for interactive (desktop) runs.
// Failures are log-only: headless machines simply keep running without a window.
func maybeOpenDesktopUI(port string) {
	if !desktopOpenEnabled() {
		return
	}
	openAppWindow("http://localhost:" + port)
}

// openAppWindow opens url in a dedicated app-mode window when a supported
// browser is installed (Chrome/Edge --app= gives a chromeless window with its
// own taskbar entry), falling back to the default browser tab. The browser is
// started detached so the server never waits on it.
func openAppWindow(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		if p, err := exec.LookPath("msedge"); err == nil {
			cmd = exec.Command(p, "--app="+url)
		} else if p, err := exec.LookPath("chrome"); err == nil {
			cmd = exec.Command(p, "--app="+url)
		} else {
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
		}
	case "darwin":
		cmd = exec.Command("open", url)
	default: // linux and friends
		for _, b := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "microsoft-edge", "microsoft-edge-stable"} {
			if p, err := exec.LookPath(b); err == nil {
				cmd = exec.Command(p, "--app="+url)
				break
			}
		}
		if cmd == nil {
			cmd = exec.Command("xdg-open", url)
		}
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		logf("SYSTEM", tagWarning, "Could not open web UI at %s: %v", url, err)
		return
	}
	logf("SYSTEM", tagLog, "Opened web UI at %s.", url)
}

// shutdownHandler implements POST /api/shutdown: the Quit path for windowed
// runs that have no terminal for Ctrl+C. Rejected with 403 unless the
// allowShutdown config permits it (the Docker image seeds false).
func shutdownHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !config.AllowShutdown {
		http.Error(w, "Shutdown is disabled in configuration", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "shutting down"})
	go func() {
		// Let the response flush before tearing down the listener.
		time.Sleep(200 * time.Millisecond)
		logf("SYSTEM", tagLog, "Shutdown requested from the web UI.")
		if err := closeScanState(); err != nil {
			logf("SYSTEM", tagError, "Could not close scan state: %v", err)
		}
		os.Exit(0)
	}()
}
