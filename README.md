# Logger

A lightweight, fast, and composable logging package for Go. It provides structured logging, leveled output, pluggable sinks, contextual fields, and simple configuration that works across CLI apps, services, and libraries.

This README covers installation, quick start, configuration, advanced usage, performance tips, and testing patterns.

## Features

- Log levels: `Debug`, `Info`, `Warn`, `Error`
- Structured fields with zero allocations on common paths
- Human-friendly console output or machine-friendly JSON
- Context-aware logging via key-value pairs (correlation IDs, request-scoped fields)
- Pluggable outputs (writers, files, network)
- Minimal dependencies and tiny footprint
- Safe for concurrent use
- Built for libraries: no global state required

## Installation

```bash
go get github.com/frauelster/logger
```

## Versioning and Compatibility

- Go 1.20+
- Semantic versioning. Backwards-compatible within the same major version.
- The package aims to have no external runtime dependencies.

## Quick Start

```go
package main

import (
    "os"
    "time"

    "github.com/frauelster/logger"
)

func main() {
    // Initialize global logger (stderr, info level by default)
    logger.Init()

    // Optionally set level (Debug, Info, Warn, Error)
    logger.SetLevel(slog.LevelInfo)

    // Add additional loggers (e.g., file, loki) to receive copies of messages at each level
    fileLog, _ := logger.NewFileLogger("logs/app.log",
        logger.WithRotation(logger.RotationConfig{
            MaxSize: 10 * logger.MB,
            MaxFiles: 5,
            Compress: true,
        }),
        logger.WithLevel(slog.LevelInfo),
    )
    logger.AddLogger(fileLog)

    // You can also add a Loki logger if desired
    // lokiLog, _ := logger.NewLokiLogger("http://localhost:3100",
    //     logger.WithLokiLevel(slog.LevelInfo),
    //     logger.WithLokiLabels(map[string]string{"app": "my-service"}),
    // )
    // logger.AddLogger(lokiLog)

    // Slog-style key-value arguments
    logger.Info("service starting",
        "version", "1.2.3",
        "ts", time.Now(),
    )

    // Use global functions with key-value pairs
    requestID := "abc-123"
    userID := "42"

    logger.Debug("loading profile",
        "request_id", requestID,
        "user_id", userID,
    ) // will not emit if level is Info

    logger.Info("profile loaded",
        "request_id", requestID,
        "user_id", userID,
        "items", 7,
    )

    // Report errors with standard "error" key
    err := doThing()
    if err != nil {
        logger.Error("doThing failed",
            "error", err,
            "component", "worker",
            "request_id", requestID,
        )
    }
}

func doThing() error { return nil }
```

## Core Concepts

- Logger creation is explicit. No implicit globals.
- `With(...)` returns a child logger that inherits parent configuration and appends fields.
- A `Sink` is any destination (writer) that receives encoded entries.
- A `Formatter` converts log entries to console or JSON.
- Level filtering happens before formatting to minimize work.

## API Overview

The exact API surface may vary slightly by version, but the typical set includes:

- Construction
  - `New(options ...Option) *Logger`
  - Options:
    - `WithLevel(Level)`
    - `WithWriter(io.Writer)`
    - `WithFormat(Format)` — `FormatConsole` or `FormatJSON`
    - `WithTimeFn(func() time.Time)` — override clock for tests
    - `WithEncoder(Encoder)` — custom structured encoder
    - `WithBufferSize(int)` — internal buffer hint for performance
- Key-value arguments (slog-style)
  - Calls accept alternating `"key", value` pairs: `Info(msg, "k1", v1, "k2", v2)`
  - Common value types: `string`, `int`, `int64`, `float64`, `bool`, `time.Time`, `time.Duration`, `error`, and any `fmt.Stringer`
- Global functions
  - `Init()` — initialize the default logger (stderr, info level)
  - `SetLevel(level slog.Level)` — set global level
  - `AddLogger(logger Logger)` — register additional loggers (file, loki, etc.)
  - `Debug(msg string, args ...any)`
  - `Info(msg string, args ...any)`
  - `Warn(msg string, args ...any)`
  - `Error(msg string, args ...any)`

## Configuration

### Level

```go
log := logger.New(logger.WithLevel(logger.DebugLevel))
```

Levels:
- `Debug` — verbose diagnostics
- `Info` — normal operational info
- `Warn` — unusual situations, not errors
- `Error` — failures that need attention

### Output

```go
log := logger.New(logger.WithWriter(os.Stdout))
// Or file
f, _ := os.OpenFile("app.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
log := logger.New(logger.WithWriter(f))
```

You can implement your own sink by providing an `io.Writer` that wraps batching, rotation, or network output.

### Format

```go
logger.WithFormat(logger.FormatConsole) // human readable
logger.WithFormat(logger.FormatJSON)    // structured JSON
```

