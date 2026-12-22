package packager

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
	"github.com/omniviewdev/registry-cli/pkg/types"
	"gopkg.in/yaml.v3"
)

const (
	maxPackageDocBytes = 256 << 10
	maxDataFiles       = 4096
	maxDataBytes       = 64 << 20
)

type packageInputs struct {
	meta           config.PluginMeta
	stage          string
	names          []string
	usedBytes      int
	versionChanged bool
	portable       bool
}

func stagePackageFiles(root *os.Root, stage, version string) (packageInputs, error) {
	inputs := packageInputs{stage: stage}
	data, err := readPackageInput(root, "plugin.yaml", types.MaxManifestBytes)
	if err != nil {
		return inputs, err
	}
	meta := &inputs.meta
	if err := meta.Load(bytes.NewReader(data)); err != nil {
		return inputs, fmt.Errorf("read manifest: %w", err)
	}
	if version != "" && version != meta.Version {
		data, err = withManifestVersion(data, version)
		if err != nil {
			return inputs, fmt.Errorf("set package version in plugin.yaml: %w", err)
		}
		if len(data) > types.MaxManifestBytes {
			return inputs, fmt.Errorf("version-stamped plugin.yaml exceeds %d bytes", types.MaxManifestBytes)
		}
		*meta = config.PluginMeta{}
		if err := meta.Load(bytes.NewReader(data)); err != nil {
			return inputs, fmt.Errorf("read version-stamped manifest: %w", err)
		}
		inputs.versionChanged = true
	}
	inputs.portable = meta.IsThemeBundle()
	if err := meta.ValidatePublish(); err != nil {
		return inputs, err
	}
	if err := validateVisuals(meta); err != nil {
		return inputs, err
	}
	if err := inputs.addFile("plugin.yaml", data); err != nil {
		return inputs, err
	}
	if meta.Themes != nil {
		if err := inputs.stageThemeFamilies(root); err != nil {
			return inputs, err
		}
	}
	if meta.Visuals != nil {
		if err := inputs.stageVisualPacks(root); err != nil {
			return inputs, err
		}
	}
	if inputs.portable {
		for _, name := range []string{"README.md", "LICENSE"} {
			data, err := readPackageInput(root, name, maxPackageDocBytes)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return inputs, err
			}
			if err := theme.ValidateArchiveText(data); err != nil {
				return inputs, fmt.Errorf("invalid package document %q: %w", name, err)
			}
			if err := inputs.addFile(name, data); err != nil {
				return inputs, err
			}
		}
	}
	return inputs, nil
}

func (p *packageInputs) stageThemeFamilies(root *os.Root) error {
	families := p.meta.Themes.Families
	seen := make(map[string]string, len(families))
	for _, name := range families {
		data, err := readPackageInput(root, name, theme.MaxFileSize)
		if err != nil {
			return err
		}
		family, err := theme.ParseFamily(p.meta.ID, data)
		if err != nil {
			return fmt.Errorf("theme family %q: %w", name, err)
		}
		if first, duplicate := seen[family.ID]; duplicate {
			return fmt.Errorf("theme family %q repeats family ID %q from %q", name, family.ID, first)
		}
		seen[family.ID] = name
		if err := p.addFile(name, data); err != nil {
			return err
		}
	}
	return nil
}

func (p *packageInputs) addFile(name string, data []byte) error {
	if p.portable {
		if len(p.names) == maxDataFiles {
			return fmt.Errorf("data package exceeds %d files", maxDataFiles)
		}
		p.usedBytes += len(data)
		if p.usedBytes > maxDataBytes {
			return fmt.Errorf("data package exceeds %d bytes", maxDataBytes)
		}
	}
	dest := filepath.Join(p.stage, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return fmt.Errorf("stage package input %q: %w", name, err)
	}
	file, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return fmt.Errorf("stage package input %q: %w", name, err)
	}
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("stage package input %q: %w", name, err)
	}
	p.names = append(p.names, name)
	return nil
}

func openPackageInput(root *os.Root, name string) (*os.File, error) {
	local, err := filepath.Localize(name)
	if err != nil {
		return nil, fmt.Errorf("inspect package input %q: %w", name, err)
	}
	for i := strings.IndexByte(name, '/'); i >= 0; {
		dir := name[:i]
		info, err := root.Lstat(filepath.FromSlash(dir))
		if err != nil {
			return nil, fmt.Errorf("inspect package directory %q: %w", dir, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("package directory %q must be a directory, not a symlink or file", dir)
		}
		next := strings.IndexByte(name[i+1:], '/')
		if next < 0 {
			break
		}
		i += next + 1
	}
	info, err := root.Lstat(local)
	if err != nil {
		return nil, fmt.Errorf("inspect package input %q: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("package input %q must be a regular file, not a symlink or special file", name)
	}
	file, err := root.Open(local)
	if err != nil {
		return nil, fmt.Errorf("open package input %q: %w", name, err)
	}
	return file, nil
}

func readPackageInput(root *os.Root, name string, limit int) ([]byte, error) {
	file, err := openPackageInput(root, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("read package input %q: %w", name, err)
	}
	if len(data) > limit {
		return nil, fmt.Errorf("package input %q exceeds %d bytes", name, limit)
	}
	return data, nil
}

// withManifestVersion rewrites the version of a manifest that Load accepted,
// keeping the author's comments and order.
func withManifestVersion(data []byte, version string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	mapping := doc.Content[0]
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "version" {
			node := mapping.Content[i+1]
			node.Kind, node.Tag, node.Value, node.Alias = yaml.ScalarNode, "!!str", version, nil
			return yaml.Marshal(&doc)
		}
	}
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "version"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: version})
	return yaml.Marshal(&doc)
}
