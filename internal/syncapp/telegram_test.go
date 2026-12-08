package syncapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

const telegramFixtureToken = "123456:fixture_private_token"
const telegramFixtureChat = "-1001234567890"

// TestTelegramConfiguration verifies opt-in and that both values stay private.
func TestTelegramConfiguration(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", telegramFixtureToken)
	t.Setenv("TELEGRAM_CHAT_ID", "")
	d, _ := configuredDashboard(t)
	if d.engine.telegram != nil {
		t.Fatal("Telegram enabled without a chat ID")
	}
	t.Setenv("TELEGRAM_CHAT_ID", telegramFixtureChat)
	d, path := configuredDashboard(t)
	if n := d.engine.telegram; n == nil || n.token != telegramFixtureToken || n.chatID != telegramFixtureChat {
		t.Fatal("Telegram did not read both environment settings")
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{string(saved), configRequest(d.handler(), http.MethodGet, "/config", "", "", "").Body.String(),
		configRequest(d.handler(), http.MethodGet, "/api/config", "", "", "").Body.String()} {
		if strings.Contains(text, telegramFixtureToken) || strings.Contains(text, telegramFixtureChat) {
			t.Fatal("Telegram credentials appeared in configuration output")
		}
	}
}

// TestTelegramSyncNotifications exercises the same recorded results used by manual and scheduled syncs.
func TestTelegramSyncNotifications(t *testing.T) {
	e, source, remote := newFixture(t, "keep")
	e.cfg.TelegramBotToken = telegramFixtureToken
	e.cfg.TelegramChatID = telegramFixtureChat
	e.cfg.PublicOrigin = "https://dashboard.example.org"
	e.telegram = newTelegramNotifier(e.cfg)
	var messages []string
	var log bytes.Buffer
	e.log = slog.New(slog.NewTextHandler(&log, nil))
	deliveryFails := false
	e.telegram.client.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Host != "api.telegram.org" || r.URL.Path != "/bot"+telegramFixtureToken+"/sendMessage" {
			t.Fatal("notification did not use Telegram sendMessage")
		}
		var payload struct {
			ChatID  string `json:"chat_id"`
			Text    string `json:"text"`
			Options struct {
				Disabled bool `json:"is_disabled"`
			} `json:"link_preview_options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.ChatID != telegramFixtureChat || !payload.Options.Disabled {
			t.Fatalf("invalid Telegram payload: %v", err)
		}
		if strings.Contains(payload.Text, telegramFixtureToken) || strings.Contains(payload.Text, e.cfg.APIKey) || strings.Contains(payload.Text, "icloud-content.com") {
			t.Fatal("notification leaked private values")
		}
		messages = append(messages, payload.Text)
		if deliveryFails {
			return nil, errors.New("failed to reach " + r.URL.String())
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})
	check := func(count int, fields ...string) {
		t.Helper()
		if len(messages) != count {
			t.Fatalf("Telegram sent %d messages, want %d", len(messages), count)
		}
		for _, field := range fields {
			if !strings.Contains(messages[count-1], field) {
				t.Fatalf("notification missing %q: %q", field, messages[count-1])
			}
		}
	}
	first := photo("one", "one.jpg")
	source.items = icloud.Snapshot{first}
	runOK(t, e, true)
	check(0)
	runOK(t, e, false)
	check(1, "Family sync completed", "1 uploaded", "https://dashboard.example.org/#album-test")
	runOK(t, e, false)
	check(1)

	source.items = append(source.items, photo("two", "two.jpg"))
	transport := e.apple.Transport
	e.apple.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/two.jpg" {
			return &http.Response{StatusCode: 509, Header: http.Header{"Retry-After": {"900"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return transport.RoundTrip(r)
	})
	result, err := e.Run(t.Context(), "", false)
	if !errors.Is(err, icloud.ErrThrottled) || len(result) != 1 || result[0].RetryAt == nil {
		t.Fatalf("missing throttle result: %+v %v", result, err)
	}
	check(2, "Family paused by iCloud", "Processed 1 of 2 items", result[0].RetryAt.UTC().Format("2006-01-02 15:04 UTC"))
	for _, preview := range []bool{true, false} {
		if _, err := e.Run(t.Context(), "test", preview); err == nil {
			t.Fatal("run did not honor the cooldown")
		}
		check(2)
	}
	expireCooldown(t, e.cooldownPath(e.cfg.Albums[0].URL))
	source.items = icloud.Snapshot{first}
	runOK(t, e, false)
	check(3, "Family sync recovered", "0 uploaded")
	runOK(t, e, false)
	check(3)

	source.err = errors.New("synthetic upstream failure for https://cvws.icloud-content.com/private " + e.cfg.APIKey)
	if _, err := e.Run(t.Context(), "test", false); err == nil {
		t.Fatal("source failure was swallowed")
	}
	check(4, "Family sync failed", "synthetic upstream failure", "[link omitted]", "[redacted]")
	source.err = nil
	deliveryFails = true
	e.apple.Transport = transport
	source.items = append(source.items, photo("three", "three.jpg"))
	if result := runOK(t, e, false); result.Uploaded != 1 || len(remote.members) != 2 {
		t.Fatalf("delivery failure changed sync outcomes: %+v", result)
	}
	check(5, "Family sync recovered", "1 uploaded")
	if !strings.Contains(log.String(), "Telegram notification failed") || strings.Contains(log.String(), telegramFixtureToken) {
		t.Fatal("Telegram error was missing or contained the bot token")
	}
	store, err := openState(t.Context(), e.cfg.DataDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	history, err := store.history(t.Context(), "test")
	if err != nil || len(history) != 7 || history[0].Error != "" || history[0].Uploaded != 1 {
		t.Fatalf("delivery failure changed run history: %+v %v", history, err)
	}
	if err := e.recordResult(t.Context(), store, "Family", Result{AlbumID: "test", Finished: time.Now(), Stopped: true}); err != nil {
		t.Fatal(err)
	}
	check(5)
}
