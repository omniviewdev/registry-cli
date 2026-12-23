package cmd

import (
	"io"
	"testing"
)

func TestSubmitThemeRefusesAnEmptyChangelogPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rootCmd.SetArgs([]string{"submit-theme", "theme.tar.gz", "--publisher", "my-team", "--changelog-file", ""})
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	t.Cleanup(func() { rootCmd.SetArgs(nil); rootCmd.SetOut(nil); rootCmd.SetErr(nil) })
	if err := rootCmd.Execute(); err == nil || err.Error() != "--changelog-file needs a file path" {
		t.Fatalf("error = %v", err)
	}
}
