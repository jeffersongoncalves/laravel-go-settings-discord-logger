// Package settingsdiscordlogger manages laravel-go-discord-logger from the database instead
// of the environment.
//
// The webhook, minimum level, mentions, per-level webhooks, deduplication and rate limits are a
// [Settings] group stored with laravel-go-settings, in the same rows the PHP package uses.
// [Package.Apply] (run when the process starts, every minute, and by you after saving) rebuilds
// the Discord handler from them.
package settingsdiscordlogger

import (
	"context"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	laravel "go.laravel.com"

	discordlogger "github.com/jeffersongoncalves/laravel-go-discord-logger"
	settings "github.com/jeffersongoncalves/laravel-go-settings"
)

// Settings is the discord-logger settings group, same properties as the PHP package.
type Settings struct {
	Enabled bool `json:"enabled"`
	// WebhookURL is the default webhook. Empty = keep LOG_DISCORD_WEBHOOK_URL.
	WebhookURL string `json:"webhook_url"`
	// Level is the lowest Monolog level sent (debug ... emergency).
	Level         string  `json:"level"`
	FromName      *string `json:"from_name"`
	FromAvatarURL *string `json:"from_avatar_url"`
	// LevelWebhooks maps an UPPERCASE Monolog level to a webhook URL.
	LevelWebhooks map[string]string `json:"level_webhooks"`
	// Mentions maps an UPPERCASE Monolog level to a mention (@here, <@&role>, <@user>).
	Mentions map[string]string `json:"mentions"`
	// RuntimeContext is kept for the PHP app; the Go logger has no runtime context.
	RuntimeContext bool `json:"runtime_context"`
	// Stacktrace is kept for the PHP app; Go records carry no stack trace.
	Stacktrace string `json:"stacktrace"`
	// AttachStacktrace is kept for the PHP app.
	AttachStacktrace bool `json:"attach_stacktrace"`
	// GroupingStrategy is message, level_message or exception (call site in Go).
	GroupingStrategy               string `json:"grouping_strategy"`
	GroupingNormalize              bool   `json:"grouping_normalize"`
	DeduplicationEnabled           bool   `json:"deduplication_enabled"`
	DeduplicationWindow            int    `json:"deduplication_window"`
	DeduplicationSummary           bool   `json:"deduplication_summary"`
	RateLimitEnabled               bool   `json:"rate_limit_enabled"`
	RateLimitGlobalMax             int    `json:"rate_limit_global_max"`
	RateLimitGlobalPerSeconds      int    `json:"rate_limit_global_per_seconds"`
	RateLimitFingerprintMax        int    `json:"rate_limit_fingerprint_max"`
	RateLimitFingerprintPerSeconds int    `json:"rate_limit_fingerprint_per_seconds"`
	// QueueEnabled is kept for the PHP app; Go always sends in the background.
	QueueEnabled bool `json:"queue_enabled"`
}

// Group is the settings group, shared with the PHP package.
func (Settings) Group() string { return "discord-logger" }

// Encrypted lists the properties stored encrypted, like the PHP package.
func (Settings) Encrypted() []string { return []string{"webhook_url", "level_webhooks"} }

// Defaults are the PHP settings migration's defaults.
func (Settings) Defaults() Settings {
	return Settings{
		Enabled:                        true,
		Level:                          "error",
		LevelWebhooks:                  map[string]string{},
		Mentions:                       map[string]string{},
		RuntimeContext:                 true,
		Stacktrace:                     "smart",
		AttachStacktrace:               true,
		GroupingStrategy:               "exception",
		GroupingNormalize:              true,
		DeduplicationEnabled:           true,
		DeduplicationWindow:            300,
		DeduplicationSummary:           true,
		RateLimitEnabled:               true,
		RateLimitGlobalMax:             30,
		RateLimitGlobalPerSeconds:      60,
		RateLimitFingerprintMax:        1,
		RateLimitFingerprintPerSeconds: 300,
		QueueEnabled:                   true,
	}
}

// unknown marks a level name ParseLevel doesn't know.
const unknown = slog.Level(-1000)

// byLevel maps UPPERCASE Monolog levels to slog levels, dropping blank values and unknown levels.
// Sorted keys: ERROR comes after ALERT/CRITICAL/EMERGENCY, so it wins for slog.LevelError.
func byLevel(values map[string]string) map[slog.Level]string {
	out := map[slog.Level]string{}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		value := strings.TrimSpace(values[key])
		if level := discordlogger.ParseLevel(key, unknown); value != "" && level != unknown {
			out[level] = value
		}
	}
	return out
}

// perMinute converts "max per N seconds" to the Go logger's per-minute limit (0 = unlimited).
func perMinute(enabled bool, limit, seconds int) int {
	if !enabled {
		return 0
	}
	seconds = max(seconds, 1)
	return max((limit*60+seconds-1)/seconds, 1)
}

