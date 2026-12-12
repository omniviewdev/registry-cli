/*
Copyright © 2025 Joshua Pare <jpare@omniview.dev>

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU General Public License for more details.

You should have received a copy of the GNU General Public License
along with this program. If not, see <http://www.gnu.org/licenses/>.
*/
package cmd

import (
	"fmt"

	"github.com/omniviewdev/registry-cli/pkg/packager"
	"github.com/omniviewdev/registry-cli/pkg/types"
	"github.com/spf13/cobra"
)

var (
	clean   bool
	outdir  string
	version string
	publish bool
)

// packageCmd represents the package command
var packageCmd = &cobra.Command{
	Use:   "package [path]",
	Short: "Package a plugin for distribution",
	Long: `Package prepares artifacts for uploading to the Omniview Plugin Registry.
Plugins that declare only themes, or only themes and visuals, are packaged without building binaries or UI assets.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		switch len(args) {
		case 0:
			// TODO: validate the version string
			return fmt.Errorf(
				"Missing path to plugin. Please provide as the first argument to 'package'",
			)
		}

		// if we're publishing too, make sure we've supplied
		if publish && bucket == "" {
			return fmt.Errorf("Must supply a bucket when --publish is set to true")
		}

		opts := packager.PackOpts{
			PluginDir:  args[0],
			OutDir:     outdir,
			Version:    version,
			Clean:      clean,
			RequireAll: publish,
		}

		result, err := packager.RunPackCommand(opts)
		if err != nil {
			return err
		}

		if !publish {
			return nil
		}

		fmt.Println("Publishing to registry...")

		// we're going to also publish to the registry
		publishOpts := types.PublishOpts{
			Plugin:       result.Metadata.ID,
			Version:      result.Metadata.Version,
			DarwinAMD64:  result.Artifacts["darwin_amd64"],
			DarwinARM64:  result.Artifacts["darwin_arm64"],
			WindowsAMD64: result.Artifacts["windows_amd64"],
			WindowsARM64: result.Artifacts["windows_arm64"],
			LinuxAMD64:   result.Artifacts["linux_amd64"],
			LinuxARM64:   result.Artifacts["linux_arm64"],
		}

		if err := publishRelease(cmd.Context(), publishOpts); err != nil {
			return err
		}

		fmt.Printf(
			"Published new plugin version: %s[%s]\n",
			publishOpts.Plugin,
			publishOpts.Version,
		)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(packageCmd)

	packageCmd.Flags().
		BoolVarP(&clean, "clean", "c", true, "Remove stale platform archives and checksums after successful packaging")
	packageCmd.Flags().
		StringVarP(&outdir, "out", "o", "build", "Output directory for the plugin packages (relative to the plugin directory unless absolute)")
	packageCmd.Flags().
		StringVarP(&version, "version", "v", "", "Version to use for the build. Defaults to what is in the plugin.yaml")

	packageCmd.Flags().
		BoolVarP(&publish, "publish", "p", false, "Publish the builds to the registry after building")
	packageCmd.Flags().
		StringVarP(&bucket, "bucket", "b", "", "Bucket to use when running with the 'publish' flag")
}
