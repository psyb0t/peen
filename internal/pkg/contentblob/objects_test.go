package contentblob

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/psyb0t/ctxerrors/commerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortFields returns count members of short string values, each far under
// MinBlobBytes, so no member is moved out on its own.
func shortFields(count int) string {
	members := make([]string, 0, count)
	for index := range count {
		members = append(members,
			fmt.Sprintf(`"key%03d":"value number %03d"`, index, index))
	}

	return strings.Join(members, ",")
}

func blobData(blobs []Blob) []string {
	data := make([]string, 0, len(blobs))
	for _, blob := range blobs {
		data = append(data, string(blob.Data))
	}

	return data
}

// An object of short values has no string or array to move, and used to stay
// whole however long it was.
func TestCompactMovesALongObjectWithNothingElseLong(t *testing.T) {
	t.Parallel()

	raw := []byte(`{` + shortFields(30) + `}`)
	require.Greater(t, len(raw), MinBlobBytes)

	compacted, blobs := Compact(raw)
	require.Len(t, blobs, 1)
	assert.Equal(t, string(raw), string(blobs[0].Data))
	assert.Less(t, len(compacted), 2*len(referenceTo(blobs[0].Hash)))
	assert.Equal(t, []string{blobs[0].Hash}, References(compacted))

	roundTrip(t, raw)
}

func TestCompactMovesNestedObjectsInnermostFirst(t *testing.T) {
	t.Parallel()

	inner := `{` + shortFields(20) + `}`
	middle := `{"inner":` + inner + `,` + shortFields(20) + `}`
	raw := []byte(`{"middle":` + middle + `,"tail":[1,2,3],` +
		shortFields(20) + `}`)

	compacted, blobs := roundTrip2(t, raw)
	require.Len(t, blobs, 3, "the inner and the middle object, and the root")

	assert.Equal(t, inner, string(blobs[0].Data),
		"the inner object is stored whole")
	assert.Contains(t, string(blobs[1].Data), referenceTo(blobs[0].Hash),
		"the middle object names the inner one, not its text")
	assert.NotContains(t, string(blobs[1].Data), inner)

	root := string(blobs[2].Data)
	assert.Contains(t, root, referenceTo(blobs[1].Hash),
		"the root names the middle object, not its text")
	assert.NotContains(t, root, middle)
	assert.Equal(t, []string{blobs[2].Hash}, References(compacted))
}

// roundTrip2 is roundTrip that also returns the blobs, in the order Compact
// produced them: a part before the part that holds it.
func roundTrip2(t *testing.T, raw []byte) ([]byte, []Blob) {
	t.Helper()

	compacted, blobs := Compact(raw)

	stored := map[string][]byte{}
	storeBlobs(stored, blobs)

	for _, blob := range blobs {
		require.True(t, ValidBlob(blob.Hash, blob.Data))
	}

	expanded, err := Expand(compacted, memoryFetch(stored))
	require.NoError(t, err)
	require.Equal(t, string(raw), string(expanded))

	return compacted, blobs
}

// objectOfSize returns an object whose encoding is exactly size bytes, with
// no member long enough to move on its own.
func objectOfSize(size int) string {
	const overhead = len(`{"p":""}`)

	return `{"p":"` + strings.Repeat("x", size-overhead) + `"}`
}

func TestCompactMovesAnObjectAtExactlyMinBlobBytes(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		size      int
		wantBlobs int
	}{
		{name: "one byte short stays inline", size: MinBlobBytes - 1, wantBlobs: 1},
		{name: "exactly the minimum moves", size: MinBlobBytes, wantBlobs: 2},
		{name: "one byte over moves", size: MinBlobBytes + 1, wantBlobs: 2},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			object := objectOfSize(tc.size)
			require.Len(t, object, tc.size)

			// The root stays long enough to be moved itself with the object
			// out of it, so it accounts for one blob.
			raw := []byte(`{"object":` + object + `,` + shortFields(20) + `}`)

			_, blobs := roundTrip2(t, raw)
			assert.Len(t, blobs, tc.wantBlobs)
			assert.Equal(t, tc.wantBlobs == 2,
				slices.Contains(blobData(blobs), object),
				"the object has a blob of its own only at the minimum")
		})
	}
}

func TestCompactMovesTheLastRunOfAnArray(t *testing.T) {
	t.Parallel()

	// Three elements of about 200 bytes each: no closed run, one open run of
	// 600 bytes, and no string long enough to move.
	elements := make([]string, 0, 3)
	for index := range 3 {
		elements = append(elements, fmt.Sprintf(`{"id":%d,"text":"%s"}`,
			index, strings.Repeat("e", 190)))
	}

	raw := []byte(`{"items":[` + strings.Join(elements, ",") + `],"n":3}`)
	require.Less(t, len(raw), 700)

	compacted, blobs := roundTrip2(t, raw)
	require.NotEmpty(t, blobs)

	assert.NotContains(t, string(compacted), strings.Repeat("e", 190))
	assert.Contains(t, blobData(blobs), strings.Join(elements, ","),
		"the open run is stored as one blob of elements")
}