// ToLoggerConfig layers the stored values over base (the env config), like the PHP
// toLoggerConfig() merge. Code-level options (redaction) stay from base.
func (s Settings) ToLoggerConfig(base discordlogger.Config) discordlogger.Config {
	cfg := base
	if url := strings.TrimSpace(s.WebhookURL); url != "" {
		cfg.WebhookURL = url
	}
	cfg.Level = discordlogger.ParseLevel(s.Level, base.Level)
	if s.FromName != nil && *s.FromName != "" {
		cfg.Name = *s.FromName
	}
	switch s.GroupingStrategy {
	case "message":
		cfg.Grouping = discordlogger.Message
	case "level_message":
		cfg.Grouping = discordlogger.LevelMessage
	default:
		cfg.Grouping = discordlogger.Callsite
	}
	cfg.Normalize = s.GroupingNormalize
	cfg.DedupWindow = 0
	if s.DeduplicationEnabled {
		cfg.DedupWindow = time.Duration(s.DeduplicationWindow) * time.Second
	}
	cfg.DedupSummary = s.DeduplicationSummary
	cfg.RateLimitGlobal = perMinute(s.RateLimitEnabled, s.RateLimitGlobalMax, s.RateLimitGlobalPerSeconds)
	cfg.RateLimitPerFingerprint = perMinute(s.RateLimitEnabled, s.RateLimitFingerprintMax, s.RateLimitFingerprintPerSeconds)
	cfg.Webhooks = byLevel(s.LevelWebhooks)
	cfg.Mentions = byLevel(s.Mentions)
	return cfg
}

// Package is the settings-driven Discord logger. Install it with [New], instead of
// discordlogger.New, together with settings.New.
type Package struct {
	configure []func(cfg *discordlogger.Config)
	base      discordlogger.Config

	mu      sync.RWMutex
	config  *discordlogger.Config
	handler *discordlogger.Handler
}

// New returns the package. Configure functions change the env config (same env vars as
// laravel-go-discord-logger) before the stored settings are layered over it.
func New(configure ...func(cfg *discordlogger.Config)) *Package {
	return &Package{configure: configure}
}

// Register reads the env config, starts with it until the settings are applied, and wraps the
// application's log handler. A tick applies the settings when the process starts and every
// minute, so a change saved by another process (or the PHP app) is picked up.
func (p *Package) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := discordlogger.DefaultConfig()
	cfg.WebhookURL = env.String("LOG_DISCORD_WEBHOOK_URL", "")
	cfg.Level = discordlogger.ParseLevel(env.String("LOG_DISCORD_LEVEL", "error"), slog.LevelError)
	cfg.DedupWindow = time.Duration(env.Int("DISCORD_LOGGER_DEDUP_WINDOW", 60)) * time.Second
	cfg.RateLimitGlobal = env.Int("DISCORD_LOGGER_RATE_LIMIT", 30)
	for _, configure := range p.configure {
		configure(&cfg)
	}
	if cfg.Name == "" {
		cfg.Name = app.Config().App.Name
	}
	p.base = cfg
	p.install(&cfg)

	app.Services(p)
	app.LogHandler(func(next slog.Handler) slog.Handler {
		return slog.NewMultiHandler(next, &handler{p: p})
	})
	app.Ticks(laravel.Tick{
		Name:        "settings-discord-logger.apply",
		Every:       time.Minute,
		Immediately: true,
		// Settings unreadable (table not migrated, database down): keep the current config, like
		// PHP falls back to the env. Logging never breaks the app.
		Run: func(ctx context.Context) error { _ = p.Apply(ctx); return nil },
	})
	return nil
}

// From returns the package installed in the application.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

// Apply rebuilds the Discord handler from the stored settings. Call it after saving [Settings]
// so the change applies right away. It fails when the settings can't be read (the handler is
// left unchanged).
func (p *Package) Apply(ctx context.Context) error {
	s, err := settings.Get[Settings](ctx)
	if err != nil {
		return err
	}
	if !s.Enabled {
		p.install(nil)
		return nil
	}
	cfg := s.ToLoggerConfig(p.base)
	p.install(&cfg)
	return nil
}

// ActiveConfig returns the config the Discord handler sends with, false when it is off.
func (p *Package) ActiveConfig() (discordlogger.Config, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.config == nil {
		return discordlogger.Config{}, false
	}
	return *p.config, true
}

func hasWebhook(cfg discordlogger.Config) bool {
	return cfg.WebhookURL != "" || slices.ContainsFunc(slices.Collect(maps.Values(cfg.Webhooks)), func(url string) bool { return url != "" })
}

func (p *Package) install(cfg *discordlogger.Config) {
	if cfg != nil && !hasWebhook(*cfg) {
		cfg = nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if reflect.DeepEqual(cfg, p.config) {
		return // unchanged: keep the handler, its dedup state and its delivery goroutine
	}
	p.config, p.handler = cfg, nil
	if cfg != nil {
		// ponytail: the replaced handler's delivery goroutine (started on its first record) idles
		// on; laravel-go-discord-logger has no Close. Only real changes replace it.
		p.handler = discordlogger.NewHandler(*cfg)
	}
}

func (p *Package) current() *discordlogger.Handler {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.handler
}

// handler forwards records to the Discord handler that Apply installed, replaying the
// WithAttrs/WithGroup calls on it.
type handler struct {
	p    *Package
	with []func(slog.Handler) slog.Handler
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	current := h.p.current()
	return current != nil && current.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	current := h.p.current()
	if current == nil || !current.Enabled(ctx, r.Level) {
		return nil
	}
	var next slog.Handler = current
	for _, with := range h.with {
		next = with(next)
	}
	return next.Handle(ctx, r)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &handler{p: h.p, with: append(slices.Clip(h.with), func(next slog.Handler) slog.Handler { return next.WithAttrs(attrs) })}
}

func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{p: h.p, with: append(slices.Clip(h.with), func(next slog.Handler) slog.Handler { return next.WithGroup(name) })}
}
