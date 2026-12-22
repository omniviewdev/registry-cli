package packager

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/theme"
)

const publishManifest = `id: arctic
name: Arctic
version: 1.0.0
description: An arctic palette.
repository: https://example.test/arctic
website: https://example.test
maintainers: [{name: Arctic Authors, email: authors@example.test}]
`

const (
	arcticFamilyPath = "themes/arctic.theme.json"
	arcticFamilyJSON = `{"schema":"omniview.theme/v1","contract":3,"id":"arctic","name":"Arctic","variants":[{"id":"night","name":"Night","scheme":"dark","extends":"builtin:void","colors":{"accent":"#81A1C1"}}]}`
	arcticVisualPath = "visuals/sets/arctic.json"
	arcticVisualJSON = `{"schema":"omniview.visuals/v1","id":"arctic/icons","assets":[{"id":"icicle","file":"icons/icicle.svg","mode":"mask"}]}`
	arcticAssetPath  = "visuals/sets/icons/icicle.svg"
	arcticAssetSVG   = `<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0h4L2 4z"/></svg>`

	themesDeclaration  = "themes: {families: [" + arcticFamilyPath + "]}\n"
	visualsDeclaration = "visuals: {packs: [" + arcticVisualPath + "]}\n"
	compoundCapability = "capabilities: [themes, visuals]\n"
)

func TestThemePackageRejectsBadInputs(t *testing.T) {
	for _, tc := range []struct {
		name        string
		declaration string
		prepare     func(*testing.T, string)
		want        string
	}{
		{"missing declaration", "capabilities: [themes]\n", nil, "themes.families"},
		{"missing capability", "capabilities: [ui]\n" + themesDeclaration, nil, "themes capability"},
		{"traversal", "capabilities: [themes]\nthemes: {families: [themes/../secret.theme.json]}\n", nil, "invalid theme family path"},
		{"duplicate", "capabilities: [themes]\nthemes: {families: [themes/arctic.theme.json, themes/arctic.theme.json]}\n", nil, "duplicate theme family path"},
		{"missing", "capabilities: [themes]\n" + themesDeclaration, nil, "themes.families[0]: file not found"},
		{"malformed", "capabilities: [themes]\n" + themesDeclaration, func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticFamilyPath), "{")
		}, "themes.families[0]: "},
		{"retired contract", "capabilities: [themes]\n" + themesDeclaration, func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticFamilyPath), strings.Replace(arcticFamilyJSON, `"contract":3`, `"contract":2`, 1))
		}, "must use schema omniview.theme/v1 and contract 3"},
		{"unknown color role", "capabilities: [themes]\n" + themesDeclaration, func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticFamilyPath), strings.Replace(arcticFamilyJSON, `"accent"`, `"not-a-role"`, 1))
		}, `themes.families[0]: variant "night": unknown color role "not-a-role"`},
		{"duplicate family ID", "capabilities: [themes]\nthemes: {families: [themes/arctic.theme.json, themes/alternate.theme.json]}\n", func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticFamilyPath), arcticFamilyJSON)
			writeTestFile(t, filepath.Join(dir, "themes", "alternate.theme.json"), arcticFamilyJSON)
		}, "themes.families[1] repeats the family id of themes.families[0]"},
		{"script document", "capabilities: [themes]\n" + themesDeclaration, func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticFamilyPath), arcticFamilyJSON)
			writeTestFile(t, filepath.Join(dir, "LICENSE"), "#!example\n")
		}, `invalid package document "LICENSE": script files are not allowed`},
		{"oversize", "capabilities: [themes]\n" + themesDeclaration, func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticFamilyPath), strings.Repeat(" ", theme.MaxFileSize+1))
		}, "exceeds 262144 bytes"},
		{"symlink", "capabilities: [themes]\n" + themesDeclaration, func(t *testing.T, dir string) {
			target := filepath.Join(t.TempDir(), "secret.theme.json")
			writeTestFile(t, target, "{}")
			if err := os.Symlink(target, filepath.Join(dir, "themes", "arctic.theme.json")); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}
		}, "must be a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "plugin.yaml"), publishManifest+tc.declaration)
			if err := os.Mkdir(filepath.Join(dir, "themes"), 0755); err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			assertPackageRejection(t, dir, tc.want)
		})
	}
}

