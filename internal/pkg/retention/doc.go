// Package retention keeps Peen's SQLite files from growing without limit.
//
// It prunes the step data of old terminal executions, rewrites older rows
// into the current compact form, deletes content blobs nothing references,
// and returns free pages to the file system. A Runner runs those steps in
// bounded batches on a timer inside the controller or an embedding program.
// See README.md.
package retention
