package cmd

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/registry-cli/pkg/types"
)

func TestPublishUploadsNothingWhenOneArchiveIsRefused(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<Error><Code>NoSuchKey</Code><Message>Missing key</Message></Error>`)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	for key, value := range map[string]string{
		"AWS_REGION": "us-east-1", "AWS_ACCESS_KEY_ID": "local", "AWS_SECRET_ACCESS_KEY": "local",
		"AWS_SESSION_TOKEN": "", "AWS_PROFILE": "", "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_ENDPOINT_URL_S3": server.URL, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "false",
		"AWS_REQUEST_CHECKSUM_CALCULATION": "WHEN_REQUIRED", "AWS_MAX_ATTEMPTS": "1",
		"AWS_CONFIG_FILE": filepath.Join(dir, "no-config"), "AWS_SHARED_CREDENTIALS_FILE": filepath.Join(dir, "no-credentials"),
	} {
		t.Setenv(key, value)
	}
	previousBucket := bucket
	bucket = "registry-test"
	t.Cleanup(func() { bucket = previousBucket })

	const manifest = "id: arctic\nversion: 1.0.0\ncapabilities: [themes]\nthemes: {families: [themes/a.theme.json]}\n"
	archive := func(name, contents string) string {
		path := filepath.Join(dir, name)
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		gz := gzip.NewWriter(file)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{Name: "plugin.yaml", Mode: 0644, Size: int64(len(contents))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, contents); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	err := publishRelease(t.Context(), types.PublishOpts{
		Plugin: "arctic", Version: "1.0.0",
		DarwinAMD64: archive("good.tar.gz", manifest),
		LinuxAMD64:  archive("bad.tar.gz", manifest+"sparkle: true\n"),
	})
	if err == nil || !strings.Contains(err.Error(), `unknown key "sparkle"`) {
		t.Fatalf("publish error = %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("a refused release made %d storage requests", got)
	}
}
