package packager

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func tarGz(sourceDir, outPath string) error {
	hasher := sha256.New()
	if err := replaceOutput(outPath, func(out io.Writer) error {
		gz := gzip.NewWriter(io.MultiWriter(out, hasher))
		defer gz.Close()
		tw := tar.NewWriter(gz)
		defer tw.Close()
		add := func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			relPath, err := filepath.Rel(sourceDir, path)
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("cannot archive non-regular file %q", relPath)
			}
			header, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			header.Name = filepath.ToSlash(relPath)
			if err := tw.WriteHeader(header); err != nil {
				return err
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(tw, f)
			return err
		}
		// publish reads the manifest before it allows a large archive, so it goes first.
		manifest := filepath.Join(sourceDir, "plugin.yaml")
		info, err := os.Lstat(manifest)
		if err := add(manifest, info, err); err != nil {
			return err
		}
		if err := filepath.Walk(sourceDir, func(path string, info os.FileInfo, err error) error {
			if path == manifest {
				return nil
			}
			return add(path, info, err)
		}); err != nil {
			return err
		}
		if err := tw.Close(); err != nil {
			return err
		}
		return gz.Close()
	}); err != nil {
		return err
	}
	checksum := hex.EncodeToString(hasher.Sum(nil))
	return replaceOutput(outPath+".sha256", func(out io.Writer) error {
		_, err := io.WriteString(out, checksum)
		return err
	})
}

func copyOutput(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return replaceOutput(dst, func(out io.Writer) error {
		_, err := io.Copy(out, in)
		return err
	})
}

// Rename a fresh file rather than truncating a destination that may be a link.
func replaceOutput(path string, write func(io.Writer) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".registry-cli-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := write(file); err != nil {
		return err
	}
	if err := file.Chmod(0644); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
