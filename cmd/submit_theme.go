package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/omniviewdev/registry-cli/pkg"
	"github.com/spf13/cobra"
)

func init() {
	var options pkg.SubmitThemeOptions
	cmd := &cobra.Command{
		Use:   "submit-theme <archive.tar.gz>",
		Short: "Submit a data-only theme archive to a marketplace",
		Long: "Submit one data-only archive for all supported platforms. Use the output of ov-theme pack or any platform archive from registry-cli package. " +
			"A stable version (no prerelease suffix) needs release notes from --changelog-file. " +
			"The marketplace validates the theme, generates previews, and signs approved releases. Set OMNIVIEW_MARKETPLACE_API_KEY to a publisher key with the publish scope.",
		Example: "  registry-cli submit-theme ./my-theme.tar.gz --publisher my-team --changelog-file release-notes/1.0.0.md",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("changelog-file") && options.ChangelogFile == "" {
				return errors.New("--changelog-file needs a file path")
			}
			request := options
			request.Archive = args[0]
			request.APIKey = os.Getenv("OMNIVIEW_MARKETPLACE_API_KEY")
			submission, err := pkg.SubmitTheme(cmd.Context(), request)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Submitted %s %s: %s (%s)\n", submission.PluginID, submission.Version, submission.ID, submission.Status)
			return err
		},
	}
	cmd.Flags().StringVar(&options.Registry, "registry", "https://mkt.omniview.dev", "Marketplace API URL")
	cmd.Flags().StringVar(&options.Publisher, "publisher", "", "Marketplace publisher slug")
	cmd.Flags().StringVar(&options.ChangelogFile, "changelog-file", "", "File with the release notes; required for a stable version")
	cmd.MarkFlagRequired("publisher")
	rootCmd.AddCommand(cmd)
}
