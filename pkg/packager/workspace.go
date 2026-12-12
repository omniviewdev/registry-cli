package packager

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Build in a disposable sibling so relative references to other projects keep
// working. Never swap plugin.yaml in the author's checkout.
func stageBuildSource(pluginDir, manifest string) (string, func(), error) {
	stage, err := os.MkdirTemp(filepath.Dir(pluginDir), ".registry-build-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(stage) }
	err = filepath.WalkDir(pluginDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(pluginDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		dest := filepath.Join(stage, rel)
		if rel == "plugin.yaml" {
			return CopyFile(manifest, dest)
		}
		if entry.IsDir() {
			return os.Mkdir(dest, 0755)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) && containsPath(pluginDir, target) {
				suffix, _ := filepath.Rel(pluginDir, target)
				target = filepath.Join(stage, suffix)
			}
			return os.Symlink(target, dest)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("cannot stage non-regular build input %q", rel)
		}
		if err := CopyFile(path, dest); err != nil {
			return err
		}
		return os.Chmod(dest, info.Mode().Perm()|0600)
	})
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return stage, cleanup, nil
}
