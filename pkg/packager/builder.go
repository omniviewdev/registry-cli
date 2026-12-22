package packager

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// buildEnvKeys are the environment variables a build process gets. A build runs
// the author's code, so everything else stays with the CLI: the registry key and
// the storage credentials among it.
var buildEnvKeys = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "TMPDIR": true, "TMP": true, "TEMP": true,
	"XDG_CACHE_HOME": true, "XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true,
	// Windows
	"USERPROFILE": true, "APPDATA": true, "LOCALAPPDATA": true, "PROGRAMDATA": true, "PROGRAMFILES": true,
	"SYSTEMROOT": true, "SYSTEMDRIVE": true, "COMSPEC": true, "PATHEXT": true,
	// Go and cgo
	"GOPATH": true, "GOROOT": true, "GOCACHE": true, "GOMODCACHE": true, "GOENV": true, "GOFLAGS": true,
	"GOWORK": true, "GOTOOLCHAIN": true, "GOPROXY": true, "GONOPROXY": true, "GOPRIVATE": true,
	"GOSUMDB": true, "GONOSUMDB": true, "GOINSECURE": true, "GOAMD64": true, "GOARM64": true,
	"CGO_ENABLED": true, "CC": true, "CXX": true, "CGO_CFLAGS": true, "CGO_LDFLAGS": true,
	"SDKROOT": true, "DEVELOPER_DIR": true,
	// Node and pnpm
	"NODE_ENV": true, "NODE_OPTIONS": true, "PNPM_HOME": true, "COREPACK_HOME": true, "CI": true,
	// Network
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true,
}

// buildEnv is the allowlisted part of the CLI's environment, then extra. It is
// never nil, which exec would read as "inherit everything".
func buildEnv(extra ...string) []string {
	env := make([]string, 0, len(buildEnvKeys)+len(extra))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if buildEnvKeys[strings.ToUpper(key)] {
			env = append(env, entry)
		}
	}
	return append(env, extra...)
}

type BuildResult struct {
	Platform  Platform
	OutputDir string
	Err       error
}

// buildAll builds binaries concurrently and runs the UI build once.
func buildAll(pluginDir, outdir string, platforms []Platform) []BuildResult {
	results := make([]BuildResult, len(platforms))
	active := make([]Platform, 0, len(platforms))
	for i, plat := range platforms {
		dir := filepath.Join(outdir, plat.Key())
		results[i] = BuildResult{Platform: plat, OutputDir: dir}
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0755); err != nil {
			results[i].Err = fmt.Errorf("create platform output directory: %w", err)
			continue
		}
		active = append(active, plat)
	}
	if len(active) == 0 {
		return results
	}

	// Build UI once, alongside the platform builds.
	uiErrChan := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := buildUIAndCopy(pluginDir, active, outdir)
		uiErrChan <- err
	}()

	for i := range results {
		if results[i].Err != nil {
			continue
		}
		wg.Add(1)
		go func(result *BuildResult) {
			defer wg.Done()
			result.Err = buildBinary(pluginDir, result.OutputDir, result.Platform)
		}(&results[i])
	}

	wg.Wait()

	if err := <-uiErrChan; err != nil {
		for i := range results {
			if results[i].Err == nil {
				results[i].Err = fmt.Errorf("UI build failed: %w", err)
			}
		}
	}

	return results
}

func buildBinary(pluginDir, output string, plat Platform) error {
	binName := "plugin"
	if plat.OS == "windows" {
		binName += ".exe"
	}
	outPath := filepath.Join(output, "bin", binName)

	fmt.Printf("Building binary for %s...\n", plat.Key())

	cmd := exec.Command("go", "build", "-o", outPath, "./pkg")
	cmd.Dir = pluginDir
	cmd.Env = buildEnv("GOOS="+plat.OS, "GOARCH="+plat.Arch)

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("binary build failed for %s: %w\n%s", plat.Key(), err, string(out))
	}
	fmt.Printf("✅ Built binary for %s\n", plat.Key())
	return nil
}

func buildUIAndCopy(pluginDir string, platforms []Platform, outdir string) error {
	fmt.Printf("Building ui...\n")

	uiPath := filepath.Join(pluginDir, "ui")

	// Run `pnpm run build`
	cmd := exec.Command("pnpm", "run", "build")
	cmd.Dir = uiPath
	cmd.Env = buildEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("UI build error: %s\n%s", err, out)
	}

	// Copy dist/assets/* into each platform dir
	srcAssets := filepath.Join(uiPath, "dist", "assets")
	root, err := os.OpenRoot(uiPath)
	if err != nil {
		return fmt.Errorf("open UI source: %w", err)
	}
	defer root.Close()

	for _, plat := range platforms {
		destAssets := filepath.Join(outdir, plat.Key(), "assets")
		if err := os.MkdirAll(destAssets, 0755); err != nil {
			return fmt.Errorf("failed to create assets dir: %w", err)
		}

		err := filepath.Walk(srcAssets, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(srcAssets, path)
			name, _ := filepath.Rel(uiPath, path)
			return copyAsset(root, filepath.ToSlash(name), filepath.Join(destAssets, rel))
		})
		if err != nil {
			return fmt.Errorf("failed to copy UI to %s: %w", plat.Key(), err)
		}
	}
	fmt.Println("✅ Built and distributed UI assets")
	return nil
}

// copyAsset copies a built asset. A link, at the file or above it, is refused:
// it would carry a file from outside the source into the archive.
func copyAsset(root *os.Root, name, dest string) error {
	in, err := openPackageInput(root, name)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
