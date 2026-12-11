# contentblob

Content-addressed compaction for JSON documents. A turn's durable state repeats itself: every saved step carries the system prompt, the tool descriptions and the whole message history so far. `Compact` moves each long string and each long run of array elements into a blob keyed by its SHA-256 and leaves a short reference in the document. `Expand` puts the exact bytes back. The package also has an in-memory LRU cache for blobs and a go-workflows payload converter built on both. It does not store blobs itself: callers pass a `Store` or a `FetchFunc`. It is not general compression and it never changes a document's bytes: `Expand(Compact(x))` returns `x` byte for byte.

## Where it sits

Import path: `github.com/psyb0t/peen/internal/pkg/contentblob`.

Importers outside tests:

- `internal/pkg/db`: `contentblobs.go` implements `Store` on the `content_blobs` table (`ContentBlobStore`), validates every stored blob with `ValidBlob`, and registers a gorm query callback that expands compacted columns of `Execution`, `ExecutionActivity` and `ModelCall` rows after every read. `workflowstorage.go` builds a `Converter` for the in-process workflow backend. `db.go` carries the `Store` in its config.
- `internal/pkg/session`: `contentblobs.go` compacts those columns on write with `Compact` inside the caller's transaction (`compactColumn`) and exposes `PutContentBlobs` and `GetContentBlobs`. `messageimages.go` uses `Hash` for image blobs.
- `internal/pkg/worker/protocol`: `workflowbackend.go` builds a `Converter` in the worker over a `Store` that calls the controller (`contentBlob.put` and `contentBlob.get` in `methods.go`, `store.go`, `controller.go`).

It imports nothing else from Peen. It uses `github.com/psyb0t/go-workflows` for the converter interface and payload type.

## How it works

### The compacted form

A compacted document is the original with parts replaced by references, wrapped in an envelope:

```
{"<peen-blobs>":<document with references>}
```

A reference is `{"<peen-blob>":"<64 hex characters>"}`. The marker keys spell `<peen-blobs>` and `<peen-blob>` with uppercase hex in their `\u` escapes. Go's JSON encoder writes lowercase hex, so a document Peen encoded cannot contain those bytes by accident.

### Compact

`Compact(raw)` returns `raw` unchanged with no blobs when it is shorter than `MinBlobBytes` (512), contains the marker text, is not valid JSON, or has nothing long enough to move. Otherwise a hand-written scanner walks the document without decoding it, so whitespace, key order and escapes are copied as they are:

- A string value whose literal, quotes included, is at least 512 bytes becomes a reference. Object keys always stay inline.
- An array's elements are compacted first. Then `foldRuns` cuts them into runs: a run ends after an element whose compacted bytes hash to a first byte divisible by 8, or after 64 elements. A closed run of at least 512 bytes becomes one reference. The last, open run stays inline because a later append may extend it. Folding repeats on the result, up to 16 levels, so references to runs are themselves grouped into runs.

Boundaries depend on content, never on position. An array that only gained elements at its end yields the same runs as before plus new ones, which is what keeps a growing message history cheap.

Each distinct blob is returned once. The data of a run blob is the elements and the separators between them, without the surrounding brackets.

### Expand

`Expand(raw, fetch)` returns `raw` unchanged when `IsCompacted` is false. Otherwise it strips the envelope and, for up to `maxExpandDepth` (32) rounds, collects the distinct hashes in the body, fetches them in one call, fails with `commerr.ErrNotFound` if any is missing, and splices each reference with its bytes. Blobs may hold references, so the next round expands those. A document that still has references after the 32nd round is refused, and `Compact` leaves a run inline instead of storing it when the stored run would need more rounds than that. A compacted document with no reference at all is an error.

`ValidBlob(hash, data)` is true when the data is not empty, hashes to `hash`, and is valid JSON once wrapped in `[` and `]`, which accepts one value or a comma-separated run of elements.

### Cache and converter

`Cache` is a mutex-guarded LRU bounded by total blob bytes. A blob larger than the whole budget is not kept. `CachedFetch(cache, load)` answers from the cache, loads the rest, drops any loaded blob that fails `ValidBlob`, and caches the rest. `Expand` trusts its fetcher, so `CachedFetch` is where blob bytes are checked, once per blob.

