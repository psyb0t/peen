// Package auditlog adds a durable JSON sink beside the process logger.
package auditlog

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/gonfiguration"
	"github.com/psyb0t/slogging/slogconf"
)

const (
	defaultDirectory    = "logs"
	defaultRetention    = 14 * retentionDay
	retentionDay        = 24 * time.Hour
	dailyFilenameLayout = "20060102-150405.log"
	directoryMode       = 0o700
	fileMode            = 0o600
)

// Config controls the private rolling audit-log sink.
//
// The default directory sits under the controller's state directory, never
// under PEEN_CONFIG_DIR. Audit records carry session identifiers, harness
// digests, and tool outcomes, and PEEN_CONFIG_DIR is mounted into every Docker
// worker, so an audit directory there would be readable by every session.
//
// Retention is a Go duration and must be a positive whole number of days
// because files are per UTC day.
type Config struct {
	StateDirectory string        `env:"PEEN_STATE_DIR"`
	Directory      string        `env:"PEEN_LOG_DIRECTORY"`
	Retention      time.Duration `default:"336h"           env:"PEEN_LOG_RETENTION"` //nolint:lll // Immutable env tag.
}

// Configure reads audit-log settings and adds the durable sink beside stdout.
func Configure() error {
	config := Config{}
	if err := gonfiguration.Parse(&config); err != nil {
		return ctxerrors.Wrap(err, "parse audit log configuration")
	}

	return ConfigureWith(config)
}

// ConfigureWith validates config and adds the daily sink to slog's fan-out.
func ConfigureWith(config Config) error {
	handler, err := NewDailyHandler(config)
	if err != nil {
		return err
	}

	slogconf.AddSink(handler)

	return nil
}

// DailyHandler writes JSON records to one UTC-day file and retains recent days.
type DailyHandler struct {
	state *dailyState
	// derivations holds the WithAttrs and WithGroup calls in the order they
	// were made, because an attribute added before a group stays outside it.
	derivations []derivation
}

// derivation is one WithAttrs call (attrs) or one WithGroup call (group).
type derivation struct {
	attrs []slog.Attr
	group string
}

type dailyState struct {
	mu        sync.Mutex
	directory string
	retention time.Duration
	file      *os.File
	day       time.Time
	// remove deletes an expired file. Tests replace it.
	remove func(path string) error
}

// NewDailyHandler creates today's file immediately so startup failures are
// detected before the application accepts work.
func NewDailyHandler(config Config) (*DailyHandler, error) {
	return newDailyHandler(config, os.Remove)
}

func newDailyHandler(
	config Config,
	remove func(path string) error,
) (*DailyHandler, error) {
	config = config.withDefaults()
	if err := config.validate(); err != nil {
		return nil, err
	}

	handler := &DailyHandler{state: &dailyState{
		directory: filepath.Clean(config.Directory),
		retention: config.Retention,
		remove:    remove,
	}}

	rotated, err := handler.state.rotate(time.Now().UTC())
	if err != nil {
		return nil, err
	}

	if pruneErr := handler.state.pruneAfter(rotated); pruneErr != nil {
		// Startup reports the failure, and must not leave the file open.
		return nil, errors.Join(pruneErr, handler.Close())
	}

	return handler, nil
}

// Enabled keeps the file trace at debug even when stdout is less verbose.
func (h *DailyHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelDebug
}

// Handle writes a structured record to the file for the record's UTC day.
func (h *DailyHandler) Handle(ctx context.Context, record slog.Record) error {
	when := record.Time.UTC()
	if when.IsZero() {
		when = time.Now().UTC()
	}

	h.state.mu.Lock()
	defer h.state.mu.Unlock()

	// A prune failure must not cost the record that triggered the rotation,
	// so it is reported after the record is written.
	rotated, err := h.state.rotate(when)
	if err != nil {
		return err
	}

	pruneErr := h.state.pruneAfter(rotated)

	var writer slog.Handler = slog.NewJSONHandler(
		h.state.file,
		&slog.HandlerOptions{
			AddSource: true,
			Level:     slog.LevelDebug,
		},
	)
	for _, derived := range h.derivations {
		if derived.group != "" {
			writer = writer.WithGroup(derived.group)

			continue
		}

		writer = writer.WithAttrs(derived.attrs)
	}

	if err := writer.Handle(ctx, record); err != nil {
		return ctxerrors.Wrap(err, "write audit log record")
	}

	return pruneErr
}

// WithAttrs returns a derived handler with the attributes on each record.
func (h *DailyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	derived := *h
	derived.derivations = append(
		append([]derivation(nil), h.derivations...),
		derivation{attrs: attrs},
	)

	return &derived
}

