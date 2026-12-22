package types

import (
	"bytes"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

const MaxManifestBytes = 256 << 10

// Bounds on a package archive. A data package keeps the first two; a code
// archive carries binaries and is bounded by what the host extracts.
const (
	// MaxDataFiles bounds the files of a data package and the members of any archive.
	MaxDataFiles = 4096
	// MaxDataArchiveBytes bounds a theme bundle, compressed and expanded.
	MaxDataArchiveBytes = 72 << 20
	// MaxArchiveBytes is the host's MaxPluginSize.
	MaxArchiveBytes = 1 << 30
)

// ReadManifest accepts exactly one YAML document rooted in a mapping.
func ReadManifest(r io.Reader) ([]byte, *yaml.Node, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxManifestBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > MaxManifestBytes {
		return nil, nil, fmt.Errorf("manifest exceeds %d bytes", MaxManifestBytes)
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if err := d.Decode(&doc); err != nil && err != io.EOF {
		return nil, nil, fmt.Errorf("decode manifest: %w", err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("manifest must be a YAML mapping")
	}
	if err := d.Decode(&extra); err != io.EOF {
		if err != nil {
			return nil, nil, fmt.Errorf("decode trailing YAML: %w", err)
		}
		return nil, nil, fmt.Errorf("manifest must contain exactly one YAML document")
	}
	return data, &doc, nil
}
