package app

import "testing"

func TestIsWantedLanguage(t *testing.T) {
	old := config
	t.Cleanup(func() { config = old })
	config.AudioLanguages = defaultAudioLanguages

	for _, lang := range []string{"ja", "jpn", "JPN", "ja_JP", "Japanese", "日本語", "[ja]"} {
		if !isWantedLanguage(lang) {
			t.Errorf("isWantedLanguage(%q) = false, want true", lang)
		}
	}
	for _, lang := range []string{"eng", "English", "en", ""} {
		if isWantedLanguage(lang) {
			t.Errorf("isWantedLanguage(%q) = true, want false", lang)
		}
	}

	config.AudioLanguages = "eng, en"
	if !isWantedLanguage("eng") || !isWantedLanguage("EN") || isWantedLanguage("ja") {
		t.Error("custom audioLanguages not honored")
	}
	config.AudioLanguages = "English"
	if !isWantedLanguage("english") {
		t.Error("custom full language name not honored")
	}
}