func TestCompactLeavesAShortArrayTailInline(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("l", 600)
	raw := []byte(`{"long":"` + long + `","short":[1,2,3]}`)

	compacted, blobs := roundTrip2(t, raw)
	assert.Contains(t, string(compacted), `"short":[1,2,3]`)
	assert.Contains(t, blobData(blobs), `"`+long+`"`)
}

// Compact must not write a document Expand cannot read back, whatever the
// nesting. Each level here is an object long enough to move, so the objects
// would need more layers of references than Expand follows.
func TestCompactStopsMovingObjectsAtTheDepthExpandFollows(t *testing.T) {
	t.Parallel()

	const levels = maxExpandDepth + 8

	fat := fmt.Sprintf(`"a":"%s","b":"%s"`,
		strings.Repeat("a", 300), strings.Repeat("b", 300))
	document := `{` + fat + `}`

	for range levels - 1 {
		document = `{` + fat + `,"child":` + document + `}`
	}

	raw := []byte(document)
	require.True(t, json.Valid(raw))

	compacted, blobs := roundTrip2(t, raw)
	assert.Len(t, blobs, maxExpandDepth,
		"the innermost levels are moved, up to the depth Expand follows")
	assert.Greater(t, len(compacted), 8*len(fat),
		"the outer levels stay inline")

	stored := map[string][]byte{}
	storeBlobs(stored, blobs)

	for _, blob := range blobs {
		assert.LessOrEqual(t, layersOfBlob(t, stored, blob.Hash), maxExpandDepth)
	}
}

// layersOfBlob counts the rounds of Expand a blob needs to be restored.
func layersOfBlob(t *testing.T, stored map[string][]byte, hash string) int {
	t.Helper()

	deepest := 0

	for _, inner := range hashesNamedIn(stored[hash]) {
		deepest = max(deepest, layersOfBlob(t, stored, inner))
	}

	return deepest + 1
}

func TestCompactLeavesDocumentsWithMarkerTextOrBadJSONAlone(t *testing.T) {
	t.Parallel()

	object := `{` + shortFields(40)
	marker := markerText

	testCases := []struct {
		name string
		raw  string
	}{
		{name: "marker text in a value", raw: object + `,"v":"` + marker + `"}`},
		{name: "marker text in a key", raw: object + `,"` + marker + `":1}`},
		{name: "marker text in a nested object", raw: `{"o":` + object +
			`,"` + marker + `":{}}}`},
		{name: "unclosed object", raw: object},
		{name: "trailing comma", raw: object + `,}`},
		{name: "missing colon", raw: object + `,"k" 1}`},
		{name: "single quoted key", raw: object + `,'k':1}`},
		{name: "second document", raw: object + `}{}`},
		{name: "text after the document", raw: object + `} tail`},
		{name: "unclosed array", raw: `[` + strings.Repeat(`{"a":1},`, 100)},
		{name: "bad number", raw: object + `,"n":01}`},
		{name: "bare word", raw: object + `,"n":nope}`},
		{name: "empty", raw: ``},
		{name: "whitespace", raw: strings.Repeat(" ", 2*MinBlobBytes)},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			compacted, blobs := Compact([]byte(tc.raw))
			assert.Empty(t, blobs)
			assert.Equal(t, tc.raw, string(compacted))
			assert.False(t, IsCompacted(compacted))
			assert.Empty(t, References(compacted))
		})
	}
}

