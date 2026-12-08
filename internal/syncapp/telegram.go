package syncapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type telegramNotifier struct {
	client *http.Client
	token  string
	chatID string
}

// newTelegramNotifier enables delivery only when the destination and credential are set.
func newTelegramNotifier(cfg Config) *telegramNotifier {
	if cfg.TelegramBotToken == "" || cfg.TelegramChatID == "" {
		return nil
	}
	return &telegramNotifier{
		client: &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		token: cfg.TelegramBotToken, chatID: cfg.TelegramChatID,
	}
}

// recordResult persists a run before attempting any external notification.
func (e *Engine) recordResult(ctx context.Context, store stateStore, name string, result Result) error {
	recovered := false
	if e.telegram != nil && !result.Stopped && result.Error == "" {
		history, err := store.history(ctx, result.AlbumID)
		if err != nil {
			e.log.Warn("read prior sync result for Telegram notification", "album", result.AlbumID)
		}
		for _, previous := range history {
			if !previous.Stopped {
				recovered = previous.Error != ""
				break
			}
		}
	}
	if err := store.record(ctx, result); err != nil {
		return err
	}
	if e.telegram != nil {
		if message := telegramMessage(e.cfg, name, result, recovered); message != "" {
			if err := e.telegram.send(context.WithoutCancel(ctx), message); err != nil {
				e.log.Warn("Telegram notification failed", "album", result.AlbumID, "error", err)
			}
		}
	}
	return nil
}

var notificationURL = regexp.MustCompile(`(?i)https?://[^\s<>]+`)

// telegramText shortens free text and removes URLs and configured credentials.
func telegramText(cfg Config, value string) string {
	for _, secret := range []string{cfg.TelegramBotToken, cfg.APIKey, cfg.MCPToken} {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
	}
	value = strings.Join(strings.Fields(notificationURL.ReplaceAllString(value, "[link omitted]")), " ")
	if chars := []rune(value); len(chars) > 240 {
		value = string(chars[:240]) + "…"
	}
	return value
}

// telegramMessage summarizes a result that merits an alert.
func telegramMessage(cfg Config, name string, result Result, recovered bool) string {
	if result.Stopped {
		return ""
	}
	name = telegramText(cfg, name)
	if name == "" {
		name = "Album sync"
	}
	var lines []string
	switch {
	case result.Error != "" && result.RetryAt != nil:
		lines = append(lines, name+" paused by iCloud.")
		if result.InventoryRead {
			lines = append(lines, fmt.Sprintf("Processed %d of %d items.", result.Processed, result.Photos+result.Videos+result.LivePhotos))
		}
		lines = append(lines, "Next eligible retry: "+result.RetryAt.UTC().Format("2006-01-02 15:04 UTC"))
	case result.Error != "":
		lines = append(lines, name+" sync failed.", telegramText(cfg, result.Error))
	case recovered:
		lines = append(lines, name+" sync recovered.")
	case result.Uploaded > 0 || result.Attached > 0 || result.Detached > 0:
		lines = append(lines, name+" sync completed.")
	default:
		return ""
	}
	lines = append(lines, fmt.Sprintf("%d uploaded · %d reused · %d attached · %d detached", result.Uploaded, result.Reused, result.Attached, result.Detached))
	if cfg.PublicOrigin != "" {
		lines = append(lines, "Dashboard: "+cfg.PublicOrigin+albumDashboardPath(result.AlbumID))
	}
	return strings.Join(lines, "\n")
}

// send posts one plain-text message and keeps the credential-bearing API URL out of errors.
func (n *telegramNotifier) send(ctx context.Context, message string) error {
	options := struct {
		Disabled bool `json:"is_disabled"`
	}{true}
	data, err := json.Marshal(map[string]any{"chat_id": n.chatID, "text": message, "link_preview_options": options})
	if err != nil {
		return errors.New("encode Telegram message")
	}
	endpoint := "https://api.telegram.org/bot" + url.PathEscape(n.token) + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return errors.New("build Telegram request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		return errors.New("Telegram request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Telegram returned HTTP %d", resp.StatusCode)
	}
	var reply struct {
		OK bool `json:"ok"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply); err != nil || !reply.OK {
		return errors.New("Telegram did not confirm delivery")
	}
	return nil
}
