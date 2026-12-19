package app

import (
	"path/filepath"
	"testing"
)

func sepRoot(parts ...string) string {
	return filepath.Join(append([]string{string(filepath.Separator)}, parts...)...)
}

func TestResolvePaths(t *testing.T) {
	old := config
	t.Cleanup(func() { config = old })

	sonarrRoot := sepRoot("tv")
	sonarrNested := filepath.Join(sonarrRoot, "anime")
	localRoot := sepRoot("media", "tv")
	localNested := filepath.Join(localRoot, "anime")
	radarrRoot := sepRoot("movies")
	radarrLocal := sepRoot("media", "movies")

	config = Config{
		PathMappings: []PathMapping{
			{Sonarr: sonarrRoot, Local: localRoot},
			{Sonarr: sonarrNested, Local: localNested},
		},
		RadarrPathMapping: []PathMapping{
			{Sonarr: radarrRoot, Local: radarrLocal},
		},
	}

	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "longest sonarr prefix wins",
			got:  resolveSonarrPath(filepath.Join(sonarrNested, "Show", "file.mkv")),
			want: filepath.Join(localNested, "Show", "file.mkv"),
		},
		{
			name: "exact sonarr root maps to local root",
			got:  resolveSonarrPath(sonarrRoot),
			want: localRoot,
		},
		{
			name: "radarr mapping is service-specific",
			got:  resolveRadarrPath(filepath.Join(radarrRoot, "Film", "file.mkv")),
			want: filepath.Join(radarrLocal, "Film", "file.mkv"),
		},
		{
			name: "sonarr resolver ignores radarr table",
			got:  resolveSonarrPath(filepath.Join(radarrRoot, "Film", "file.mkv")),
			want: filepath.Join(radarrRoot, "Film", "file.mkv"),
		},
		{
			name: "unmapped path passes through",
			got:  resolveSonarrPath(sepRoot("other", "file.mkv")),
			want: sepRoot("other", "file.mkv"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestResolvePathDirectMode(t *testing.T) {
	old := config
	t.Cleanup(func() { config = old })
	config = Config{
		SonarrSameMachine: true,
		RadarrSameMachine: true,
		PathMappings:      []PathMapping{{Sonarr: sepRoot("tv"), Local: sepRoot("media", "tv")}},
		RadarrPathMapping: []PathMapping{{Sonarr: sepRoot("movies"), Local: sepRoot("media", "movies")}},
	}

	// Direct mode returns the reported path verbatim, including separators.
	for _, src := range []string{`C:\TV\Show\file.mkv`, `/tv/Show/file.mkv`} {
		if got := resolveSonarrPath(src); got != src {
			t.Fatalf("resolveSonarrPath(%q) = %q, want verbatim", src, got)
		}
		if got := resolveRadarrPath(src); got != src {
			t.Fatalf("resolveRadarrPath(%q) = %q, want verbatim", src, got)
		}
	}
}

func TestCleanPathMappings(t *testing.T) {
	in := []PathMapping{
		{Sonarr: " C:\\Media ", Local: " /mnt/media/ "},
		{Sonarr: "/tv", Local: "/mnt/tv"},
		{Sonarr: "", Local: "/drop-empty-sonarr"},
		{Sonarr: "/music", Local: ""},
		{Sonarr: "C:/Media", Local: "/mnt/media2"},
	}
	got := cleanPathMappings(in)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %#v", len(got), got)
	}
	if got[0].Sonarr != "C:/Media" || got[0].Local != "/mnt/media2" {
		t.Fatalf("dedupe did not keep last row: %#v", got[0])
	}
	if got[1].Sonarr != "/tv" || got[1].Local != "/mnt/tv" {
		t.Fatalf("second row = %#v", got[1])
	}
}