func TestCompactRoundTripsEveryShapeByteForByte(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("l", MinBlobBytes)
	pretty, err := json.MarshalIndent(map[string]any{
		"zeta": shortFields(5), "alpha": []int{1, 2, 3},
		"nested": map[string]any{"b": nil, "a": []any{}},
	}, "\t", "    ")
	require.NoError(t, err)

	testCases := []struct {
		name string
		raw  string
	}{
		{name: "key order is kept", raw: `{"z":1,"a":2,"m":{"y":1,"b":2},` + shortFields(20) + `}`},
		{name: "duplicate keys are kept", raw: `{"a":1,"a":2,` + shortFields(20) + `,"a":3}`},
		{name: "lots of whitespace", raw: " \n\t{ \"a\" :\r\n [ 1 , 2 ] ,\n" + shortFields(20) + " }\n\n"},
		{name: "pretty printed", raw: string(pretty) + strings.Repeat(" ", MinBlobBytes)},
		{name: "escapes", raw: `{"s":"a\"b\\c\/d\b\f\n\r\téé😀",` + shortFields(20) + `}`},
		{name: "raw unicode", raw: `{"s":"éжλ😀","k é":"v",` + shortFields(20) + `}`},
		{name: "escaped slash in a long string", raw: `{"s":"` + strings.Repeat(`\/`, MinBlobBytes) + `"}`},
		{name: "escaped quote at the end of a long string", raw: `{"s":"` + long + `\""}`},
		{name: "backslash at the end of a long string", raw: `{"s":"` + long + `\\"}`},
		{name: "numbers", raw: `[` + strings.Repeat(`0,-0,1.0,1e5,-1.5E-3,12345678901234567890,`, 20) + `0]`},
		{name: "literals", raw: `[` + strings.Repeat(`true,false,null,`, 50) + `null]`},
		{name: "empty containers", raw: `{"a":{},"b":[],"c":{"d":{"e":[]}},` + shortFields(20) + `}`},
		{name: "array of arrays", raw: `[` + strings.Repeat(`[1,2,3,[4,5,[6]]],`, 80) + `[]]`},
		{name: "array of objects", raw: `[` + strings.Repeat(`{"a":[1,{"b":2}],"c":"d"},`, 80) + `{}]`},
		{name: "a long string root", raw: `"` + long + `"`},
		{name: "a long string root with spaces", raw: ` "` + long + `" `},
		{name: "an array root", raw: `[` + strings.Repeat(`"item",`, 120) + `"end"]`},
		{name: "a long number root", raw: strings.Repeat("1", 2*MinBlobBytes)},
		{name: "a deep array", raw: strings.Repeat("[", 200) + `"` + long + `"` + strings.Repeat("]", 200)},
		{name: "a deep object", raw: strings.Repeat(`{"k":`, 200) + `"` + long + `"` + strings.Repeat("}", 200)},
		{name: "keys with brackets and quotes", raw: `{"a[":"]","b\"":"}","c{":"{",` + shortFields(20) + `}`},
		{name: "a value that looks like a reference", raw: `{"v":{"` + `<peen-blob>` + `":"abc"},` + shortFields(20) + `}`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.True(t, json.Valid([]byte(tc.raw)), "the case is JSON")

			roundTrip(t, []byte(tc.raw))
		})
	}
}

func TestCompactIsDeterministic(t *testing.T) {
	t.Parallel()

	raw := buildContext(t, builtinTools(t), shortConversation(40))

	first, firstBlobs := Compact(raw)

	for range 3 {
		again, againBlobs := Compact(raw)
		assert.Equal(t, string(first), string(again))
		assert.Equal(t, firstBlobs, againBlobs)
	}
}

func TestCompactStoresARepeatedObjectOnce(t *testing.T) {
	t.Parallel()

	object := `{` + shortFields(20) + `}`
	raw := []byte(`{"a":` + object + `,"b":` + object + `,"c":[` + object + `,` + object + `]}`)

	_, blobs := roundTrip2(t, raw)

	copies := 0

	for _, data := range blobData(blobs) {
		if data == object {
			copies++
		}
	}

	assert.Equal(t, 1, copies)
}

// A document with objects moved out is read back through the same fetch as
// any other. A missing, a forged or a failing blob must fail the read.
func TestExpandRefusesAnObjectDocumentWithBadBlobs(t *testing.T) {
	t.Parallel()

	raw := []byte(`{"o":{` + shortFields(30) + `},"p":{` + shortFields(31) + `}}`)

	compacted, blobs := Compact(raw)
	require.Len(t, blobs, 2, "the two objects")

	stored := map[string][]byte{}
	storeBlobs(stored, blobs)

	for _, blob := range blobs {
		t.Run("missing "+blob.Hash[:8], func(t *testing.T) {
			t.Parallel()

			partial := map[string][]byte{}

			for hash, data := range stored {
				if hash != blob.Hash {
					partial[hash] = data
				}
			}

			_, err := Expand(compacted, memoryFetch(partial))
			require.ErrorIs(t, err, commerr.ErrNotFound)
		})

		t.Run("forged "+blob.Hash[:8], func(t *testing.T) {
			t.Parallel()

			forged := map[string][]byte{}

			maps.Copy(forged, stored)

			forged[blob.Hash] = []byte(`{"forged":true}`)

			_, err := Expand(compacted,
				CachedFetch(NewCache(DefaultCacheBytes), memoryFetch(forged)))
			require.ErrorIs(t, err, commerr.ErrNotFound)
		})
	}

	_, err := Expand(compacted, func([]string) (map[string][]byte, error) {
		return nil, errStoreOffline
	})
	require.ErrorIs(t, err, errStoreOffline)
}

// A blob a worker sends may name itself. Expand must stop at its depth limit
// and not loop.
func TestExpandRefusesABlobThatNamesItself(t *testing.T) {
	t.Parallel()

	// A hash cannot be the hash of text that contains it, so the fetcher
	// answers every hash with a document that names the same hash again.
	hash := strings.Repeat("a", hashLength)
	raw := []byte(envelopePrefix + referenceTo(hash) + envelopeSuffix)

	_, err := Expand(raw, func([]string) (map[string][]byte, error) {
		return map[string][]byte{
			hash: []byte(`[` + referenceTo(hash) + `]`),
		}, nil
	})
	require.ErrorIs(t, err, commerr.ErrValidationFailed)
}
