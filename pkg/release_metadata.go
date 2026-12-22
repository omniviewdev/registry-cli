package pkg

import (
	"archive/tar"
	"bufio"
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
	"golang.org/x/text/cases"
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
	err = readArchiveManifest(file, types.MaxArchiveBytes, func(r io.Reader) (bool, error) {
		var err error
		metadata, themeBundle, err = releaseManifest(r)
		return themeBundle, err
	})
	if err == nil && themeBundle && compressed > types.MaxDataArchiveBytes {
		err = fmt.Errorf("theme bundle exceeds %d bytes", types.MaxDataArchiveBytes)
	}
	return metadata, err
}

// readArchiveManifest passes the only root manifest to read, which reports
// whether the archive is a theme bundle. It refuses an archive that must not be
// published: more than types.MaxDataFiles members, a member path that leaves
// the archive or that a case-insensitive host takes for an earlier one, and
// anything but files and directories. Nothing is extracted.
//
// The expanded stream, headers, padding and what follows the tar's end
// included, keeps to limit. Once the manifest names a theme bundle, the whole
// stream, what came before the manifest included, keeps to
// types.MaxDataArchiveBytes. The manifest may be anywhere: tar writes members in
// directory order. The archive is one gzip member: after it only zero padding
// may follow.
func readArchiveManifest(archive io.Reader, limit int64, read func(io.Reader) (themeBundle bool, err error)) error {
	// gzip reads a byte reader no further than its member.
	compressed := bufio.NewReader(archive)
	gz, err := gzip.NewReader(compressed)
	if err != nil {
		return err
	}
	defer gz.Close()
	gz.Multistream(false)
	budget := limit
	stream := &io.LimitedReader{R: gz, N: budget + 1}
	tr := tar.NewReader(stream)
	tooLarge := func() error {
		return fmt.Errorf("expanded archive exceeds %d bytes", budget)
	}
	found := false
	fold := cases.Fold()
	paths := make(map[string]struct{})
	var size int64
	for members := 1; ; members++ {
		hdr, err := tr.Next()
		if stream.N == 0 {
			return tooLarge()
		}
		if err == io.EOF {
			if !found {
				return fmt.Errorf("missing plugin.yaml")
			}
			// The gzip checksum is verified only at the end of its stream.
			if _, err := io.Copy(io.Discard, stream); err != nil {
				return err
			}
			if stream.N == 0 {
				return tooLarge()
			}
			return onlyPadding(compressed)
		}
		if err != nil {
			return err
		}
		if members > types.MaxDataFiles {
			return fmt.Errorf("archive has more than %d members", types.MaxDataFiles)
		}
		// The host also runs on Windows, where a backslash separates segments.
		name := strings.ReplaceAll(hdr.Name, `\`, "/")
		if leavesArchive(name) {
			return fmt.Errorf("archive member %s: path leaves the archive", quoted(hdr.Name))
		}
		switch hdr.Typeflag {
		case tar.TypeXGlobalHeader:
			continue // Metadata of the stream, not a file.
		case tar.TypeReg, tar.TypeDir:
		default:
			return fmt.Errorf("archive member %s is not a regular file or directory", quoted(hdr.Name))
		}
		// A sparse member can claim more than the stream carries.
		if hdr.Size > budget-size {
			return tooLarge()
		}
		size += hdr.Size
		// Every spelling the host would extract over an earlier member counts.
		name = path.Clean(name)
		key := fold.String(name)
		if _, duplicate := paths[key]; duplicate {
			if key == "plugin.yaml" {
				return fmt.Errorf("duplicate plugin.yaml in archive")
			}
			return fmt.Errorf("archive member %s repeats the path of an earlier member", quoted(hdr.Name))
		}
		paths[key] = struct{}{}
		if name != "plugin.yaml" {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("plugin.yaml is not a regular file")
		}
		if hdr.Size > types.MaxManifestBytes {
			return fmt.Errorf("manifest exceeds %d bytes", types.MaxManifestBytes)
		}
		themeBundle, err := read(tr)
		if err != nil {
			return err
		}
		found = true
		if themeBundle {
			consumed := budget + 1 - stream.N
			budget = types.MaxDataArchiveBytes
			if max(consumed, size) > budget {
				return tooLarge()
			}
			stream.N = budget + 1 - consumed
		}
	}
}

// onlyPadding reads r to its end and refuses any byte that is not zero: a second
// gzip member, or other data the scan did not see.
func onlyPadding(r io.ByteReader) error {
	for {
		b, err := r.ReadByte()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if b != 0 {
			return fmt.Errorf("archive has data after the gzip stream")
		}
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
