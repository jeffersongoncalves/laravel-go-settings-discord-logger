![Laravel Go Settings Discord Logger](banners/laravel-go-settings-discord-logger.png)

# Laravel Go Settings Discord Logger

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-settings-discord-logger?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-settings-discord-logger/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-settings-discord-logger/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-settings-discord-logger/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-settings-discord-logger?style=flat-square)](LICENSE.md)

Manage [laravel-go-discord-logger](https://github.com/jeffersongoncalves/laravel-go-discord-logger) from the database instead of the environment, for [Laravel for Go](https://go.laravel.com). The webhook URL, minimum level, mentions, per-level webhooks, deduplication and rate limits are stored with [laravel-go-settings](https://github.com/jeffersongoncalves/laravel-go-settings) and applied at runtime: change them without a deploy.

Go port of [jeffersongoncalves/laravel-settings-discord-logger](https://github.com/jeffersongoncalves/laravel-settings-discord-logger). It uses the same `settings` rows (group `discord-logger`, encrypted `webhook_url` and `level_webhooks`), so a PHP app and a Go app with the same `APP_KEY` share them.

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-settings-discord-logger
```

Install it **instead of** `discordlogger.New()`, together with the settings package (it creates the `settings` table):

```go
import (
	settings "github.com/jeffersongoncalves/laravel-go-settings"
	settingsdiscordlogger "github.com/jeffersongoncalves/laravel-go-settings-discord-logger"
)

laravel.Options{
	Packages: []laravel.Package{settings.New(), settingsdiscordlogger.New()},
}
```

`APP_KEY` is required: the webhooks are stored encrypted.

## How it works

- The stored settings are layered over the env config of laravel-go-discord-logger (`LOG_DISCORD_WEBHOOK_URL`, ...). `New` takes the same configure functions as `discordlogger.New`, applied to that env config.
- An empty stored webhook keeps `LOG_DISCORD_WEBHOOK_URL`, so secrets can stay in the environment.
- Properties without a row use the PHP migration defaults (`level` `error`, 5-minute deduplication, ...). Those win over `LOG_DISCORD_LEVEL`, `DISCORD_LOGGER_DEDUP_WINDOW` and `DISCORD_LOGGER_RATE_LIMIT`.
- A tick (`settings-discord-logger.apply`) applies the settings when the server, a queue worker or a long-running command starts, then every minute, so a change saved by another process (or the PHP app) is picked up. Until then, and in one-off commands, the env config is used.
- If the settings can't be read (table not migrated yet, database down), the current config is kept. Logging never breaks the app.
- `enabled = false` turns the Discord handler off.
- After saving, call `Apply` so the current process picks up the change right away.

## Usage

```go
import (
	settings "github.com/jeffersongoncalves/laravel-go-settings"
	settingsdiscordlogger "github.com/jeffersongoncalves/laravel-go-settings-discord-logger"
)

s, err := settings.Get[settingsdiscordlogger.Settings](r)
if err != nil {
	return web.Fail(err)
}
s.WebhookURL = "https://discord.com/api/webhooks/..."
s.Level = "warning"
s.Mentions["CRITICAL"] = "@here"
if err := settings.Save(r, s); err != nil {
	return web.Fail(err)
}
if err := settingsdiscordlogger.From(r).Apply(r); err != nil {
	return web.Fail(err)
}
```

`From(ctx).ActiveConfig()` returns the `discordlogger.Config` the handler sends with (`false` when it is off), and `s.ToLoggerConfig(base)` the merge on its own.

| Setting | Go logger |
|---|---|
| `enabled` | handler on/off |
| `webhook_url` *(encrypted)* | `WebhookURL` (empty = keep env) |
| `level` | `Level`: Monolog names mapped to `slog` (`notice` = Info, `critical`/`alert`/`emergency` = Error) |
| `from_name` | `Name`, the webhook username (default `APP_NAME`) |
| `level_webhooks` *(encrypted)*, `mentions` | `Webhooks`, `Mentions`, keyed by UPPERCASE Monolog level |
| `grouping_strategy`, `grouping_normalize` | `Grouping` (`exception` = call site), `Normalize` |
| `deduplication_*` | `DedupWindow` (0 when disabled), `DedupSummary` |
| `rate_limit_*` | per-minute limits: `max` per `per_seconds` converted to per minute, rounded up, at least 1 (0 = unlimited when disabled) |
| `from_avatar_url`, `runtime_context`, `stacktrace`, `attach_stacktrace`, `queue_enabled` | stored for the PHP app; no Go equivalent |

Redaction stays in code (`discordlogger.Config`, through `New`'s configure functions).

## Errors

`Apply` returns an `error` when the settings can't be read; the handler is left unchanged.

## Testing

```bash
go test ./...
```

The tests use SQLite in memory with `laraveltest.RefreshDatabase`.

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