`Converter` implements the go-workflows `converter.Converter`. `To` marshals a value, compacts it, stores the blobs that are not in its cache with `Store.PutContentBlobs`, caches them, and returns the compacted payload. `From` expands through `CachedFetch` and unmarshals. The converter interface carries no context, so each store call runs under its own one minute timeout. Each converter owns a 64 MiB cache.

## Main types and functions

- `MinBlobBytes`: the shortest part that is moved out.
- `Blob`: a hash and the exact bytes it stands for.
- `FetchFunc`: returns the data for requested hashes and leaves out the ones it cannot find.
- `Compact(raw) ([]byte, []Blob)`, `Expand(raw, fetch) ([]byte, error)`.
- `IsCompacted(raw) bool`: true when `raw` starts with the envelope prefix and ends with `}`.
- `References(raw) []string`: the distinct hashes a compacted document names directly, in first-use order.
- `ValidBlob(hash, data) bool`, `Hash(data) string`.
- `Cache`, `NewCache(budget)`, `Get`, `Contains`, `Add`, and `CachedFetch(cache, load)`.
- `Store`: `PutContentBlobs` and `GetContentBlobs`. Putting a stored blob again must be a no-op.
- `Converter`, `NewConverter(store)`, `To`, `From`, and `DefaultCacheBytes`.
- `compactor` (unexported): the scanner. `value`, `object` and `array` copy bytes and compact member values. `foldRuns` and `runBoundary` decide the runs. `reference` records a blob once and returns its reference.
- `nextReference`, `referencesIn`, `splice` (unexported): find and replace references by byte search, not by parsing.

## Files

| File | What is in it |
| --- | --- |
| `contentblob.go` | The package comment, the markers, `Compact`, `Expand`, `IsCompacted`, `References`, `ValidBlob`, `Hash`, and the scanner. |
| `cache.go` | `Cache` and `CachedFetch`. |
| `converter.go` | `Store`, `Converter`, and the cache size and store timeout. |
| `contentblob_test.go` | Byte-for-byte round trips, whitespace and nesting, repeated parts, documents left alone, missing and forged blobs, nested references, blob validation, and the size of a growing history. |
| `converter_test.go` | Converter round trips, plain payloads, store and read counts, store failures, forged store data, cache eviction, and `CachedFetch`. |

## Rules for changing it

- The round trip must stay byte for byte. Callers compare stored JSON with freshly encoded JSON, so a change that reorders keys, re-escapes text or normalizes whitespace breaks them. `roundTrip` in `contentblob_test.go` asserts equality on the raw bytes.
- The markers, the envelope, the reference shape, `MinBlobBytes`, `runBoundaryModulus` and `maxRunElements` define a stored format. Rows written by an older build must still expand, and changing a run parameter makes every later write of an existing history miss the blobs already stored. Treat any of them as a data migration.
- Run boundaries must depend only on element content. A boundary that depends on position or on the array's length defeats the sharing that `TestCompactKeepsAGrowingHistoryCopyBounded` measures.
- Blobs are immutable and are never deleted. `Converter.To` skips the store for any blob in its cache, and the caches in `internal/pkg/db` live as long as the database handle. Adding blob deletion or garbage collection requires changing those first.
- `Expand` does not verify blob bytes. Every fetcher that reads from storage or from a worker must go through `CachedFetch` or call `ValidBlob` itself. The controller accepts blobs from workers, which run agent-chosen code, and `ContentBlobStore.PutContentBlobs` refuses any blob that fails `ValidBlob`, so a worker cannot store text under a hash it does not own.
- A cached slice is shared between callers. Never modify the bytes a `Cache` or a `FetchFunc` returns.
- The blob table is shared by all sessions and a hash is the only key. Do not add a way to list or search blobs. See `.agents/rule-details/security.md` for the worker boundary and `.agents/rule-details/database.md` for the table.
- `make test-unit` runs the tests. The callers' behavior is covered by `internal/pkg/db/contentblobs_test.go`, `internal/pkg/session/contentblobs_test.go` and `internal/pkg/worker/protocol/contentblob_test.go`.