func TestPackageRejectsInvalidRoleDeclarations(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct{ name, roles, want string }{
		{"unknown base", "roles: [{id: ice, derive: invented-role}]\n", `role "ice" derive must name a built-in color role`},
		{"unknown member", "roles: [{id: ice, derive: accent, script: x}]\n", `unknown key "script" (at roles[0].script)`},
		{"null roles", "roles: null\n", "roles must be a list"},
		{"invalid default", "roles: [{id: ice, derive: accent, default: {dark: blue}}]\n", "default.dark requires a 6- or 8-digit hex literal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "plugin.yaml"), publishManifest+"capabilities: [ui, resource]\n"+tc.roles)
			assertPackageRejection(t, dir, tc.want)
		})
	}
}

func TestCompoundPackageRejectsInvalidVisualInputs(t *testing.T) {
	for _, tc := range []struct {
		name        string
		declaration string
		pack        string
		prepare     func(*testing.T, string)
		want        string
	}{
		{"missing declaration", compoundCapability + themesDeclaration, "", nil, "nonempty visuals.packs"},
		{"missing capability", "capabilities: [themes]\n" + themesDeclaration + visualsDeclaration, "", nil, "visuals declaration requires the visuals capability"},
		{"traversal", compoundCapability + themesDeclaration + "visuals: {packs: [visuals/../pack.json]}\n", "", nil, "visuals.packs[0] must be a canonical .json path under visuals/"},
		{"pack path alias", compoundCapability + themesDeclaration + "visuals: {packs: [visuals/sets/arctic.json, visuals/sets/ARCTIC.json]}\n", "", nil, "visuals.packs[1] conflicts with visuals.packs[0]"},
		{"schema", "", strings.Replace(arcticVisualJSON, "omniview.visuals/v1", "omniview.visuals/v2", 1), nil, `schema must be "omniview.visuals/v1"`},
		{"owner", "", strings.Replace(arcticVisualJSON, "arctic/icons", "other/icons", 1), nil, "must be in plugin \"arctic\"'s namespace"},
		{"duplicate pack ID", compoundCapability + themesDeclaration + "visuals: {packs: [visuals/sets/arctic.json, visuals/sets/other.json]}\n", "", func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, "visuals", "sets", "other.json"), arcticVisualJSON)
		}, "visuals.packs[1] repeats the pack id of visuals.packs[0]"},
		{"missing asset", "", strings.Replace(arcticVisualJSON, "icicle.svg", "missing.svg", 1), nil, "visuals.packs[0]: assets[0].file: file not found"},
		{"asset traversal", "", strings.Replace(arcticVisualJSON, "icons/icicle.svg", "../../private.svg", 1), nil, "canonical relative .svg or .png path"},
		{"asset format", "", strings.Replace(arcticVisualJSON, "icicle.svg", "icicle.js", 1), nil, "canonical relative .svg or .png path"},
		{"asset mode", "", strings.Replace(arcticVisualJSON, "mask", "other", 1), nil, "mode must be mask or image"},
		{"asset path alias", "", strings.TrimSuffix(arcticVisualJSON, "]}") + `,{"id":"other","file":"icons/ICICLE.svg","mode":"mask"}]}`, nil, "conflicts with"},
		{"pack oversize", "", "", func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticVisualPath), strings.Repeat(" ", maxVisualPackBytes+1))
		}, "visuals.packs[0]: exceeds 4194304 bytes"},
		{"asset oversize", "", "", func(t *testing.T, dir string) {
			writeTestFile(t, filepath.Join(dir, arcticAssetPath), strings.Repeat(" ", maxVisualAssetBytes+1))
		}, "visuals.packs[0]: assets[0].file: exceeds 262144 bytes"},
		{"symlink directory", "", strings.Replace(arcticVisualJSON, "icons/icicle.svg", "linked/icicle.svg", 1), func(t *testing.T, dir string) {
			if err := os.Symlink("icons", filepath.Join(dir, "visuals", "sets", "linked")); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}
		}, "visuals.packs[0]: assets[0].file: its directory must be a directory, not a symlink or file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			declaration := tc.declaration
			if declaration == "" {
				declaration = compoundCapability + themesDeclaration + visualsDeclaration
			}
			pack := tc.pack
			if pack == "" {
				pack = arcticVisualJSON
			}
			writePluginFixture(t, dir, map[string]string{
				"plugin.yaml":    publishManifest + declaration,
				arcticFamilyPath: arcticFamilyJSON,
				arcticVisualPath: pack,
				arcticAssetPath:  arcticAssetSVG,
			})
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			assertPackageRejection(t, dir, tc.want)
		})
	}
}

