package pkg

import (
	"io"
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

func TestCheckReleaseNotesBoundaries(t *testing.T) {
	if err := checkReleaseNotes("arctic", "1.1.0-rc.1", "", ""); err != nil {
		t.Errorf("a prerelease needs no notes: %v", err)
	}
	err := checkReleaseNotes("arctic", "1.1.0-rc.1", " \n", "blank.md")
	if err == nil || err.Error() != `changelog file "blank.md" is blank` {
		t.Errorf("blank file on a prerelease: error = %v", err)
	}
	err = checkReleaseNotes("arctic", "1.0.0", "# 1.0.0", "it's new.md")
	if err == nil || !strings.Contains(err.Error(), `--changelog-file 'it'\''s new.md'. Nothing`) {
		t.Errorf("path in the suggested command: error = %v", err)
	}
	longest := strings.Repeat("é", regclient.MaxReleaseNotesLength)
	file := filepath.Join(t.TempDir(), "longest.md")
	if err := os.WriteFile(file, []byte(longest), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := readChangelog(file); err != nil || got != longest {
		t.Errorf("a changelog at the limit: %d bytes, error = %v", len(got), err)
	}
}

func TestRegistryErrorText(t *testing.T) {
	for name, tc := range map[string]struct {
		status        int
		message, want string
	}{
		"server error":   {500, "pq: password rejected", "op: registry returned HTTP 500"},
		"bounded":        {400, strings.Repeat("é", 2001), "op: registry returned HTTP 400: " + strings.Repeat("é", 2000) + "..."},
		"split key":      {401, "key local-\x1btest-\u202ekey", "op: registry returned HTTP 401: key [redacted]"},
		"upper case URL": {400, "HTTPS://s.test/a?sig=abc", "op: registry returned HTTP 400: HTTPS://s.test/a?[redacted]"},
		"bidi":           {400, "a\u202eb\u2066c", "op: registry returned HTTP 400: abc"},
	} {
		err := registryError(t.Context(), "local-test-key", "op", &regclient.APIError{StatusCode: tc.status, Message: tc.message})
		if err.Error() != tc.want {
			t.Errorf("%s: error = %q, want %q", name, err, tc.want)
		}
	}
}

func TestSubmitThemeTrimsTheKey(t *testing.T) {
	archive, _ := writeThemeArchive(t, themeManifest)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"got [`+r.Header.Get("X-API-Key")+`] for local-test-key"}`)
	}))
	defer api.Close()
	_, err := SubmitTheme(t.Context(), SubmitThemeOptions{
		Archive: archive, Registry: api.URL, Publisher: "local-publisher", APIKey: " local-test-key\n",
		ChangelogFile: writeNotes(t),
	})
	if err == nil || !strings.HasSuffix(err.Error(), "got [[redacted]] for [redacted]") {
		t.Fatalf("error = %v", err)
	}
}
