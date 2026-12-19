package app

import "testing"

func TestWebhookURLIsOurs(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"http://localhost:8080/webhook", true},
		{"http://rectifierr:8080/webhook/", true},
		{"http://localhost:8080/webhook?foo=bar", true},
		{"http://localhost:8080/api/webhook", true},
		{"HTTP://RECTIFIERR:8080/WEBHOOK", true},
		{"http://localhost:8080/webhookx", false},
		{"http://localhost:8080/", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := webhookURLIsOurs(tt.url); got != tt.want {
			t.Errorf("webhookURLIsOurs(%q) = %v, want %v", tt.url, got, tt.want)
		}
	}
}
