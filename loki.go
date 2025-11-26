package logger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/frauelster/errorx"
)

var (
	ErrLokiHTTP     = errorx.Define("logger:loki_http", "Error sending logs to Loki")
	ErrLokiSetup    = errorx.Define("logger:loki_setup", "Error setting up Loki logger")
	ErrLokiMarshal  = errorx.Define("logger:loki_marshal", "Error marshaling logs for Loki")
	ErrLokiShutdown = errorx.Define("logger:loki_shutdown", "Error during Loki logger shutdown")
)

var _ Logger = (*LokiLogger)(nil)

type LokiLogger struct {
	level  slog.Level
	config LokiConfig

	// Batching
	batch   []LokiLogEntry
	batchMu sync.Mutex

	// Background processing
	ticker *time.Ticker
	done   chan struct{}
	wg     sync.WaitGroup

	// HTTP client
	httpClient *http.Client
}

type LokiConfig struct {
	URL           string            // Loki push API URL (e.g., "http://localhost:3100/loki/api/v1/push")
	Labels        map[string]string // Static labels to attach to all logs
	BatchSize     int               // Number of logs to batch before sending
	FlushInterval time.Duration     // How often to flush batched logs
	HTTPTimeout   time.Duration     // HTTP request timeout
	MaxRetries    int               // Number of retry attempts for failed requests
	RetryInterval time.Duration     // Delay between retry attempts
}

type LokiLogEntry struct {
	Timestamp time.Time      `json:"-"`
	Level     slog.Level     `json:"level"`
	Message   string         `json:"message"`
	Data      map[string]any `json:"data,omitempty"`
}

type LokiPushRequest struct {
	Streams []LokiStream `json:"streams"`
}

type LokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

type LokiLoggerOption func(*LokiLogger)

func WithLokiLevel(level slog.Level) LokiLoggerOption {
	return func(logger *LokiLogger) { logger.level = level }
}

func WithLokiConfig(config LokiConfig) LokiLoggerOption {
	return func(logger *LokiLogger) { logger.config = config }
}

func WithLokiBatchSize(size int) LokiLoggerOption {
	return func(logger *LokiLogger) { logger.config.BatchSize = size }
}

func WithLokiFlushInterval(interval time.Duration) LokiLoggerOption {
	return func(logger *LokiLogger) { logger.config.FlushInterval = interval }
}

func WithLokiLabels(labels map[string]string) LokiLoggerOption {
	return func(logger *LokiLogger) { logger.config.Labels = labels }
}

func NewLokiLogger(url string, options ...LokiLoggerOption) (*LokiLogger, error) {
	if url == "" {
		return nil, ErrLokiSetup.WithMessage("Loki URL cannot be empty").WithOrigin()
	}

	logger := &LokiLogger{
		level: slog.LevelInfo,
		config: LokiConfig{
			URL:           strings.TrimSuffix(url, "/") + "/loki/api/v1/push",
			Labels:        make(map[string]string),
			BatchSize:     100,
			FlushInterval: 5 * time.Second,
			HTTPTimeout:   10 * time.Second,
			MaxRetries:    3,
			RetryInterval: time.Second,
		},
		batch: make([]LokiLogEntry, 0),
		done:  make(chan struct{}),
	}

	// Apply options
	for _, option := range options {
		option(logger)
	}

	// Set up HTTP client
	logger.httpClient = &http.Client{
		Timeout: logger.config.HTTPTimeout,
	}

	// Validate batch size
	if logger.config.BatchSize <= 0 {
		logger.config.BatchSize = 100
	}

	// Start background flusher
	logger.startBackgroundFlusher()

	return logger, nil
}

func (ll *LokiLogger) startBackgroundFlusher() {
	ll.ticker = time.NewTicker(ll.config.FlushInterval)

	ll.wg.Go(func() {
		for {
			select {
			case <-ll.ticker.C:
				ll.flush()
			case <-ll.done:
				// Final flush before shutdown
				ll.flush()
				return
			}
		}
	})
}

func (ll *LokiLogger) log(level slog.Level, msg string, args ...any) {
	if level < ll.level {
		return
	}

	// Parse args into data map
	var data map[string]any
	if len(args) > 0 {
		data = make(map[string]any)
		for i := 0; i < len(args)-1; i += 2 {
			key := fmt.Sprintf("%v", args[i])
			data[key] = args[i+1]
		}
		if len(args)%2 == 1 {
			data["_extra"] = args[len(args)-1]
		}
	}

	entry := LokiLogEntry{
		Timestamp: time.Now(),
		Level:     level,
		Message:   msg,
		Data:      data,
	}

	ll.addToBatch(entry)
}

func (ll *LokiLogger) Debug(msg string, args ...any) { ll.log(slog.LevelDebug, msg, args...) }
func (ll *LokiLogger) Info(msg string, args ...any)  { ll.log(slog.LevelInfo, msg, args...) }
func (ll *LokiLogger) Warn(msg string, args ...any)  { ll.log(slog.LevelWarn, msg, args...) }
func (ll *LokiLogger) Error(msg string, args ...any) { ll.log(slog.LevelError, msg, args...) }

