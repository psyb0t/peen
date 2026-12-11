package session

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strconv"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
)

// snapshotFieldSeparator ends the length prefix of a hashed field.
const snapshotFieldSeparator = ":"

// PromptSnapshotHash is the key a prompt snapshot is stored under: the
// SHA-256 of the prompt, in hex.
func PromptSnapshotHash(effectivePrompt string) string {
	digest := sha256.Sum256([]byte(effectivePrompt))

	return hex.EncodeToString(digest[:])
}

// ContextSnapshotHash is the key a context snapshot is stored under: the
// SHA-256 of its manifest and its resolved content. Each field is length
// prefixed, so no two different pairs share a key.
func ContextSnapshotHash(manifestJSON, resolvedContent string) string {
	digest := sha256.New()

	for _, field := range []string{manifestJSON, resolvedContent} {
		digest.Write([]byte(strconv.Itoa(len(field)) + snapshotFieldSeparator))
		digest.Write([]byte(field))
	}

	return hex.EncodeToString(digest.Sum(nil))
}

// assertSnapshotHash refuses a snapshot whose key is not the hash of its
// content. Snapshots are shared by key across sessions and the first write
// wins, so an unchecked key would let one writer decide another session's
// stored text.
func assertSnapshotHash(kind, claimed, computed string) error {
	if subtle.ConstantTimeCompare([]byte(claimed), []byte(computed)) == 1 {
		return nil
	}

	return ctxerrors.Wrapf(
		commerr.ErrValidationFailed,
		"%s snapshot hash does not match its content",
		kind,
	)
}
