package packager

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
)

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
	cmd.Env = append(os.Environ(), "GOOS="+plat.OS, "GOARCH="+plat.Arch)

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
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("UI build error: %s\n%s", err, out)
	}

	// Copy dist/assets/* into each platform dir
	srcAssets := filepath.Join(uiPath, "dist", "assets")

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
			dest := filepath.Join(destAssets, rel)
			return copyPackageFile(path, dest)
		})
		if err != nil {
			return fmt.Errorf("failed to copy UI to %s: %w", plat.Key(), err)
		}
	}
	fmt.Println("✅ Built and distributed UI assets")
	return nil
}
