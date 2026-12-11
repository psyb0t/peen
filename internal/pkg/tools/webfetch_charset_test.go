package tools

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	charsetReplacement = "�"

	// Each body holds the bytes of its page in the named encoding.
	latin1Page = "<html><head><title>Caf\xe9</title></head>" +
		"<body><p>na\xefve caf\xe9</p></body></html>"
	shiftJISMetaPage = "<html><head><meta charset=\"shift_jis\"></head>" +
		"<body><p>\x93\xfa\x96\x7b</p></body></html>"
	gbkText     = "\xd6\xd0\xce\xc4"
	utf8Text    = "café"
	undeclared  = "<html><body><p>caf\xe9</p></body></html>"
	utf8Content = "<html><body><p>café</p></body></html>"
)

func newCharsetServer(t *testing.T) *httptest.Server {
	t.Helper()

	serve := func(contentType, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if contentType != "" {
				w.Header().Set("Content-Type", contentType)
			}

			writeWebFetchBody(t, w, body)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/latin1", serve("text/html; charset=iso-8859-1", latin1Page))
	mux.HandleFunc("/meta", serve("text/html", shiftJISMetaPage))
	mux.HandleFunc("/gbk", serve("text/plain; charset=gbk", gbkText))
	mux.HandleFunc("/utf8", serve("text/html; charset=utf-8", utf8Content))
	mux.HandleFunc("/unlabelled", serve("text/html", undeclared))
	mux.HandleFunc("/utf8-unlabelled", serve("text/html", utf8Content))
	mux.HandleFunc("/unknown", serve("text/plain; charset=no-such-set", utf8Text))

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

func TestWebFetchDecodesThePageCharacterSet(t *testing.T) {
	t.Parallel()

	server := newCharsetServer(t)
	executor := newTestExecutor(t)

	tests := []struct {
		name      string
		path      string
		wantTitle string
		wantText  string
	}{
		{
			name: "header names latin-1", path: "/latin1",
			wantTitle: "Café", wantText: "naïve café",
		},
		{
			name: "only the meta tag names the set", path: "/meta",
			wantText: "\u65e5\u672c",
		},
		{name: "plain text with a header charset", path: "/gbk", wantText: "\u4e2d\u6587"},
		{name: "utf-8 stays as it is", path: "/utf8", wantText: "café"},
		{
			name: "no label and valid utf-8", path: "/utf8-unlabelled",
			wantText: "café",
		},
		{
			name: "no label and not utf-8 reads as windows-1252",
			path: "/unlabelled", wantText: "café",
		},
		{
			name: "an unknown label is ignored", path: "/unknown",
			wantText: "café",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			output, err := executor.WebFetch(t.Context(),
				WebFetchInput{URL: server.URL + test.path})
			require.NoError(t, err)

			assert.Equal(t, test.wantText, output.Text)
			assert.Equal(t, test.wantTitle, output.Title)
			assert.NotContains(t, output.Text, charsetReplacement)
		})
	}
}
