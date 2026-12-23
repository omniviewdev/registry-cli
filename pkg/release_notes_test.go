package pkg

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	regclient "github.com/omniviewdev/registry"
)

func TestSubmitThemeChecksReleaseNotesBeforeAnyRequest(t *testing.T) {
	archive, _ := writeThemeArchive(t, themeManifest)
	var requests atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer api.Close()
	file := func(name, text string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	headings := file("headings.md", "# 1.0.0\n")
	const head = "Release notes required: arctic@1.0.0 was not submitted because "
	const example = ". A stable release needs text that says what changed, for example:\n" +
		"- Fix pod log streaming after a reconnect\n- Add a namespace filter to the events view\n"
	for name, tc := range map[string]struct{ file, want string }{
		"no file": {"", head + "the changelog is empty or was not sent" + example +
			"Put that text in release-notes/1.0.0.md and run again with " +
			"--changelog-file release-notes/1.0.0.md. Nothing was uploaded."},
		"headings only": {headings, head + "the changelog has only headings, with no text under them" + example +
			"Add that text to " + headings + " and run again with --changelog-file " + headings + ". Nothing was uploaded."},
		"too long":     {file("long.md", strings.Repeat("é", regclient.MaxReleaseNotesLength+1)), "changelog must be at most 20000 characters"},
		"not UTF-8":    {file("latin1.md", "caf\xe9"), "is not valid UTF-8"},
		"missing file": {filepath.Join(t.TempDir(), "missing.md"), "reading changelog file"},
	} {
		_, err := SubmitTheme(t.Context(), SubmitThemeOptions{
			Archive: archive, Registry: api.URL, Publisher: "local-publisher", APIKey: "local-test-key",
			ChangelogFile: tc.file,
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("a refused changelog made %d requests", got)
	}
}