Console format example:
```
INFO 2025-11-26T12:34:56Z service starting version=1.2.3 ts=2025-11-26T12:34:56Z
```

JSON format example:
```json
{"level":"info","ts":"2025-11-26T12:34:56Z","msg":"service starting","version":"1.2.3"}
```

### Defaults

If not specified:
- Level: `Info`
- Writer: `os.Stdout`
- Format: Console
- Time: `time.Now().UTC()`

## Contextual Logging

Use key-value pairs for request-scoped or component-scoped fields:

```go
logger.Info("token verified",
    "component", "auth",
    "version", "v2",
    "subject", "user-42",
)
```

You can thread this logger through your context or dependency injection rather than using globals.

## Error Logging

Use a standard `"error"` key to attach errors consistently:

```go
if err != nil {
    log.Error("failed to write",
        "error", err,
        "path", "/tmp/data",
    )
}
```

When using file or Loki outputs, errors should be logged under the `"error"` key by convention. Console output prints them as `error=...`.

## Structured Fields and Performance

- Prefer specific typed fields (`Int`, `Bool`, `Time`) for zero-alloc fast paths.
- `Any` may allocate due to JSON marshalling or string formatting.
- Reuse derived loggers via `With` to avoid repeatedly adding the same key-value pairs.

## Concurrency

- `Logger` is safe for concurrent use.
- Avoid frequent file rotation inside hot paths; use a writer that handles rotation outside the logger hot path.

## Log Rotation

Rotation is intentionally not built in to keep the logger small. Use:
- External tools (logrotate)
- A rotating `io.Writer` implementation from your environment
- Cloud-native sinks that handle retention and rotation

## Integration Patterns

- HTTP servers: create one root logger at startup, derive per-request loggers inside middleware with request ID and remote address.
- Workers: derive logger per job with job ID and queue name.
- Libraries: accept `*logger.Logger` as a dependency; avoid using global package-level loggers so consumers control configuration.

## Examples

### JSON with a file sink

```go
f, _ := os.OpenFile("app.json.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
log := logger.New(
    logger.WithWriter(f),
    logger.WithFormat(logger.FormatJSON),
    logger.WithLevel(logger.DebugLevel),
)

logger.Debug("starting batch", "count", 128)
logger.Info("completed", "ok", true)
```

### Component-scoped logger

```go
type Service struct {
    log *logger.Logger
}

func NewService() *Service {
    return &Service{}
}

func (s *Service) Run() {
    logger.Info("run begin")
    logger.Info("run end")
}
```

## Testing

- Inject a `bytes.Buffer` as the writer to capture output:
```go
buf := &bytes.Buffer{}
fileLog, _ := logger.NewFileLogger("test.log", logger.WithLevel(slog.LevelDebug))
logger.AddLogger(fileLog)
logger.Info("hello", "n", 1)
// Read and assert on the file or use a custom in-memory writer in your own implementation
```

- Override time function for deterministic timestamps:
```go
fixed := func() time.Time { return time.Date(2025, 11, 26, 12, 0, 0, 0, time.UTC) }
log := logger.New(logger.WithTimeFn(fixed))
```

- Validate level filtering:
```go
buf := &bytes.Buffer{}
log := logger.New(logger.WithWriter(buf), logger.WithLevel(logger.InfoLevel))
log.Debug("should not appear")
if buf.Len() != 0 { t.Fatal("unexpected debug output") }
```

## Guidelines

- Use `Info` for normal lifecycle events (start/stop), biz ops, and state transitions.
- Use `Debug` for details helpful during development or troubleshooting.
- Use `Warn` for recoverable issues that may warrant attention.
- Use `Error` for failures that require investigation.
- Keep messages short and descriptive; rely on structured fields for context.

## Migration

If migrating from `log`, `zap`, or `zerolog`:
- Map levels to the closest counterpart.
- Port structured fields to typed field builders.
- Replace global loggers with explicit `*Logger` dependencies to improve testability.

## Troubleshooting

- No output? Check the level; `Debug` logs are filtered when level is `Info`.
- Duplicate fields? Ensure `With(...)` isn’t applied multiple times in nested scopes.
- Performance issues? Switch to JSON, use typed fields, and avoid `Any` on hot paths.

## Security

- Avoid logging secrets, tokens, or personal data.
- Consider redaction at the field layer or provide a custom encoder that masks sensitive values.

## License

This project is licensed under the MIT License. See `LICENSE` for details.

## Contributing

- Open issues with reproducible examples
- Follow Go formatting and linting
- Write tests for new features and bug fixes
- Document new options and behaviors in this README

## Maintainers

- Code ownership and release process are tracked in the repository. Use issues and PRs for coordination.

## Changelog

See `CHANGELOG.md` for notable updates per release.
