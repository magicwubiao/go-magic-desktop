package main

import "testing"

func TestResolveUILanguage(t *testing.T) {
	cases := []struct {
		override string
		system   string
		want     uiLang
	}{
		{"", "en-US", langEN},
		{"", "zh-CN", langZH},
		{"", "zh-Hans", langZH},
		{"", "zh-Hant-TW", langZH},
		{"", "ja-JP", langEN},
		{"", "", langEN},
		{"zh", "en-US", langZH},
		{"zh-CN", "en-US", langZH},
		{"en", "zh-CN", langEN},
		{"EN", "zh-CN", langEN},
		{" en ", "zh-CN", langEN},
	}
	for _, tc := range cases {
		if got := resolveUILanguage(tc.override, tc.system); got != tc.want {
			t.Errorf("resolveUILanguage(%q, %q) = %q, want %q", tc.override, tc.system, got, tc.want)
		}
	}
}

func TestMessagesComplete(t *testing.T) {
	for key, pair := range messages {
		if pair[0] == "" || pair[1] == "" {
			t.Errorf("message %q has an empty translation: %q", key, pair)
		}
	}
	if got := msgFor(langEN, "tray.show"); got != "Show Main Window" {
		t.Errorf("en tray.show = %q", got)
	}
	if got := msgFor(langZH, "tray.show"); got != "显示主窗口" {
		t.Errorf("zh tray.show = %q", got)
	}
	if got := msgFor(langEN, "no.such.key"); got != "no.such.key" {
		t.Errorf("missing key should fall back to key, got %q", got)
	}
}
