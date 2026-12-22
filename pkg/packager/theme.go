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
	maxDataBytes       = 64 << 20
)

// inputError is a refused package input. reason holds no path, for a caller
// that names the manifest key instead of the declared path.
type inputError struct {
	message, reason string
	cause           error
}

func (e *inputError) Error() string { return e.message }

func (e *inputError) Unwrap() error { return e.cause }

func inputFailure(message string, err error) error {
	reason := "cannot be read"
	if errors.Is(err, os.ErrNotExist) {
		reason = "file not found"
	}
	return &inputError{message: fmt.Sprintf("%s: %v", message, err), reason: reason, cause: err}
}

// atKey reports a refused input by the manifest key that declares it.
func atKey(key string, err error) error {
	var refused *inputError
	if errors.As(err, &refused) {
		return fmt.Errorf("%s: %s", key, refused.reason)
	}
	return fmt.Errorf("%s: %w", key, err)
}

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
	seen := make(map[string]int, len(families))
	for i, name := range families {
		key := fmt.Sprintf("themes.families[%d]", i)
		data, err := readPackageInput(root, name, theme.MaxFileSize)
		if err != nil {
			return atKey(key, err)
		}
		family, err := theme.ParseFamily(p.meta.ID, data)
		if err != nil {
			return atKey(key, err)
		}
		if first, duplicate := seen[family.ID]; duplicate {
			return fmt.Errorf("%s repeats the family id of themes.families[%d]", key, first)
		}
		seen[family.ID] = i
		if err := p.addFile(name, data); err != nil {
			return err
		}
	}
	return nil
}

func (p *packageInputs) addFile(name string, data []byte) error {
	if p.portable {
		if len(p.names) == types.MaxDataFiles {
			return fmt.Errorf("data package exceeds %d files", types.MaxDataFiles)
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
		return nil, inputFailure(fmt.Sprintf("inspect package input %q", name), err)
	}
	for i := strings.IndexByte(name, '/'); i >= 0; {
		dir := name[:i]
		info, err := root.Lstat(filepath.FromSlash(dir))
		if err != nil {
			return nil, inputFailure(fmt.Sprintf("inspect package directory %q", dir), err)
		}
		if !info.IsDir() {
			return nil, &inputError{
				message: fmt.Sprintf("package directory %q must be a directory, not a symlink or file", dir),
				reason:  "its directory must be a directory, not a symlink or file",
			}
		}
		next := strings.IndexByte(name[i+1:], '/')
		if next < 0 {
			break
		}
		i += next + 1
	}
	info, err := root.Lstat(local)
	if err != nil {
		return nil, inputFailure(fmt.Sprintf("inspect package input %q", name), err)
	}
	if !info.Mode().IsRegular() {
		const reason = "must be a regular file, not a symlink or special file"
		return nil, &inputError{message: fmt.Sprintf("package input %q %s", name, reason), reason: reason}
	}
	file, err := root.Open(local)
	if err != nil {
		return nil, inputFailure(fmt.Sprintf("open package input %q", name), err)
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
		return nil, inputFailure(fmt.Sprintf("read package input %q", name), err)
	}
	if len(data) > limit {
		reason := fmt.Sprintf("exceeds %d bytes", limit)
		return nil, &inputError{message: fmt.Sprintf("package input %q %s", name, reason), reason: reason}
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