// WithGroup returns a derived handler with the group on each record.
func (h *DailyHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	derived := *h
	derived.derivations = append(
		append([]derivation(nil), h.derivations...),
		derivation{group: name},
	)

	return &derived
}

// Close releases the active file. It is intended for tests and controlled exit.
func (h *DailyHandler) Close() error {
	h.state.mu.Lock()
	defer h.state.mu.Unlock()

	if h.state.file == nil {
		return nil
	}

	err := h.state.file.Close()
	h.state.file = nil

	if err != nil {
		return ctxerrors.Wrap(err, "close audit log file")
	}

	return nil
}

func (c Config) withDefaults() Config {
	if strings.TrimSpace(c.Directory) == "" &&
		strings.TrimSpace(c.StateDirectory) != "" {
		c.Directory = filepath.Join(c.StateDirectory, defaultDirectory)
	}

	if c.Retention == 0 {
		c.Retention = defaultRetention
	}

	return c
}

func (c Config) validate() error {
	if strings.TrimSpace(c.Directory) == "" {
		return ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"audit log directory is required",
		)
	}

	if c.Retention <= 0 || c.Retention%retentionDay != 0 {
		return ctxerrors.Wrapf(
			commerr.ErrValidationFailed,
			"PEEN_LOG_RETENTION must be a positive whole number of days "+
				"(a multiple of 24h), got %s",
			c.Retention,
		)
	}

	return nil
}

// rotate switches to the file for the day when it is not open yet, and
// reports whether it did. Pruning is the caller's separate step, so a prune
// failure cannot take the record that triggered the rotation with it.
func (s *dailyState) rotate(when time.Time) (bool, error) {
	day := utcDay(when)
	if s.file != nil && s.day.Equal(day) {
		return false, nil
	}

	if mkdirErr := os.MkdirAll(s.directory, directoryMode); mkdirErr != nil {
		return false, ctxerrors.Wrap(mkdirErr, "create audit log directory")
	}

	path := filepath.Join(s.directory, day.Format(dailyFilenameLayout))
	if validateErr := validateLogPath(path); validateErr != nil {
		return false, validateErr
	}

	file, err := openLogFile(path)
	if err != nil {
		return false, err
	}

	previous := s.file
	s.file = file
	s.day = day

	if previous != nil {
		if closeErr := previous.Close(); closeErr != nil {
			return false, ctxerrors.Wrap(
				closeErr,
				"close rotated audit log file",
			)
		}
	}

	return true, nil
}

// openLogFile opens path for append without following a symlink, then checks
// the opened descriptor is a regular file. The check on the path alone leaves
// a window between the check and the open.
func openLogFile(path string) (*os.File, error) {
	file, err := os.OpenFile(
		path,
		os.O_APPEND|os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW,
		fileMode,
	)
	if err != nil {
		return nil, ctxerrors.Wrap(err, "open audit log file")
	}

	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(
			ctxerrors.Wrap(err, "inspect audit log file"),
			file.Close(),
		)
	}

	if !info.Mode().IsRegular() {
		return nil, errors.Join(
			ctxerrors.Wrap(
				commerr.ErrValidationFailed,
				"audit log path is not a regular file",
			),
			file.Close(),
		)
	}

	return file, nil
}

func validateLogPath(path string) error {
	info, err := os.Lstat(path)

	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return ctxerrors.Wrap(err, "inspect audit log path")
	}

	if !info.Mode().IsRegular() {
		return ctxerrors.Wrap(
			commerr.ErrValidationFailed,
			"audit log path is not a regular file",
		)
	}

	return nil
}

// pruneAfter prunes the files the open day no longer retains when the
// rotation just switched to it.
func (s *dailyState) pruneAfter(rotated bool) error {
	if !rotated {
		return nil
	}

	return s.prune(s.day)
}

func (s *dailyState) prune(day time.Time) error {
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return ctxerrors.Wrap(err, "read audit log directory")
	}

	retentionDays := int(s.retention / retentionDay)
	firstRetained := day.AddDate(0, 0, -(retentionDays - 1))

	var failures []error

	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			continue
		}

		fileDay, parseErr := time.Parse(dailyFilenameLayout, entry.Name())
		if parseErr != nil || !fileDay.Before(firstRetained) {
			continue
		}

		path := filepath.Join(s.directory, entry.Name())
		if removeErr := s.remove(path); removeErr != nil {
			failures = append(
				failures,
				ctxerrors.Wrap(removeErr, "remove expired audit log"),
			)
		}
	}

	return errors.Join(failures...)
}

func utcDay(value time.Time) time.Time {
	utc := value.UTC()

	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
}
