package retention

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/psyb0t/ctxscope"
)

const (
	// autoVacuumIncremental is PRAGMA auto_vacuum's value for incremental
	// mode: freed pages wait on a free list until incremental_vacuum.
	autoVacuumIncremental = 2

	pragmaAutoVacuum     = "PRAGMA auto_vacuum"
	pragmaFreelistCount  = "PRAGMA freelist_count"
	pragmaSetIncremental = "PRAGMA auto_vacuum = INCREMENTAL"
	pragmaCheckpoint     = "PRAGMA wal_checkpoint(TRUNCATE)"
	statementVacuum      = "VACUUM"
)

// IncrementalVacuum returns up to maxPages free pages of database to the
// operating system and reports how many it released. It only does anything on
// a file whose auto_vacuum mode is incremental: a file Peen created with this
// release or later, or one that ConvertToIncrementalVacuum has converted. On
// another file it releases nothing.
//
// One call holds the write lock while it moves at most maxPages pages, so the
// bound is also a bound on how long a writer waits. Call it again for more.
func IncrementalVacuum(
	ctx context.Context,
	database *sql.DB,
	maxPages int,
) (int, error) {
	if database == nil {
		return 0, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet, "vacuum database")
	}

	if maxPages <= 0 {
		return 0, ctxerrors.Wrap(
			commerr.ErrInvalidArgument, "vacuum page count must be positive")
	}

	conn, err := database.Conn(ctx)
	if err != nil {
		return 0, ctxerrors.Wrap(err, "take a vacuum connection")
	}

	defer closeConn(ctx, conn)

	before, err := pragmaInt(ctx, conn, pragmaFreelistCount)
	if err != nil {
		return 0, err
	}

	if before == 0 {
		return 0, nil
	}

	if _, err := conn.ExecContext(ctx,
		fmt.Sprintf("PRAGMA incremental_vacuum(%d)", maxPages)); err != nil {
		return 0, ctxerrors.Wrap(err, "run incremental vacuum")
	}

	after, err := pragmaInt(ctx, conn, pragmaFreelistCount)
	if err != nil {
		return 0, err
	}

	return before - after, nil
}

// ConvertToIncrementalVacuum switches an existing file to incremental
// auto_vacuum with one full VACUUM, and reports whether it did. A file
// that already uses incremental mode is left alone.
//
// VACUUM rebuilds the whole file, so it needs free disk space about equal to
// the database's size for the rebuilt copy, plus the write-ahead log it fills
// while it commits, and it holds the write lock for the whole rebuild: every
// writer on the connection pool waits, and writers in other connections fail
// with a busy error once their busy timeout ends. Readers keep reading the
// pre-rebuild snapshot. It finishes with a checkpoint that truncates the log.
func ConvertToIncrementalVacuum(
	ctx context.Context,
	database *sql.DB,
) (bool, error) {
	if database == nil {
		return false, ctxerrors.Wrap(
			commerr.ErrRequiredFieldNotSet, "vacuum database")
	}

	conn, err := database.Conn(ctx)
	if err != nil {
		return false, ctxerrors.Wrap(err, "take a vacuum connection")
	}

	defer closeConn(ctx, conn)

	mode, err := pragmaInt(ctx, conn, pragmaAutoVacuum)
	if err != nil {
		return false, err
	}

	if mode == autoVacuumIncremental {
		return false, nil
	}

	if _, err := conn.ExecContext(ctx, pragmaSetIncremental); err != nil {
		return false, ctxerrors.Wrap(err, "set incremental auto vacuum")
	}

	if _, err := conn.ExecContext(ctx, statementVacuum); err != nil {
		return false, ctxerrors.Wrap(err, "vacuum the database")
	}

	// The checkpoint only returns log space. A failure leaves the converted
	// file as it is, so it is logged and not an error of the conversion.
	var busy, logFrames, checkpointed int

	err = conn.QueryRowContext(ctx, pragmaCheckpoint).
		Scan(&busy, &logFrames, &checkpointed)
	if err != nil {
		ctxscope.GetLogger(ctx).Warn("checkpoint after vacuum failed",
			"reason", "vacuum_checkpoint_failed", "err", err)
	}

	return true, nil
}

func closeConn(ctx context.Context, conn *sql.Conn) {
	if err := conn.Close(); err != nil {
		ctxscope.GetLogger(ctx).Warn("close vacuum connection",
			"reason", "vacuum_connection_close_failed", "err", err)
	}
}

func pragmaInt(
	ctx context.Context,
	conn *sql.Conn,
	pragma string,
) (int, error) {
	var value int
	if err := conn.QueryRowContext(ctx, pragma).Scan(&value); err != nil {
		return 0, ctxerrors.Wrapf(err, "read %s", pragma)
	}

	return value, nil
}
