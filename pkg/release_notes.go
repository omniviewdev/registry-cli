package pkg

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	regclient "github.com/omniviewdev/registry"
)

// readChangelog returns the text of a --changelog-file, or "" without one.
func readChangelog(file string) (string, error) {
	if file == "" {
		return "", nil
	}
	f, err := os.Open(file)
	if err != nil {
		return "", fmt.Errorf("reading changelog file: %w", err)
	}
	defer func() { _ = f.Close() }()
	// No accepted changelog is longer in bytes; one byte more marks a longer file.
	data, err := io.ReadAll(io.LimitReader(f, regclient.MaxReleaseNotesLength*utf8.UTFMax+1))
	if err != nil {
		return "", fmt.Errorf("reading changelog file: %w", err)
	}
	if utf8.RuneCount(data) > regclient.MaxReleaseNotesLength {
		return "", fmt.Errorf("changelog must be at most %d characters", regclient.MaxReleaseNotesLength)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("changelog file %q is not valid UTF-8", file)
	}
	return string(data), nil
}

// checkReleaseNotes refuses a changelog the marketplace would not take for this
// release. This command cannot submit to a feature channel.
func checkReleaseNotes(pluginID, version, changelog, file string) error {
	reason := regclient.CheckReleaseNotes(version, "", changelog)
	if reason == "" {
		if file != "" && strings.TrimSpace(changelog) == "" {
			return fmt.Errorf("changelog file %q is blank", file)
		}
		return nil
	}
	repair := "Add that text to"
	if file == "" {
		repair, file = "Put that text in", "release-notes/"+version+".md"
	}
	//nolint:staticcheck // the marketplace's wording, a full message for the publisher
	return fmt.Errorf("Release notes required: %s@%s was not submitted because %s. "+
		"A stable release needs text that says what changed, for example:\n%s\n"+
		"%s %s and run again with --changelog-file %s. Nothing was uploaded.",
		pluginID, version, reason.Text(), regclient.ReleaseNotesExample, repair, file, shellArg(file))
}

// shellArg quotes a path for a suggested command when the shell needs it.
func shellArg(path string) string {
	plain := "@%+=:,./-_"
	if runtime.GOOS == "windows" {
		plain += `\`
	}
	needsQuotes := strings.ContainsFunc(path, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(plain, r)
	})
	switch {
	case !needsQuotes:
		return path
	case runtime.GOOS == "windows":
		return `"` + path + `"`
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
