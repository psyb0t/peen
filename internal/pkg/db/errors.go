package db

import "errors"

// errMetricsFileUnusable marks a metrics.db that exists but cannot be migrated
// or fails its integrity check. The file is disposable, so it is replaced.
var errMetricsFileUnusable = errors.New("metrics sqlite file is unusable")
