package pkg

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"reflect"

	"github.com/omniviewdev/registry-cli/pkg/types"
)

// ReleaseMetadata checks every requested archive before upload. The archive,
// not a mutable source manifest, supplies the indexed metadata.
func ReleaseMetadata(opts types.PublishOpts) (types.PluginMeta, error) {
	var metadata types.PluginMeta
	releases := opts.ToReleases()
	if len(releases) == 0 {
		return metadata, fmt.Errorf("no platform archives supplied for publication")
	}
	for i, release := range releases {
		candidate, err := archiveMetadata(release.Path)
		if err != nil {
			return metadata, fmt.Errorf("read plugin.yaml in %s archive %q: %w", release.OSArch(), release.Path, err)
		}
		if candidate.ID != opts.Plugin || candidate.Version != opts.Version {
			return metadata, fmt.Errorf("%s archive declares %q version %q, want %q version %q", release.OSArch(), candidate.ID, candidate.Version, opts.Plugin, opts.Version)
		}
		if i == 0 {
			metadata = candidate
		} else if !reflect.DeepEqual(metadata, candidate) {
			return metadata, fmt.Errorf("%s archive plugin.yaml differs from %s archive metadata", release.OSArch(), releases[0].OSArch())
		}
	}
	if opts.MetadataPath != "" {
		explicit, err := types.LoadMetadata(opts.MetadataPath)
		if err != nil {
			return metadata, fmt.Errorf("read --metadata %q: %w", opts.MetadataPath, err)
		}
		if !reflect.DeepEqual(metadata, explicit) {
			return metadata, fmt.Errorf("--metadata %q does not match archived plugin.yaml (archive: %q version %q; metadata file: %q version %q)", opts.MetadataPath, metadata.ID, metadata.Version, explicit.ID, explicit.Version)
		}
	}
	return metadata, nil
}

func archiveMetadata(path string) (types.PluginMeta, error) {
	file, err := os.Open(path)
	if err != nil {
		return types.PluginMeta{}, err
	}
	defer file.Close()
	var metadata types.PluginMeta
	err = readArchiveManifest(file, 0, metadata.Load)
	return metadata, err
}

// readArchiveManifest passes the only root manifest to read. A nonzero
// expandedLimit caps the decompressed stream, including other tar members.
func readArchiveManifest(archive io.Reader, expandedLimit int64, read func(io.Reader) error) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	var source io.Reader = gz
	var limit *io.LimitedReader
	if expandedLimit > 0 {
		limit = &io.LimitedReader{R: gz, N: expandedLimit + 1}
		source = limit
	}
	tr := tar.NewReader(source)
	found := false
	for {
		hdr, err := tr.Next()
		if limit != nil && limit.N == 0 {
			return fmt.Errorf("expanded archive exceeds %d bytes", expandedLimit)
		}
		if err == io.EOF {
			if !found {
				return fmt.Errorf("missing plugin.yaml")
			}
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Name != "plugin.yaml" && hdr.Name != "./plugin.yaml" {
			continue
		}
		if found {
			return fmt.Errorf("duplicate plugin.yaml in archive")
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("plugin.yaml is not a regular file")
		}
		if hdr.Size > types.MaxManifestBytes {
			return fmt.Errorf("manifest exceeds %d bytes", types.MaxManifestBytes)
		}
		if err := read(tr); err != nil {
			return err
		}
		found = true
	}
}