func (ll *LokiLogger) addToBatch(entry LokiLogEntry) {
	ll.batchMu.Lock()
	defer ll.batchMu.Unlock()

	ll.batch = append(ll.batch, entry)

	// Flush immediately if batch is full
	if len(ll.batch) >= ll.config.BatchSize {
		ll.flushBatch()
	}
}

func (ll *LokiLogger) flush() {
	ll.batchMu.Lock()
	defer ll.batchMu.Unlock()
	ll.flushBatch()
}

// flushBatch sends the current batch to Loki (must be called with batchMu held)
func (ll *LokiLogger) flushBatch() {
	if len(ll.batch) == 0 {
		return
	}

	// Copy batch and reset
	batchCopy := make([]LokiLogEntry, len(ll.batch))
	copy(batchCopy, ll.batch)
	ll.batch = ll.batch[:0]

	// Send asynchronously to avoid blocking
	go ll.sendBatch(batchCopy)
}

func (ll *LokiLogger) sendBatch(batch []LokiLogEntry) {
	if len(batch) == 0 {
		return
	}

	pushRequest := ll.createPushRequest(batch)

	// Retry logic
	for attempt := 0; attempt <= ll.config.MaxRetries; attempt++ {
		if err := ll.sendPushRequest(pushRequest); err != nil {
			if attempt == ll.config.MaxRetries {
				slog.Error("Failed to send logs to Loki after all retries", "error", err, "batch_size", len(batch), "attempts", attempt+1)
				return
			}

			slog.Warn("Failed to send logs to Loki, retrying", "error", err, "attempt", attempt+1, "batch_size", len(batch))

			time.Sleep(ll.config.RetryInterval * time.Duration(attempt+1))
			continue
		}

		// Success
		slog.Debug("Successfully sent batch to Loki", "batch_size", len(batch))
		return
	}
}

func (ll *LokiLogger) createPushRequest(batch []LokiLogEntry) LokiPushRequest {
	// Group entries by labels (for now, all entries use the same static labels)
	stream := LokiStream{
		Stream: ll.config.Labels,
		Values: make([][]string, len(batch)),
	}

	for i, entry := range batch {
		// Create the log line in JSON format
		logLine := ll.formatLogEntry(entry)

		// Loki expects [timestamp_ns, log_line]
		timestampNs := strconv.FormatInt(entry.Timestamp.UnixNano(), 10)
		stream.Values[i] = []string{timestampNs, logLine}
	}

	return LokiPushRequest{
		Streams: []LokiStream{stream},
	}
}

func (ll *LokiLogger) formatLogEntry(entry LokiLogEntry) string {
	jsonBytes, err := json.Marshal(entry)
	if err != nil {
		slog.Error("Failed to marshal log entry", "error", err)
		// Return a basic log line as fallback
		return fmt.Sprintf(`{"timestamp":"%s","level":"%s","message":"%s","error":"failed_to_marshal"}`,
			entry.Timestamp.Format(time.RFC3339Nano), entry.Level.String(), entry.Message)
	}

	return string(jsonBytes)
}

func (ll *LokiLogger) sendPushRequest(pushRequest LokiPushRequest) error {
	jsonData, err := json.Marshal(pushRequest)
	if err != nil {
		return ErrLokiMarshal.WithMessage("Failed to marshal push request").WithOrigin().WithCause(err)
	}

	req, err := http.NewRequest("POST", ll.config.URL, bytes.NewBuffer(jsonData))
	if err != nil {
		return ErrLokiHTTP.WithMessage("Failed to create HTTP request").WithOrigin().WithCause(err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := ll.httpClient.Do(req)
	if err != nil {
		return ErrLokiHTTP.WithMessage("Failed to send HTTP request").WithOrigin().WithCause(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			return ErrLokiHTTP.WithMessage("Failed to read HTTP response").WithOrigin().WithCause(err)
		}

		return ErrLokiHTTP.WithMessage("Loki returned non-success status").
			WithOrigin().
			WithValues(map[string]any{
				"status_code": resp.StatusCode,
				"status":      resp.Status,
				"body":        string(respBody),
			})
	}

	return nil
}

// SetLevel updates the logging level
func (ll *LokiLogger) SetLevel(level slog.Level) {
	ll.batchMu.Lock()
	defer ll.batchMu.Unlock()
	ll.level = level
}

// Close gracefully shuts down the logger, flushing any remaining logs
func (ll *LokiLogger) Close() error {
	// Signal shutdown
	close(ll.done)

	// Stop ticker
	if ll.ticker != nil {
		ll.ticker.Stop()
	}

	// Wait for background goroutine to finish
	ll.wg.Wait()

	return nil
}

// Flush manually flushes any pending logs
func (ll *LokiLogger) Flush() {
	ll.flush()
}

// GetBatchSize returns current batch size for monitoring
func (ll *LokiLogger) GetBatchSize() int {
	ll.batchMu.Lock()
	defer ll.batchMu.Unlock()
	return len(ll.batch)
}