// The archived manifest is the stamped one, so both reads apply the SDK's rules.
func TestPackageAppliesManifestRulesToStampedThemePacks(t *testing.T) {
	const declaration = "capabilities: [themes]\n" + themesDeclaration
	for _, tc := range []struct{ name, manifest, want string }{
		{"unknown key", publishManifest + declaration + "sparkle: private-value\n", `unknown key "sparkle"`},
		{"id rule", strings.Replace(publishManifest, "id: arctic", "id: private_value", 1) + declaration, "plugin.yaml: id: "},
		{"mistyped value", publishManifest + declaration + "tags: private-value\n", "cannot unmarshal field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writePluginFixture(t, dir, map[string]string{"plugin.yaml": tc.manifest, arcticFamilyPath: arcticFamilyJSON})
			_, err := RunPackCommand(PackOpts{PluginDir: dir, OutDir: "release", Version: "1.1.0"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("package error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "private") {
				t.Fatalf("package error echoes a manifest value: %v", err)
			}
		})
	}
}

func TestPackageNamesMissingPublishKeys(t *testing.T) {
	dir := t.TempDir()
	manifest := strings.Replace(publishManifest, "website: https://example.test\n", "", 1)
	writeTestFile(t, filepath.Join(dir, "plugin.yaml"), manifest+"capabilities: [ui]\n")
	assertPackageRejection(t, dir, "plugin.yaml: missing required keys: website")
}

func assertPackageRejection(t *testing.T, dir, want string) {
	t.Helper()
	_, err := RunPackCommand(PackOpts{PluginDir: dir, OutDir: "release", Clean: true})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("package error = %v, want %q", err, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "release")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid input created an output directory: %v", err)
	}
}

func TestPackageCleanProtectsSourceThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	plugin := filepath.Join(dir, "plugin")
	if err := os.Mkdir(plugin, 0755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(plugin, "plugin.yaml")
	writeTestFile(t, manifest, publishManifest+"capabilities: [ui]\n")
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	_, err := RunPackCommand(PackOpts{PluginDir: plugin, OutDir: filepath.Join(alias, "plugin"), Clean: true})
	if err == nil || !strings.Contains(err.Error(), "must not contain the plugin source") {
		t.Fatalf("unexpected package error: %v", err)
	}
	if _, err := os.Stat(manifest); err != nil {
		t.Fatalf("clean removed source manifest: %v", err)
	}
}

func TestPackageFailsWhenNoBuildSucceeds(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	t.Setenv("PATH", t.TempDir())
	writeTestFile(t, filepath.Join(dir, "plugin.yaml"), publishManifest+"capabilities: [ui]\n")
	_, err := RunPackCommand(PackOpts{PluginDir: dir, OutDir: out})
	if err == nil || !strings.Contains(err.Error(), "no platform artifacts produced") || !strings.Contains(err.Error(), "build failed for linux_arm64") {
		t.Fatalf("unexpected package error: %v", err)
	}
}

