package pkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/registry-cli/pkg/types"
)

// ReleaseMetadata checks every requested archive before upload: its members,
// and its manifest under the SDK's publish rules. The archive, not a mutable
// source manifest, supplies the indexed metadata.
func ReleaseMetadata(opts types.PublishOpts) (types.PluginMeta, error) {
	var metadata types.PluginMeta
	releases := opts.ToReleases()
	if len(releases) == 0 {
		return metadata, fmt.Errorf("no platform archives supplied for publication")
	}
	for i, release := range releases {
		candidate, err := archiveMetadata(release.Path)
		if err != nil {
			return metadata, fmt.Errorf("%s archive %q: %w", release.OSArch(), release.Path, err)
		}
		if candidate.ID != opts.Plugin {
			return metadata, fmt.Errorf("%s archive: plugin.yaml id is %s, the command names %s", release.OSArch(), quoted(candidate.ID), quoted(opts.Plugin))
		}
		if candidate.Version != opts.Version {
			return metadata, fmt.Errorf("%s archive: plugin.yaml version is %s, the command names %s", release.OSArch(), quoted(candidate.Version), quoted(opts.Version))
		}
		if i == 0 {
			metadata = candidate
		} else if !reflect.DeepEqual(metadata, candidate) {
			return metadata, fmt.Errorf("%s archive plugin.yaml differs from %s archive metadata", release.OSArch(), releases[0].OSArch())
		}
	}
	if opts.MetadataPath != "" {
		explicit, err := fileMetadata(opts.MetadataPath)
		if err != nil {
			return metadata, fmt.Errorf("read --metadata %q: %w", opts.MetadataPath, err)
		}
		if !reflect.DeepEqual(metadata, explicit) {
			return metadata, fmt.Errorf("--metadata %q does not match archived plugin.yaml", opts.MetadataPath)
		}
	}
	return metadata, nil
}

// quoted shows author data that the author needs to act on: escaped, and at
// most 64 bytes.
func quoted(value string) string {
	q := strconv.QuoteToASCII(value)
	if len(q) > 64 {
		q = q[:60] + `..."`
	}
	return q
}

// releaseManifest holds a manifest to the SDK's publish rules and returns the
// index record of the same bytes, and whether it is a theme bundle.
func releaseManifest(r io.Reader) (record types.PluginMeta, themeBundle bool, err error) {
	data, err := io.ReadAll(io.LimitReader(r, types.MaxManifestBytes+1))
	if err != nil {
		return record, false, err
	}
	if len(data) > types.MaxManifestBytes {
		return record, false, fmt.Errorf("manifest exceeds %d bytes", types.MaxManifestBytes)
	}
	var manifest config.PluginMeta
	if err := manifest.Load(bytes.NewReader(data)); err != nil {
		return record, false, err
	}
	if err := manifest.ValidatePublish(); err != nil {
		return record, false, err
	}
	err = record.Load(bytes.NewReader(data))
	return record, manifest.IsThemeBundle(), err
}

func fileMetadata(name string) (types.PluginMeta, error) {
	file, err := os.Open(name)
	if err != nil {
		return types.PluginMeta{}, err
	}
	defer file.Close()
	metadata, _, err := releaseManifest(file)
	return metadata, err
}

// openArchive opens a regular file of at most limit compressed bytes.
func openArchive(name string, limit int64) (*os.File, int64, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit) {
		err = fmt.Errorf("expected an archive that is a regular file of at most %d bytes", limit)
	}
	if err != nil {
		file.Close()
		return nil, 0, err
	}
	return file, info.Size(), nil
}

func archiveMetadata(name string) (types.PluginMeta, error) {
	var metadata types.PluginMeta
	file, compressed, err := openArchive(name, types.MaxArchiveBytes)
	if err != nil {
		return metadata, err
	}
	defer file.Close()
	var themeBundle bool
	expanded, err := readArchiveManifest(file, types.MaxArchiveBytes, func(r io.Reader) (err error) {
		metadata, themeBundle, err = releaseManifest(r)
		return err
	})
	if err == nil && themeBundle && max(compressed, expanded) > types.MaxDataArchiveBytes {
		err = fmt.Errorf("theme bundle exceeds %d bytes", types.MaxDataArchiveBytes)
	}
	return metadata, err
}

// readArchiveManifest passes the only root manifest to read and returns the sum
// of the member sizes. It refuses an archive that must not be published: one
// that expands past limit bytes or holds more than types.MaxDataFiles members,
// a member path that leaves the archive, and anything but files and
// directories. Nothing is extracted.
func readArchiveManifest(archive io.Reader, limit int64, read func(io.Reader) error) (int64, error) {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return 0, err
	}
	defer gz.Close()
	stream := &io.LimitedReader{R: gz, N: limit + 1}
	tr := tar.NewReader(stream)
	tooLarge := fmt.Errorf("expanded archive exceeds %d bytes", limit)
	found := false
	var size int64
	for members := 1; ; members++ {
		hdr, err := tr.Next()
		if stream.N == 0 {
			return 0, tooLarge
		}
		if err == io.EOF {
			if !found {
				return 0, fmt.Errorf("missing plugin.yaml")
			}
			return size, nil
		}
		if err != nil {
			return 0, err
		}
		if members > types.MaxDataFiles {
			return 0, fmt.Errorf("archive has more than %d members", types.MaxDataFiles)
		}
		// The host also runs on Windows, where a backslash separates segments.
		name := strings.ReplaceAll(hdr.Name, `\`, "/")
		if leavesArchive(name) {
			return 0, fmt.Errorf("archive member %s: path leaves the archive", quoted(hdr.Name))
		}
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeXGlobalHeader:
		default:
			return 0, fmt.Errorf("archive member %s is not a regular file or directory", quoted(hdr.Name))
		}
		// A sparse member can claim more than the stream carries.
		if hdr.Size > limit-size {
			return 0, tooLarge
		}
		size += hdr.Size
		// Every spelling the host would extract over the manifest counts.
		if path.Clean(name) != "plugin.yaml" {
			continue
		}
		if found {
			return 0, fmt.Errorf("duplicate plugin.yaml in archive")
		}
		if hdr.Typeflag != tar.TypeReg {
			return 0, fmt.Errorf("plugin.yaml is not a regular file")
		}
		if hdr.Size > types.MaxManifestBytes {
			return 0, fmt.Errorf("manifest exceeds %d bytes", types.MaxManifestBytes)
		}
		if err := read(tr); err != nil {
			return 0, err
		}
		found = true
	}
}

func leavesArchive(name string) bool {
	if path.IsAbs(name) || len(name) > 1 && name[1] == ':' {
		return true
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}
