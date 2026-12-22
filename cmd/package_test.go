package cmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/omniviewdev/registry-cli/pkg/types"
)

func TestPackagePublishTheme(t *testing.T) {
	testPackagePublishTheme(t, false)
}

func TestPackagePublishThemesAndVisuals(t *testing.T) {
	testPackagePublishTheme(t, true)
}

func testPackagePublishTheme(t *testing.T, compound bool) {
	t.Helper()
	pluginDir := t.TempDir()
	manifest := `# Author-maintained manifest
id: arctic
name: Arctic
version: 1.0.0
capabilities: [themes]
description: An arctic color palette.
themes:
  families: [themes/arctic.theme.json]
`
	const family = `{"schema":"omniview.theme/v1","contract":3,"id":"arctic","name":"Arctic","variants":[{"id":"night","name":"Night","scheme":"dark","extends":"builtin:void","colors":{"accent":"#81A1C1"}}]}`
	const visualPath = "visuals/sets/arctic.json"
	const anotherVisualPath = "visuals/sets/winter.json"
	const assetPath = "visuals/sets/icons/icicle.svg"
	const pack = `{"schema":"omniview.visuals/v1","id":"arctic/icons","assets":[{"id":"icicle","file":"icons/icicle.svg","mode":"mask"}],` +
		`"types":[{"target":{"provider":"arctic","type":"ice"},"style":{"asset":"icicle"}}],"provenance":{"sources":["original artwork"]}}`
	if compound {
		manifest = strings.Replace(manifest, "[themes]", "[visuals, themes]", 1) +
			"visuals: {packs: [" + visualPath + ", " + anotherVisualPath + "]}\n" +
			"roles: [{id: ice, derive: accent}]\n"
	}
	files := map[string]string{
		"plugin.yaml": manifest, "themes/arctic.theme.json": family,
		"README.md": "Arctic colors\n", "LICENSE": "Example license\n",
		"themes/undeclared.theme.json": family, "bin/plugin": "not for distribution",
		"bin/plugin.exe": "not for distribution", "assets/plugin.js": "not for distribution",
		"visuals/sets/undeclared.json": pack, "visuals/sets/icons/unused.svg": "<svg/>",
	}
	if compound {
		files[visualPath] = pack
		files[anotherVisualPath] = strings.Replace(pack, "arctic/icons", "arctic/winter", 1)
		files[assetPath] = `<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0h4L2 4z"/></svg>`
	}
	for name, body := range files {
		path := filepath.Join(pluginDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0644)
		if name == assetPath || name == "bin/plugin" {
			mode = 0755
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}

	// Use the real AWS SDK and CLI against a local S3-compatible HTTP fixture.
	var mu sync.Mutex
	objects := make(map[string][]byte)
	var putCount int
	sourcePath := filepath.Join(pluginDir, "plugin.yaml")
	mutatedSource := strings.Replace(manifest, "name: Arctic", "name: Changed during upload", 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.URL.Path, "/registry-theme-test/")
		if !ok {
			t.Errorf("unexpected S3 URL: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			if putCount == 0 {
				original, err := os.ReadFile(sourcePath)
				if err != nil || string(original) != manifest {
					t.Errorf("packaging changed source manifest: %s (%v)", original, err)
				}
				if err := os.WriteFile(sourcePath, []byte(mutatedSource), 0644); err != nil {
					t.Error(err)
				}
			}
			putCount++
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			objects[key] = body
		case http.MethodGet, http.MethodHead:
			body, ok := objects[key]
			if !ok {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `<Error><Code>NoSuchKey</Code><Message>Missing key</Message></Error>`)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			if r.Method == http.MethodGet {
				w.Write(body)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	for key, value := range map[string]string{
		"AWS_REGION": "us-east-1", "AWS_ACCESS_KEY_ID": "local", "AWS_SECRET_ACCESS_KEY": "local",
		"AWS_SESSION_TOKEN": "", "AWS_PROFILE": "", "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_ENDPOINT_URL_S3": server.URL, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "false",
		"AWS_REQUEST_CHECKSUM_CALCULATION": "WHEN_REQUIRED", "AWS_MAX_ATTEMPTS": "1",
		"AWS_CONFIG_FILE":             filepath.Join(pluginDir, "no-aws-config"),
		"AWS_SHARED_CREDENTIALS_FILE": filepath.Join(pluginDir, "no-aws-credentials"),
		"PATH":                        t.TempDir(), // Neither a Go toolchain nor a UI build is available.
	} {
		t.Setenv(key, value)
	}
	previousClean, previousOut, previousVersion, previousPublish, previousBucket, previousCfg := clean, outdir, version, publish, bucket, cfgFile
	previousRootContext, previousPackageContext := rootCmd.Context(), packageCmd.Context()
	t.Cleanup(func() {
		rootCmd.SetContext(previousRootContext)
		packageCmd.SetContext(previousPackageContext)
		clean, outdir, version, publish, bucket, cfgFile = previousClean, previousOut, previousVersion, previousPublish, previousBucket, previousCfg
		for _, flag := range []string{"out", "publish", "bucket", "version"} {
			packageCmd.Flags().Lookup(flag).Changed = false
		}
		rootCmd.PersistentFlags().Lookup("config").Changed = false
		rootCmd.SetArgs(nil)
	})
	rootCmd.SetArgs([]string{"--config", filepath.Join(pluginDir, "no-cli-config"), "package", pluginDir, "--out", "release", "--publish", "--bucket", "registry-theme-test", "--version", "1.1.0"})
	packageCmd.SetContext(t.Context())
	if err := rootCmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(pluginDir, "release", "darwin_amd64.tar.gz")
	wrongVersion := types.PublishOpts{Plugin: "arctic", Version: "1.0.0", DarwinAMD64: archivePath}
	if err := publishRelease(t.Context(), wrongVersion); err == nil || !strings.Contains(err.Error(), "plugin.yaml version is") {
		t.Fatalf("standalone publish accepted a mismatched version: %v", err)
	}
	wrongVersion.Version = "1.1.0"
	wrongVersion.MetadataPath = filepath.Join(pluginDir, "plugin.yaml")
	if err := publishRelease(t.Context(), wrongVersion); err == nil || !strings.Contains(err.Error(), "does not match archived plugin.yaml") {
		t.Fatalf("standalone publish accepted mismatched --metadata: %v", err)
	}
	wrongVersion.MetadataPath = ""
	wrongVersion.LinuxAMD64 = filepath.Join(pluginDir, "release", "missing.tar.gz")
	if err := publishRelease(t.Context(), wrongVersion); err == nil || !strings.Contains(err.Error(), "linux_amd64 archive") {
		t.Fatalf("standalone publish accepted a missing requested archive: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if putCount != 8 {
		t.Fatalf("expected six artifact uploads and two index uploads, got %d PUT requests", putCount)
	}
	var index types.PluginIndex
	if err := json.Unmarshal(objects["arctic/index.json"], &index); err != nil {
		t.Fatal(err)
	}
	var registry types.RegistryIndex
	if err := json.Unmarshal(objects["index.json"], &registry); err != nil {
		t.Fatal(err)
	}
	if len(registry.Plugins) != 1 || registry.Plugins[0].ID != "arctic" || registry.Plugins[0].LatestVersion.Version != "1.1.0" {
		t.Fatalf("unexpected registry entry: %+v", registry.Plugins)
	}
	release := index.LatestVersion
	if release.Version != "1.1.0" || release.Metadata.Version != release.Version || release.Metadata.Name != "Arctic" ||
		len(release.Architectures) != 6 ||
		release.Metadata.Themes == nil || len(release.Metadata.Themes.Families) != 1 || release.Metadata.Themes.Families[0] != "themes/arctic.theme.json" {
		t.Fatalf("unexpected release: %+v", release)
	}
	if compound {
		if release.Metadata.Visuals == nil || strings.Join(release.Metadata.Visuals.Packs, ",") != visualPath+","+anotherVisualPath ||
			len(release.Metadata.Roles) != 1 || release.Metadata.Roles[0].ID != "ice" || release.Metadata.Roles[0].Derive != "accent" {
			t.Fatalf("compound declarations lost from release metadata: %+v", release.Metadata)
		}
	}
	var archive []byte
	for _, platform := range []string{"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64"} {
		info := release.Architectures[platform]
		key := "arctic/1.1.0/" + strings.ReplaceAll(platform, "_", "-") + ".tar.gz"
		body := objects[key]
		expectedChecksum := fmt.Sprintf("%x", sha256.Sum256(body))
		if len(body) == 0 || info.DownloadURL != key || info.Size != int64(len(body)) || info.Checksum != expectedChecksum {
			t.Fatalf("%s: artifact does not match index: %+v", platform, info)
		}
		checksum, err := os.ReadFile(filepath.Join(pluginDir, "release", platform+".tar.gz.sha256"))
		if err != nil || string(checksum) != expectedChecksum {
			t.Fatalf("%s: local checksum = %q (%v)", platform, checksum, err)
		}
		if archive != nil && !bytes.Equal(body, archive) {
			t.Fatalf("%s: published bytes differ across platforms", platform)
		}
		archive = body
	}
	want := map[string]string{
		"plugin.yaml": "version: 1.1.0", "themes/arctic.theme.json": family,
		"README.md": files["README.md"], "LICENSE": files["LICENSE"],
	}
	if compound {
		want[visualPath] = files[visualPath]
		want[anotherVisualPath] = files[anotherVisualPath]
		want[assetPath] = files[assetPath]
	}
	assertThemeArchive(t, archive, want)
}

func assertThemeArchive(t *testing.T, archive []byte, want map[string]string) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		text, ok := want[hdr.Name]
		if !ok || hdr.Typeflag != tar.TypeReg || hdr.Mode&0111 != 0 {
			t.Fatalf("unexpected archive entry %q (type %c, mode %o)", hdr.Name, hdr.Typeflag, hdr.Mode)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "plugin.yaml" {
			if !strings.Contains(string(body), text) || !strings.Contains(string(body), "# Author-maintained manifest") || !strings.Contains(string(body), "themes/arctic.theme.json") {
				t.Fatalf("unexpected packaged manifest:\n%s", body)
			}
		} else if string(body) != text {
			t.Fatalf("%s: wrong contents", hdr.Name)
		}
		delete(want, hdr.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing archive files: %v", want)
	}
}
