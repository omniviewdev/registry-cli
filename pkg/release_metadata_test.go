package pkg

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/registry-cli/pkg/types"
)

const codeManifest = `id: arctic
name: Arctic
version: 1.0.0
capabilities: [ui]
description: An arctic plugin.
repository: https://example.test/arctic
website: https://example.test
maintainers: [{name: Arctic Authors, email: authors@example.test}]
`

type member struct {
	header tar.Header
	body   string
}

func manifestMember(manifest string) member {
	return member{header: tar.Header{Name: "plugin.yaml", Mode: 0644}, body: manifest}
}

// writeArchive writes members without closing the tar stream when a header
// claims more bytes than it carries.
func writeArchive(t *testing.T, members ...member) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.tar.gz")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	short := false
	for _, m := range members {
		header := m.header
		if header.Typeflag == 0 {
			header.Typeflag = tar.TypeReg
		}
		if header.Size == 0 {
			header.Size = int64(len(m.body))
		}
		short = header.Size > int64(len(m.body))
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, m.body); err != nil {
			t.Fatal(err)
		}
	}
	if !short {
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func releaseOptions(archive string) types.PublishOpts {
	return types.PublishOpts{Plugin: "arctic", Version: "1.0.0", DarwinAMD64: archive}
}

func TestReleaseMetadataRefusesArchives(t *testing.T) {
	manifest := manifestMember(codeManifest)
	extra := func(header tar.Header) []member { return []member{manifest, {header: header}} }
	crowded := []member{manifest}
	for i := range 4096 {
		crowded = append(crowded, member{header: tar.Header{Name: "assets/" + strconv.Itoa(i)}})
	}
	const theme = "id: arctic\nversion: 1.0.0\ncapabilities: [themes]\nthemes: {families: [themes/a.theme.json]}\n"
	for _, tc := range []struct {
		name    string
		members []member
		want    string
	}{
		{"unknown key", []member{manifestMember(codeManifest + "sparkle: true\n")}, `unknown key "sparkle"`},
		{"id rule", []member{manifestMember(strings.Replace(codeManifest, "id: arctic", "id: arc_tic", 1))}, "plugin.yaml: id: "},
		{"publish key", []member{manifestMember(strings.Replace(codeManifest, "website: https://example.test\n", "", 1))}, "missing required keys: website"},
		{"second manifest spelling", []member{manifest, {header: tar.Header{Name: ".//plugin.yaml"}, body: "id: other\n"}}, "duplicate plugin.yaml"},
		{"absolute path", extra(tar.Header{Name: "/etc/profile"}), "path leaves the archive"},
		{"parent segment", extra(tar.Header{Name: "assets/../../profile"}), "path leaves the archive"},
		{"backslash parent", extra(tar.Header{Name: `assets\..\..\profile`}), "path leaves the archive"},
		{"drive path", extra(tar.Header{Name: `C:\profile`}), "path leaves the archive"},
		{"symlink", extra(tar.Header{Name: "assets/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}), "not a regular file or directory"},
		{"hard link", extra(tar.Header{Name: "assets/link", Typeflag: tar.TypeLink, Linkname: "plugin.yaml"}), "not a regular file or directory"},
		{"member count", crowded, "more than 4096 members"},
		{"expanded size", []member{manifest, {header: tar.Header{Name: "bin/plugin", Size: 2 << 30}}}, "expanded archive exceeds 1073741824 bytes"},
		{"theme expanded size", []member{manifestMember(theme), {header: tar.Header{Name: "themes/a.theme.json"}, body: strings.Repeat("x", 73<<20)}}, "expanded archive exceeds 75497472 bytes"},
		// The payloads fit the theme bound; with headers and padding the stream does not.
		{"theme stream size", []member{manifestMember(theme), {header: tar.Header{Name: "themes/a.theme.json"}, body: strings.Repeat("x", 72<<20-512)}}, "expanded archive exceeds 75497472 bytes"},
		{"theme claimed size", []member{manifestMember(theme), {header: tar.Header{Name: "themes/a.theme.json", Size: 100 << 20}}}, "expanded archive exceeds 75497472 bytes"},
		{"theme late manifest", []member{{header: tar.Header{Name: "themes/a.theme.json"}, body: strings.Repeat("x", 73<<20)}, manifestMember(theme)}, "expanded archive exceeds 75497472 bytes"},
		{"manifest case alias", []member{manifest, {header: tar.Header{Name: "PLUGIN.YAML"}, body: "id: other\n"}}, "duplicate plugin.yaml"},
		{"manifest case alias first", []member{{header: tar.Header{Name: "./Plugin.Yaml"}, body: "id: other\n"}, manifest}, "duplicate plugin.yaml"},
		{"member case alias", []member{manifest, {header: tar.Header{Name: "bin/plugin"}}, {header: tar.Header{Name: "Bin/Plugin"}}}, "repeats the path of an earlier member"},
		{"full case fold alias", []member{manifest, {header: tar.Header{Name: "assets/strasse.js"}}, {header: tar.Header{Name: "assets/straße.js"}}}, "repeats the path of an earlier member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReleaseMetadata(releaseOptions(writeArchive(t, tc.members...)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("release error = %v, want %q", err, tc.want)
			}
		})
	}
}

// A plugin archive is never refused for where its manifest is: tar writes
// members in directory order.
func TestReleaseMetadataAcceptsLargeCodeArchive(t *testing.T) {
	binary := member{header: tar.Header{Name: "bin/plugin"}, body: strings.Repeat("x", 73<<20)}
	for name, members := range map[string][]member{
		"manifest first": {manifestMember(codeManifest), binary},
		"manifest last":  {binary, manifestMember(codeManifest)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReleaseMetadata(releaseOptions(writeArchive(t, members...))); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The tar ends before the gzip stream does, so what follows it counts too.
func TestReleaseMetadataReadsPastTheTarEnd(t *testing.T) {
	const theme = "id: arctic\nversion: 1.0.0\ncapabilities: [themes]\nthemes: {families: [themes/a.theme.json]}\n"
	appendTo := func(t *testing.T, path string, write func(io.Writer) error) {
		t.Helper()
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(write(file), file.Close()); err != nil {
			t.Fatal(err)
		}
	}
	member := func(data []byte) func(io.Writer) error {
		return func(w io.Writer) error {
			gz := gzip.NewWriter(w)
			_, err := gz.Write(data)
			return errors.Join(err, gz.Close())
		}
	}
	for _, tc := range []struct {
		name  string
		build func(*testing.T) string
		want  string
	}{
		{"zeros inside the stream", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "plugin.tar.gz")
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			gz, err := gzip.NewWriterLevel(file, gzip.BestSpeed)
			if err != nil {
				t.Fatal(err)
			}
			tw := tar.NewWriter(gz)
			if err := tw.WriteHeader(&tar.Header{Name: "plugin.yaml", Mode: 0644, Size: int64(len(theme))}); err != nil {
				t.Fatal(err)
			}
			_, err = io.WriteString(tw, theme)
			if err := errors.Join(err, tw.Close()); err != nil {
				t.Fatal(err)
			}
			zeros := make([]byte, 1<<20)
			for range 2 << 10 {
				if _, err := gz.Write(zeros); err != nil {
					t.Fatal(err)
				}
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			return path
		}, "expanded archive exceeds 75497472 bytes"},
		{"checksum", func(t *testing.T) string {
			path := writeArchive(t, manifestMember(codeManifest))
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data[len(data)-8] ^= 0xff // The trailer is the CRC and the length.
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			return path
		}, "gzip: invalid checksum"},
		{"second member", func(t *testing.T) string {
			path := writeArchive(t, manifestMember(codeManifest))
			appendTo(t, path, member([]byte("more")))
			return path
		}, "data after the gzip stream"},
		{"second member after padding", func(t *testing.T) string {
			path := writeArchive(t, manifestMember(codeManifest))
			appendTo(t, path, func(w io.Writer) error {
				_, err := w.Write(make([]byte, 512))
				return errors.Join(err, member([]byte("more"))(w))
			})
			return path
		}, "data after the gzip stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReleaseMetadata(releaseOptions(tc.build(t)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("release error = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("zero padding", func(t *testing.T) {
		path := writeArchive(t, manifestMember(codeManifest))
		appendTo(t, path, func(w io.Writer) error {
			_, err := w.Write(make([]byte, 10240))
			return err
		})
		if _, err := ReleaseMetadata(releaseOptions(path)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestReleaseMetadataRefusesOversizedCompressedArchive(t *testing.T) {
	path := writeArchive(t, manifestMember(codeManifest))
	if err := os.Truncate(path, 1<<30+1); err != nil {
		t.Fatal(err)
	}
	_, err := ReleaseMetadata(releaseOptions(path))
	if want := "regular file of at most 1073741824 bytes"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("release error = %v, want %q", err, want)
	}
}

func TestReleaseMetadataAcceptsDirectoryMembers(t *testing.T) {
	path := writeArchive(t,
		member{header: tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0755}},
		member{header: tar.Header{Name: "./plugin.yaml"}, body: codeManifest},
		member{header: tar.Header{Name: "./assets/", Typeflag: tar.TypeDir, Mode: 0755}},
	)
	metadata, err := ReleaseMetadata(releaseOptions(path))
	if err != nil || metadata.Name != "Arctic" {
		t.Fatalf("release = %+v, %v", metadata, err)
	}
}

func TestReleaseMetadataErrorsBoundAuthorData(t *testing.T) {
	version := `"1.0.1\e[31m` + strings.Repeat("v", 200) + `"`
	archive := writeArchive(t, manifestMember(strings.Replace(codeManifest, "version: 1.0.0", "version: "+version, 1)))
	_, err := ReleaseMetadata(releaseOptions(archive))
	if err == nil || !strings.Contains(err.Error(), `plugin.yaml version is "1.0.1\x1b[31m`) {
		t.Fatalf("release error = %v", err)
	}
	if strings.Contains(err.Error(), "\x1b") || strings.Contains(err.Error(), strings.Repeat("v", 65)) {
		t.Fatalf("release error shows unbounded or raw author data: %q", err)
	}

	for name, explicit := range map[string]string{
		"different": strings.Replace(codeManifest, "version: 1.0.0", "version: private-value", 1),
		"mistyped":  codeManifest + "tags: private-value\n",
	} {
		t.Run(name, func(t *testing.T) {
			opts := releaseOptions(writeArchive(t, manifestMember(codeManifest)))
			opts.MetadataPath = filepath.Join(t.TempDir(), "explicit.yaml")
			if err := os.WriteFile(opts.MetadataPath, []byte(explicit), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := ReleaseMetadata(opts)
			if err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("--metadata error = %v, want a value-free refusal", err)
			}
		})
	}
}
