package types

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

const MaxManifestBytes = 256 << 10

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

func LoadMetadata(path string) (PluginMeta, error) {
	file, err := os.Open(path)
	if err != nil {
		return PluginMeta{}, err
	}
	defer file.Close()
	var meta PluginMeta
	err = meta.Load(file)
	return meta, err
}
