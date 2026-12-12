// Package db opens Peen's SQLite database and applies its embedded migrations.
// Business code builds the typed gorm/gen repositories from the handle's GORM
// database and uses them rather than a raw database handle.
package db

import (
	"database/sql"
	"errors"
	"time"

	"github.com/psyb0t/peen/internal/pkg/contentblob"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"gorm.io/gorm"
)

// Config identifies the private directory and SQLite connection behavior.
type Config struct {
	Directory   string
	InMemory    bool
	BusyTimeout time.Duration
	Metrics     *metrics.Metrics
	// ContentBlobs, when set, makes workflow storage compact the payloads it
	// encodes into this blob store. Peen's runtime always sets it.
	ContentBlobs contentblob.Store
	// Clock stamps the blobs the handle writes, so a sweep can tell the
	// recent ones. It defaults to time.Now and exists for tests.
	Clock func() time.Time
}

// Handle owns an open SQLite connection and its GORM database.
type Handle struct {
	GormDB *gorm.DB
	sqlDB  *sql.DB
	readDB *sql.DB
	// blobWrites tracks the blobs written through GormDB.
	blobWrites *blobWrites
	// Workflows shares the handle's lifetime when runtime assembly opens it.
	Workflows *WorkflowStorage
}

// Close releases the database resources held by the handle.
func (h *Handle) Close() error {
	if h == nil {
		return nil
	}

	workflowErr := h.Workflows.Close()
	if h.sqlDB == nil {
		return workflowErr
	}

	var readErr error
	if h.readDB != nil {
		readErr = closeSQLDB(h.readDB)
	}

	return errors.Join(workflowErr, readErr, closeSQLDB(h.sqlDB))
}

// SQLDB exposes the infrastructure connection for migration and integrity
// verification. Request-path code must use generated repositories instead.
func (h *Handle) SQLDB() *sql.DB {
	if h == nil {
		return nil
	}

	return h.sqlDB
}
