package retention

import (
	"context"
	"database/sql"
	"os"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
)

const walFileSuffix = "-wal"

// ConvertTarget is one database file ConvertOnStart converts.
type ConvertTarget struct {
	// Name labels the file in logs and errors.
	Name string
	// Path is the database file, for the size the log reports.
	Path string
	// Database is the writer connection pool of that file.
	Database *sql.DB
}

// ConvertOnStart converts every target that is not yet in incremental
// auto_vacuum mode with one full VACUUM, in order, logging each file's size
// before and after. It stops at the first failure and returns it, so the
// caller can refuse to start. A failed VACUUM leaves its file as it was.
func ConvertOnStart(ctx context.Context, targets []ConvertTarget) error {
	logger := ctxscope.GetLogger(ctx)

	for _, target := range targets {
		before := fileBytes(target.Path)

		logger.Info("checking auto vacuum mode",
			"database", target.Name, "bytes", before)

		converted, err := ConvertToIncrementalVacuum(ctx, target.Database)
		if err != nil {
			return ctxerrors.Wrapf(err,
				"PEEN_VACUUM_ON_START: converting %s.db failed and the "+
					"file is unchanged; the conversion needs free disk "+
					"space of about twice the file size",
				target.Name)
		}

		if !converted {
			logger.Info("database already uses incremental auto vacuum",
				"database", target.Name, "bytes", before)

			continue
		}

		logger.Info("converted database to incremental auto vacuum",
			"database", target.Name,
			"bytes_before", before,
			"bytes_after", fileBytes(target.Path))
	}

	return nil
}

// fileBytes is the size of a database file and its write-ahead log, or zero
// for a file that cannot be read.
func fileBytes(path string) int64 {
	var total int64

	for _, name := range []string{path, path + walFileSuffix} {
		info, err := os.Stat(name)
		if err != nil {
			continue
		}

		total += info.Size()
	}

	return total
}
