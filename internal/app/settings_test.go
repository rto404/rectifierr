package app

import "testing"

func TestCleanPort(t *testing.T) {
	tests := map[int]int{
		-1:    8080,
		0:     8080,
		1:     1,
		8080:  8080,
		65535: 65535,
		65536: 8080,
	}
	for in, want := range tests {
		if got := cleanPort(in); got != want {
			t.Errorf("cleanPort(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestCleanBaseURL(t *testing.T) {
	tests := map[string]string{
		"":                            "",
		"  http://sonarr:8989/  ":     "http://sonarr:8989",
		"http://sonarr:8989///":       "http://sonarr:8989",
		" https://example.com/radarr": "https://example.com/radarr",
	}
	for in, want := range tests {
		if got := cleanBaseURL(in); got != want {
			t.Errorf("cleanBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeSettings(t *testing.T) {
	s := Settings{
		Port:            -5,
		MkvToolsDir:     "  /opt/mkvtoolnix  ",
		PathMappings:    []PathMapping{{Sonarr: "/tv", Local: "/media/tv"}},
		SonarrRoots:     []string{"/tv"},
		RadarrRoots:     []string{"/movies"},
		MkvToolsOk:      true,
		MkvToolsError:   "stale error",
		MkvMergePath:    "/usr/bin/mkvmerge",
		MkvPropeditPath: "/usr/bin/mkvpropedit",
		Version:         "0.0.0",
	}
	normalizeSettings(&s)

	if s.Port != 8080 {
		t.Errorf("Port = %d, want 8080", s.Port)
	}
	if s.CronSchedule != defaultCronSchedule {
		t.Errorf("CronSchedule = %q, want default", s.CronSchedule)
	}
	if s.AudioLanguages != defaultAudioLanguages {
		t.Errorf("AudioLanguages = %q, want default", s.AudioLanguages)
	}
	if s.MaxLogFileMB != 5 || s.NextAiringDays != 7 || s.LastAiredDays != 30 {
		t.Errorf("defaults not applied: %+v", s)
	}
	if s.MkvToolsDir != "/opt/mkvtoolnix" {
		t.Errorf("MkvToolsDir = %q", s.MkvToolsDir)
	}
	if len(s.PathMappings) != 1 {
		t.Errorf("PathMappings = %#v", s.PathMappings)
	}
	if s.SonarrRoots != nil || s.RadarrRoots != nil || s.MkvToolsOk || s.MkvToolsError != "" || s.MkvMergePath != "" || s.MkvPropeditPath != "" || s.Version != "" {
		t.Errorf("computed fields should be cleared: %+v", s)
	}
}