func TestThemePackageRejectsInvalidManifest(t *testing.T) {
	for _, tc := range []struct{ name, contents, want string }{
		{"empty", "# No manifest\n", "must be a mapping"},
		{"sequence", "- id: arctic\n", "must be a mapping"},
		{"extra document", publishManifest + "---\nid: other\n", "unexpected second YAML document"},
		{"oversized", "#" + strings.Repeat("x", 256<<10), "exceeds 262144 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "plugin.yaml"), tc.contents)
			_, err := RunPackCommand(PackOpts{PluginDir: dir, OutDir: "release", Version: "1.1.0"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("package error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestThemePackageReplacesDestinationLinksWithoutChangingTargets(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	manifest := publishManifest + "capabilities: [themes]\nthemes: {families: [themes/arctic.theme.json]}\n"
	source := filepath.Join(dir, "plugin.yaml")
	writeTestFile(t, source, manifest)
	if err := os.Mkdir(filepath.Join(dir, "themes"), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, arcticFamilyPath), arcticFamilyJSON)
	link := filepath.Join(out, "darwin_amd64.tar.gz")
	checksumLink := filepath.Join(out, "linux_arm64.tar.gz.sha256")
	if err := os.Symlink(source, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if err := os.Link(source, checksumLink); err != nil {
		t.Skipf("cannot create hard link: %v", err)
	}
	if _, err := RunPackCommand(PackOpts{PluginDir: dir, OutDir: out}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(source); err != nil || string(got) != manifest {
		t.Fatalf("packaging changed source through a link: %s (%v)", got, err)
	}
	if info, err := os.Lstat(link); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("archive did not replace symlink: %v (%v)", info, err)
	}
	if sum, err := os.ReadFile(checksumLink); err != nil || len(sum) != 64 {
		t.Fatalf("checksum did not replace hard link: %q (%v)", sum, err)
	}
}

func TestMixedBuildUsesArchivedVersionAndRequiresAllTargetsForPublish(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("build fixture uses POSIX shell scripts")
	}
	t.Run("theme and UI", func(t *testing.T) {
		testMixedBuild(t, "capabilities: [ui, themes]\n"+themesDeclaration, map[string]string{
			arcticFamilyPath: arcticFamilyJSON,
		})
	})
	t.Run("themes, visuals, UI and backend", func(t *testing.T) {
		testMixedBuild(t, "capabilities: [ui, resource, themes, visuals]\n"+themesDeclaration+visualsDeclaration, map[string]string{
			arcticFamilyPath: arcticFamilyJSON,
			arcticVisualPath: arcticVisualJSON,
			arcticAssetPath:  arcticAssetSVG,
		})
	})
}

func testMixedBuild(t *testing.T, declaration string, dataFiles map[string]string) {
	t.Helper()
	dir := t.TempDir()
	ui := filepath.Join(dir, "ui")
	manifest := publishManifest + declaration
	source := filepath.Join(dir, "plugin.yaml")
	writePluginFixture(t, dir, map[string]string{
		"plugin.yaml":                 manifest,
		"ui/package.json":             "{}",
		"ui/linux_arm64/unrelated.txt": "keep",
	})
	writePluginFixture(t, dir, dataFiles)
	tools := t.TempDir()
	for name, script := range map[string]string{
		"go":   "#!/bin/sh\nif [ \"$GOOS\" = windows ]; then exit 7; fi\n/bin/cat plugin.yaml > \"$3\" && /bin/chmod +x \"$3\"\n",
		"pnpm": "#!/bin/sh\n/bin/mkdir -p dist/assets\n/bin/cat ../plugin.yaml > dist/assets/manifest.txt\n",
	} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
	opts := PackOpts{PluginDir: dir, OutDir: "ui", Version: "1.1.0", Clean: true, RequireAll: true}
	if _, err := RunPackCommand(opts); err == nil || !strings.Contains(err.Error(), "cannot publish without every target") || !strings.Contains(err.Error(), "windows_amd64") {
		t.Fatalf("unexpected incomplete release error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ui, "darwin_amd64.tar.gz")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("publication preflight left a fresh artifact: %v", err)
	}
	opts.RequireAll = false
	writeTestFile(t, filepath.Join(ui, "windows_amd64.tar.gz"), "stale")
	result, err := RunPackCommand(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Artifacts) != 4 {
		t.Fatalf("expected four successful build artifacts, got %v", result.Artifacts)
	}
	if _, err := os.Stat(filepath.Join(ui, "windows_amd64.tar.gz")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clean did not remove stale output: %v", err)
	}
	for _, path := range []string{filepath.Join(ui, "package.json"), filepath.Join(ui, "linux_arm64", "unrelated.txt")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("clean removed unrelated input %q: %v", path, err)
		}
	}
	if got, err := os.ReadFile(source); err != nil || string(got) != manifest {
		t.Fatalf("build changed source manifest: %s (%v)", got, err)
	}
	archive, err := os.Open(result.Artifacts["darwin_amd64"])
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	gz, err := gzip.NewReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := make(map[string]string)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		// publish reads the manifest before it allows a large archive.
		if len(files) == 0 && h.Name != "plugin.yaml" {
			t.Fatalf("first archive member is %q, want the manifest", h.Name)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = string(body)
		if h.Name == "bin/plugin" && h.Mode&0111 == 0 {
			t.Fatal("packaged backend is not executable")
		}
	}
	for _, name := range []string{"plugin.yaml", "bin/plugin", "assets/manifest.txt"} {
		if !strings.Contains(files["plugin.yaml"], "version: 1.1.0") || files[name] != files["plugin.yaml"] {
			t.Fatalf("%s did not contain the archived version-stamped manifest", name)
		}
	}
	for name, want := range dataFiles {
		if files[name] != want {
			t.Fatalf("mixed archive did not retain %q", name)
		}
	}
}

// fakeToolchain replaces go and pnpm on PATH with shell scripts.
func fakeToolchain(t *testing.T, goScript, pnpmScript string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("build fixture uses POSIX shell scripts")
	}
	tools := t.TempDir()
	for name, script := range map[string]string{"go": goScript, "pnpm": pnpmScript} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
}

func TestPackageRefusesLinkedUIAssets(t *testing.T) {
	for name, script := range map[string]string{
		"file":      "/bin/mkdir -p dist/assets\n/bin/ln -s \"$OUTSIDE/secret\" dist/assets/leak.js\n",
		"directory": "/bin/mkdir -p dist\n/bin/ln -s \"$OUTSIDE\" dist/assets\n",
		"parent":    "/bin/ln -s \"$OUTSIDE\" dist\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			writePluginFixture(t, outside, map[string]string{"secret": "outside", "assets/secret": "outside"})
			writePluginFixture(t, dir, map[string]string{
				"plugin.yaml":     publishManifest + "capabilities: [ui]\n",
				"ui/package.json": "{}",
			})
			// The build environment is scrubbed, so the script names the target itself.
			fakeToolchain(t, ": > \"$3\"\n", "OUTSIDE='"+outside+"'\n"+script)
			_, err := RunPackCommand(PackOpts{PluginDir: dir, OutDir: "release"})
			if err == nil || !strings.Contains(err.Error(), "not a symlink") || !strings.Contains(err.Error(), `"dist`) {
				t.Fatalf("package error = %v, want a refused link that names its path", err)
			}
		})
	}
}

func TestBuildProcessesDoNotSeePublishingCredentials(t *testing.T) {
	dir := t.TempDir()
	writePluginFixture(t, dir, map[string]string{
		"plugin.yaml":     publishManifest + "capabilities: [ui]\n",
		"ui/package.json": "{}",
	})
	fakeToolchain(t, "/usr/bin/env > \"$3\"\n", "/bin/mkdir -p dist/assets\n/usr/bin/env > dist/assets/env.txt\n")
	for _, key := range []string{"OMNIVIEW_MARKETPLACE_API_KEY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE"} {
		t.Setenv(key, "publishing-credential")
	}
	t.Setenv("GOFLAGS", "-trimpath")
	result, err := RunPackCommand(PackOpts{PluginDir: dir, OutDir: "release"})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.Open(result.Artifacts["linux_amd64"])
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	gz, err := gzip.NewReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	seen := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != "bin/plugin" && h.Name != "assets/env.txt" {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		seen++
		if strings.Contains(string(body), "publishing-credential") {
			t.Fatalf("%s: the build process saw a publishing credential", h.Name)
		}
		for _, want := range []string{"PATH=", "GOFLAGS=-trimpath"} {
			if !strings.Contains(string(body), want) {
				t.Fatalf("%s: the build process lost %s", h.Name, want)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("expected the binary and UI environments, got %d", seen)
	}
}

func writePluginFixture(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, contents := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, file, contents)
	}
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
		t.Fatal(err)
	}
}
