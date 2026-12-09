package settingsdiscordlogger_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	discordlogger "github.com/jeffersongoncalves/laravel-go-discord-logger"
	settings "github.com/jeffersongoncalves/laravel-go-settings"

	settingsdiscordlogger "github.com/jeffersongoncalves/laravel-go-settings-discord-logger"
)

func TestSettingsLayerOverTheEnvConfig(t *testing.T) {
	base := discordlogger.DefaultConfig()
	base.WebhookURL = "https://env"
	name := "Shop"
	s := settings.Defaults[settingsdiscordlogger.Settings]()
	s.Level, s.GroupingStrategy, s.FromName = "warning", "level_message", &name
	s.LevelWebhooks["CRITICAL"] = "https://critical"
	s.LevelWebhooks["DEBUG"] = "  "
	s.Mentions["ERROR"] = "@here"

	cfg := s.ToLoggerConfig(base)
	if cfg.WebhookURL != "https://env" {
		t.Errorf("WebhookURL = %q, empty keeps env", cfg.WebhookURL)
	}
	if cfg.Level != slog.LevelWarn || cfg.Grouping != discordlogger.LevelMessage || cfg.Name != "Shop" {
		t.Errorf("Level = %v, Grouping = %v, Name = %q", cfg.Level, cfg.Grouping, cfg.Name)
	}
	if cfg.DedupWindow != 300*time.Second || cfg.RateLimitGlobal != 30 {
		t.Errorf("DedupWindow = %v, RateLimitGlobal = %d", cfg.DedupWindow, cfg.RateLimitGlobal)
	}
	if cfg.RateLimitPerFingerprint != 1 {
		t.Errorf("RateLimitPerFingerprint = %d, want 1 (1 per 300s, at least 1/min)", cfg.RateLimitPerFingerprint)
	}
	if len(cfg.Webhooks) != 1 || cfg.WebhookFor(slog.LevelError) != "https://critical" {
		t.Errorf("Webhooks = %v, blank dropped and CRITICAL = error", cfg.Webhooks)
	}
	if cfg.Mentions[slog.LevelError] != "@here" {
		t.Errorf("Mentions = %v", cfg.Mentions)
	}
	if !reflect.DeepEqual(cfg.Redact, base.Redact) {
		t.Errorf("code-level options not kept")
	}

	s.WebhookURL = " https://db "
	s.RateLimitEnabled, s.DeduplicationEnabled = false, false
	s.Level = "emergency"
	s.Mentions["NOPE"] = "@everyone"
	cfg = s.ToLoggerConfig(base)
	if cfg.WebhookURL != "https://db" || cfg.RateLimitGlobal != 0 || cfg.DedupWindow != 0 {
		t.Errorf("WebhookURL = %q, RateLimitGlobal = %d, DedupWindow = %v", cfg.WebhookURL, cfg.RateLimitGlobal, cfg.DedupWindow)
	}
	if cfg.Level != slog.LevelError || len(cfg.Mentions) != 1 {
		t.Errorf("Level = %v, Mentions = %v", cfg.Level, cfg.Mentions)
	}
}

func TestApplyReadsTheStoredSettings(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{settings.New(), settingsdiscordlogger.New()},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/boom", func(*web.Request) *web.Response { return web.Fail(errors.New("payment failed")) })
		}},
	}, laraveltest.Env(map[string]string{
		"APP_NAME":     "Shop",
		"APP_KEY":      "base64:YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE=",
		"DATABASE_URL": "sqlite::memory:",
	}), laraveltest.RefreshDatabase)
	ctx := client.Context()
	logger := settingsdiscordlogger.From(ctx)

	if err := logger.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	if _, on := logger.ActiveConfig(); on {
		t.Fatal("no webhook anywhere: want off")
	}

	s := settings.Defaults[settingsdiscordlogger.Settings]()
	s.WebhookURL, s.Level = "https://discord.com/api/webhooks/1/x", "info"
	if err := settings.Save(ctx, s); err != nil {
		t.Fatal(err)
	}
	row, err := model.Query[settings.Setting]().WhereEq("name", "webhook_url").First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(row.Payload.V), "discord.com") {
		t.Fatalf("stored in clear: %s", row.Payload.V)
	}

	// The tick applies the settings when the process starts and every minute.
	if err := client.Tick("settings-discord-logger.apply"); err != nil {
		t.Fatal(err)
	}
	cfg, on := logger.ActiveConfig()
	if !on || cfg.WebhookURL != "https://discord.com/api/webhooks/1/x" || cfg.Level != slog.LevelInfo || cfg.Name != "Shop" {
		t.Fatalf("ActiveConfig = %+v, %v", cfg, on)
	}

	// A server error the framework logs goes to the stored webhook.
	posted := make(chan string, 4)
	discord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		posted <- string(body)
	}))
	defer discord.Close()
	s.WebhookURL = discord.URL
	if err := settings.Save(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := logger.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	client.Get("/boom")
	select {
	case body := <-posted:
		if !strings.Contains(body, "payment failed") {
			t.Fatalf("posted %s", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing posted to the stored webhook")
	}

	s.Enabled = false
	if err := settings.Save(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := logger.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	if _, on := logger.ActiveConfig(); on {
		t.Fatal("disabled: want off")
	}
}
