package packager

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

type PackOpts struct {
	PluginDir  string
	Version    string
	OutDir     string
	Clean      bool
	RequireAll bool
}

type PackResult struct {
	Metadata  *config.PluginMeta
	Artifacts map[string]string
}

// RunPackCommand packages a plugin and reports only artifacts from this run.
func RunPackCommand(opts PackOpts) (*PackResult, error) {
	if opts.OutDir == "" {
		return nil, fmt.Errorf("output directory cannot be empty")
	}
	pluginDir, err := filepath.Abs(opts.PluginDir)
	if err != nil {
		return nil, err
	}
	outDir := filepath.Clean(opts.OutDir)
	if !filepath.IsAbs(outDir) {
		outDir = filepath.Join(pluginDir, outDir)
	}
	pluginDir, err = filepath.EvalSymlinks(pluginDir)
	if err != nil {
		return nil, fmt.Errorf("resolve plugin source: %w", err)
	}
	resolvedOut, err := resolveOutputPath(outDir)
	if err != nil {
		return nil, fmt.Errorf("resolve output directory %q: %w", outDir, err)
	}
	if containsPath(resolvedOut, pluginDir) {
		return nil, fmt.Errorf("output directory %q must not contain the plugin source", outDir)
	}

	root, err := os.OpenRoot(pluginDir)
	if err != nil {
		return nil, fmt.Errorf("open plugin source: %w", err)
	}
	defer root.Close()
	files, err := os.MkdirTemp("", "registry-plugin-*")
	if err != nil {
		return nil, fmt.Errorf("create package staging directory: %w", err)
	}
	defer os.RemoveAll(files)
	inputs, err := stagePackageFiles(root, files, opts.Version)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return nil, fmt.Errorf("create output directory %q: %w", outDir, err)
	}

	targets := []Platform{
		{"darwin", "amd64"}, {"darwin", "arm64"},
		{"linux", "amd64"}, {"linux", "arm64"},
		{"windows", "amd64"}, {"windows", "arm64"},
	}
	result := &PackResult{
		Metadata:  &inputs.meta,
		Artifacts: make(map[string]string, len(targets)),
	}
	if inputs.portable {
		err = packageData(files, outDir, targets, result.Artifacts)
	} else {
		err = packageCode(pluginDir, outDir, &inputs, opts.RequireAll, targets, result.Artifacts)
	}
	if err != nil {
		return nil, err
	}
	for _, target := range targets {
		key := target.Key()
		if out := result.Artifacts[key]; out != "" {
			fmt.Printf("Packaged %s → %s\n", key, out)
		} else if opts.Clean {
			if err := removeStaleOutput(filepath.Join(outDir, key+".tar.gz")); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

func packageData(files, outDir string, targets []Platform, artifacts map[string]string) error {
	first := filepath.Join(outDir, targets[0].Key()+".tar.gz")
	if err := tarGz(files, first); err != nil {
		return fmt.Errorf("compress data package: %w", err)
	}
	artifacts[targets[0].Key()] = first
	for _, target := range targets[1:] {
		out := filepath.Join(outDir, target.Key()+".tar.gz")
		if err := copyOutput(first, out); err != nil {
			return fmt.Errorf("write data package for %s: %w", target.Key(), err)
		}
		if err := copyOutput(first+".sha256", out+".sha256"); err != nil {
			return fmt.Errorf("write data checksum for %s: %w", target.Key(), err)
		}
		artifacts[target.Key()] = out
	}
	return nil
}

func packageCode(pluginDir, outDir string, inputs *packageInputs, requireAll bool, targets []Platform, artifacts map[string]string) error {
	files := inputs.stage
	if inputs.versionChanged {
		stage, cleanup, err := stageBuildSource(pluginDir, filepath.Join(files, "plugin.yaml"))
		if err != nil {
			return fmt.Errorf("stage build with version %s: %w", inputs.meta.Version, err)
		}
		defer cleanup()
		pluginDir = stage
	}

	// Build into a private directory, never into an existing platform directory.
	builds := buildAll(pluginDir, filepath.Join(files, "products"), targets)
	var failures []error
	for _, build := range builds {
		if build.Err != nil {
			failure := fmt.Errorf("build failed for %s: %w", build.Platform.Key(), build.Err)
			fmt.Println(failure)
			failures = append(failures, failure)
		}
	}
	if len(failures) == len(targets) {
		return fmt.Errorf("no platform artifacts produced: %w", errors.Join(failures...))
	}
	if requireAll && len(failures) > 0 {
		return fmt.Errorf("cannot publish without every target: %w", errors.Join(failures...))
	}
	for _, build := range builds {
		if build.Err != nil {
			continue
		}
		key := build.Platform.Key()
		for _, name := range inputs.names {
			if err := copyPackageFile(filepath.Join(files, name), filepath.Join(build.OutputDir, name)); err != nil {
				return fmt.Errorf("stage %s for %s: %w", name, key, err)
			}
		}
		out := filepath.Join(outDir, key+".tar.gz")
		if err := tarGz(build.OutputDir, out); err != nil {
			return fmt.Errorf("compress package for %s: %w", key, err)
		}
		artifacts[key] = out
	}
	return nil
}

func removeStaleOutput(archive string) error {
	for _, path := range []string{archive, archive + ".sha256"} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect stale package output %q: %w", path, err)
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("cannot clean stale package output %q: not a regular file or symlink", path)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove stale package output %q: %w", path, err)
		}
	}
	return nil
}

// Resolve existing ancestors before comparing the source and output paths.
func resolveOutputPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	resolved, err = resolveOutputPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, filepath.Base(path)), nil
}

func containsPath(dir, file string) bool {
	rel, err := filepath.Rel(dir, file)
	return err == nil && filepath.IsLocal(rel)
}

func copyPackageFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return CopyFile(src, dst)
}
