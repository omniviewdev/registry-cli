package pkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const themeManifest = "id: arctic\nversion: 1.0.0\ncapabilities: [themes]\nthemes:\n  families: [themes/arctic.theme.json]\n"

func TestSubmitThemeUploadsOnePortableArchive(t *testing.T) {
	file, blob := writeThemeArchive(t, themeManifest)
	notes := writeNotes(t)
	for _, rejectUpload := range []bool{false, true} {
		var mu sync.Mutex
		uploaded := make(map[string]bool)
		storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPut || r.Header.Get("X-API-Key") != "" || r.Header.Get("Content-Type") != "application/gzip" {
				t.Error("invalid archive PUT or publisher credential leaked to storage")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(body, blob) || r.ContentLength != int64(len(blob)) {
				t.Error("platform archive differs from the supplied bytes")
			}
			if rejectUpload && strings.HasSuffix(r.URL.Path, "linux_arm64") {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			mu.Lock()
			uploaded[strings.TrimPrefix(r.URL.Path, "/")] = true
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.Header.Get("X-API-Key") != "local-test-key" {
				t.Error("missing scoped registry credentials")
			}
			var result any
			switch r.URL.Path {
			case "/v1/publishers/local-publisher/submissions":
				var request map[string]string
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request["plugin_id"] != "arctic" || request["version"] != "1.0.0" || request["changelog"] != "- First release\n" {
					t.Error("submission did not use the manifest inside the archive")
				}
				result = map[string]string{"id": "theme-draft"}
			case "/v1/submissions/theme-draft/upload-urls":
				var request struct{ Architectures []string }
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				urls := make(map[string]string)
				for _, arch := range request.Architectures {
					urls[arch] = storage.URL + "/" + arch
				}
				result = map[string]any{"urls": urls}
			case "/v1/submissions/theme-draft/submit":
				mu.Lock()
				if rejectUpload || len(uploaded) != 6 || !uploaded["windows_arm64"] {
					t.Error("submission queued without the six required archive uploads")
				}
				mu.Unlock()
				result = map[string]string{"id": "theme-draft", "status": "pending"}
			default:
				t.Errorf("unexpected registry route %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if err := json.NewEncoder(w).Encode(map[string]any{"success": true, "data": result}); err != nil {
				t.Error(err)
			}
		}))
		result, err := SubmitTheme(t.Context(), SubmitThemeOptions{
			Archive: file, Registry: api.URL, Publisher: "local-publisher", APIKey: "local-test-key",
			ChangelogFile: notes,
		})
		api.Close()
		storage.Close()
		if rejectUpload {
			if err == nil || !strings.Contains(err.Error(), "upload linux_arm64") || strings.Contains(err.Error(), storage.URL) {
				t.Fatalf("expected safe upload error, got %v", err)
			}
		} else if err != nil || result.ID != "theme-draft" || result.Status != "pending" {
			t.Fatalf("submission failed: %v (%v)", err, result)
		}
	}
}

func TestSubmitThemeRejectsInvalidManifestBeforeCreatingDraft(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("made a registry request with invalid metadata: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer api.Close()
	for _, tc := range []struct{ name, manifest, want string }{
		{"retired branding", themeManifest + "theme: {}\n", `renamed to "accent"`},
		{"id rule", strings.Replace(themeManifest, "id: arctic", "id: arctic_night", 1), "plugin.yaml: id: "},
		{"empty family list", strings.Replace(themeManifest, "[themes/arctic.theme.json]", "[]", 1), "non-empty themes.families"},
		{"code capability", strings.Replace(themeManifest, "[themes]", "[themes, ui]", 1), "expected a data-only archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, _ := writeThemeArchive(t, tc.manifest)
			_, err := SubmitTheme(t.Context(), SubmitThemeOptions{
				Archive: file, Registry: api.URL, Publisher: "local-publisher", APIKey: "local-test-key",
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("submission error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSubmitThemeShowsRefusalsWithoutSecrets(t *testing.T) {
	file, _ := writeThemeArchive(t, themeManifest)
	notes := writeNotes(t)
	for _, failing := range []string{"/submissions", "/upload-urls", "/submit"} {
		t.Run(failing, func(t *testing.T) {
			storage := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			defer storage.Close()
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, failing) {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"message":"rejected key `+r.Header.Get("X-API-Key")+
						`\u001b at https://storage.test/a?X-Amz-Signature=abc"}`)
					return
				}
				var result any = map[string]string{"id": "theme-draft"}
				if strings.HasSuffix(r.URL.Path, "/upload-urls") {
					urls := make(map[string]string)
					for _, arch := range []string{"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64"} {
						urls[arch] = storage.URL + "/" + arch
					}
					result = map[string]any{"urls": urls}
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"success": true, "data": result}); err != nil {
					t.Error(err)
				}
			}))
			defer api.Close()
			_, err := SubmitTheme(t.Context(), SubmitThemeOptions{
				Archive: file, Registry: api.URL, Publisher: "local-publisher", APIKey: "local-test-key",
				ChangelogFile: notes,
			})
			const want = "HTTP 403: rejected key [redacted] at https://storage.test/a?[redacted]"
			if err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Fatalf("submission error = %v, want it to end with %q", err, want)
			}
		})
	}
}

func writeNotes(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(file, []byte("- First release\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func writeThemeArchive(t *testing.T, manifest string) (string, []byte) {
	t.Helper()
	const family = `{"schema":"omniview.theme/v1","contract":3,"id":"arctic","name":"Arctic","variants":[{"id":"night","name":"Arctic Night","scheme":"dark","extends":"builtin:void","colors":{"accent":"#486884","focus-ring":"#81A1C1","link":"#88C0D0","border-control":"#808A98","fg-secondary":"#98A4B0"}}]}`
	var blob bytes.Buffer
	gzipArchive := gzip.NewWriter(&blob)
	archive := tar.NewWriter(gzipArchive)
	for _, file := range []struct{ name, content string }{{"plugin.yaml", manifest}, {"themes/arctic.theme.json", family}} {
		if err := archive.WriteHeader(&tar.Header{Name: file.name, Mode: 0644, Size: int64(len(file.content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(archive, file.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipArchive.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "arctic.tar.gz")
	if err := os.WriteFile(file, blob.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return file, blob.Bytes()
}
