package pkg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	regclient "github.com/omniviewdev/registry"
	"github.com/omniviewdev/registry-cli/pkg/types"
)

var publisherSlug = regexp.MustCompile(`^[a-z0-9-]{3,40}$`)

// SubmitThemeOptions identifies one portable archive and the publisher allowed to submit it.
type SubmitThemeOptions struct {
	Archive   string
	Registry  string
	Publisher string
	APIKey    string
	// ChangelogFile holds the release notes. A stable release needs them.
	ChangelogFile string
}

// SubmitTheme publishes the same data archive for all targets. Only the registry
// worker's validation and signed approval can make the submission available.
func SubmitTheme(ctx context.Context, opts SubmitThemeOptions) (*regclient.Submission, error) {
	base, err := registryURL(opts.Registry)
	if err != nil || base.RawQuery != "" || base.ForceQuery {
		return nil, errors.New("registry must be an HTTPS API URL or an HTTP loopback URL without credentials or a query")
	}
	if !publisherSlug.MatchString(opts.Publisher) {
		return nil, errors.New("publisher must be a registry slug of 3–40 lowercase letters, digits or hyphens")
	}
	// A key pasted from a file often ends in a newline.
	opts.APIKey = strings.TrimSpace(opts.APIKey)
	if opts.APIKey == "" {
		return nil, errors.New("set OMNIVIEW_MARKETPLACE_API_KEY to a publisher key with the publish scope")
	}
	file, size, err := openArchive(opts.Archive, types.MaxDataArchiveBytes)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var metadata config.PluginMeta
	// Only a theme bundle may be submitted, so the whole archive keeps its bound.
	load := func(r io.Reader) (bool, error) { return true, metadata.Load(r) }
	if err := readArchiveManifest(file, types.MaxDataArchiveBytes, load); err != nil {
		return nil, fmt.Errorf("read archived plugin.yaml: %w", err)
	}
	if !metadata.IsThemeBundle() {
		return nil, errors.New("expected a data-only archive declaring themes, optionally with visuals")
	}
	if strings.TrimSpace(metadata.Version) == "" {
		return nil, errors.New("archived plugin.yaml must declare a version")
	}
	changelog, err := readChangelog(opts.ChangelogFile)
	if err != nil {
		return nil, err
	}
	if err := checkReleaseNotes(metadata.ID, metadata.Version, changelog, opts.ChangelogFile); err != nil {
		return nil, err
	}

	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := regclient.NewClient(regclient.WithBaseURL(strings.TrimRight(base.String(), "/")), regclient.WithAPIKey(opts.APIKey),
		regclient.WithHTTPClient(&http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirect}))
	submission, err := client.CreateSubmission(ctx, opts.Publisher, &regclient.CreateSubmissionRequest{
		PluginID: metadata.ID, Version: metadata.Version, Changelog: changelog,
	})
	if err != nil {
		return nil, registryError(ctx, opts.APIKey, "create registry submission", err)
	}
	architectures := []string{"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64"}
	urls, err := client.GenerateUploadURLs(ctx, submission.ID, architectures)
	if err != nil {
		return nil, registryError(ctx, opts.APIKey, fmt.Sprintf("submission %s: generate upload URLs", submission.ID), err)
	}
	upload := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: noRedirect}
	for _, arch := range architectures {
		if err := uploadThemeArchive(ctx, upload, urls.URLs[arch], file, size); err != nil {
			return nil, fmt.Errorf("submission %s: upload %s: %w", submission.ID, arch, err)
		}
	}
	result, err := client.SubmitForReview(ctx, submission.ID)
	if err != nil {
		return nil, registryError(ctx, opts.APIKey, fmt.Sprintf("submit %s for validation", submission.ID), err)
	}
	return result, nil
}

// registryError names the failed call and, for a refusal, its HTTP status and
// the registry's message. A server error's text is dropped.
func registryError(ctx context.Context, apiKey, operation string, err error) error {
	var refused *regclient.APIError
	switch {
	case errors.As(err, &refused):
		message := publicMessage(refused.Message, apiKey)
		if refused.StatusCode >= http.StatusInternalServerError || message == "" {
			return fmt.Errorf("%s: registry returned HTTP %d", operation, refused.StatusCode)
		}
		return fmt.Errorf("%s: registry returned HTTP %d: %s", operation, refused.StatusCode, message)
	case ctx.Err() != nil:
		return fmt.Errorf("%s: %w", operation, ctx.Err())
	}
	return fmt.Errorf("%s: request failed", operation)
}

var urlQuery = regexp.MustCompile(`(?i)(https?://[^\s?"]*)\?[^\s"]*`)

// publicMessage makes response text safe to print: it removes terminal and
// bidirectional control characters, then the publisher key and URL queries, which
// sign uploads, and bounds the length.
func publicMessage(message, apiKey string) string {
	// Controls go first: one inside the key or a URL would hide it.
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, message)
	message = strings.ReplaceAll(message, apiKey, "[redacted]")
	message = urlQuery.ReplaceAllString(message, "${1}?[redacted]")
	const limit = 2000
	if runes := []rune(message); len(runes) > limit {
		message = string(runes[:limit]) + "..."
	}
	return strings.TrimSpace(message)
}

func registryURL(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Fragment != "" || u.Hostname() == "" {
		return nil, errors.New("invalid registry URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("registry URLs require HTTPS except on loopback")
	}
	return u, nil
}

func uploadThemeArchive(ctx context.Context, client *http.Client, address string, archive *os.File, size int64) error {
	u, err := registryURL(address)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), io.NewSectionReader(archive, 0, size))
	if err != nil {
		return errors.New("invalid archive upload URL")
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("archive upload failed") // The transport error can contain a signed URL.
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("archive upload returned HTTP %d", resp.StatusCode)
	}
	return nil
}
