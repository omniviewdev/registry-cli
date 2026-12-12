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

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	regclient "github.com/omniviewdev/registry"
	"github.com/omniviewdev/registry-cli/pkg/types"
)

const maxThemeArchiveBytes = 72 << 20

var publisherSlug = regexp.MustCompile(`^[a-z0-9-]{3,40}$`)

// SubmitThemeOptions identifies one portable archive and the publisher allowed to submit it.
type SubmitThemeOptions struct {
	Archive   string
	Registry  string
	Publisher string
	APIKey    string
}

// SubmitTheme sends the same data archive for all targets. Only the marketplace
// worker's validation and signed approval can make the submission available.
func SubmitTheme(ctx context.Context, opts SubmitThemeOptions) (*regclient.Submission, error) {
	base, err := marketplaceURL(opts.Registry)
	if err != nil || base.RawQuery != "" || base.ForceQuery {
		return nil, errors.New("registry must be an HTTPS API URL or an HTTP loopback URL without credentials or a query")
	}
	if !publisherSlug.MatchString(opts.Publisher) {
		return nil, errors.New("publisher must be a marketplace slug of 3–40 lowercase letters, digits or hyphens")
	}
	if opts.APIKey == "" {
		return nil, errors.New("set OMNIVIEW_MARKETPLACE_API_KEY to a publisher key with the publish scope")
	}
	file, err := os.Open(opts.Archive)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxThemeArchiveBytes {
		return nil, errors.New("expected a regular theme archive of at most 72 MiB")
	}
	var metadata config.PluginMeta
	if err := readArchiveManifest(file, maxThemeArchiveBytes, metadata.Load); err != nil {
		return nil, fmt.Errorf("read archived plugin.yaml: %w", err)
	}
	if !types.IsPortableTheme(metadata.Capabilities) {
		return nil, errors.New("expected a data-only archive declaring themes, optionally with visuals")
	}
	if strings.TrimSpace(metadata.ID) == "" || strings.TrimSpace(metadata.Version) == "" {
		return nil, errors.New("archived plugin.yaml must declare a plugin ID and version")
	}

	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := regclient.NewClient(regclient.WithBaseURL(strings.TrimRight(base.String(), "/")), regclient.WithAPIKey(opts.APIKey),
		regclient.WithHTTPClient(&http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirect}))
	submission, err := client.CreateSubmission(ctx, opts.Publisher, &regclient.CreateSubmissionRequest{
		PluginID: metadata.ID, Version: metadata.Version,
	})
	if err != nil {
		return nil, fmt.Errorf("create marketplace submission: %w", err)
	}
	architectures := []string{"darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64"}
	urls, err := client.GenerateUploadURLs(ctx, submission.ID, architectures)
	if err != nil {
		return nil, fmt.Errorf("submission %s: generate upload URLs: %w", submission.ID, err)
	}
	upload := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: noRedirect}
	for _, arch := range architectures {
		if err := uploadThemeArchive(ctx, upload, urls.URLs[arch], file, info.Size()); err != nil {
			return nil, fmt.Errorf("submission %s: upload %s: %w", submission.ID, arch, err)
		}
	}
	result, err := client.SubmitForReview(ctx, submission.ID)
	if err != nil {
		return nil, fmt.Errorf("submit %s for validation: %w", submission.ID, err)
	}
	return result, nil
}

func marketplaceURL(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Fragment != "" || u.Hostname() == "" {
		return nil, errors.New("invalid marketplace URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("marketplace URLs require HTTPS except on loopback")
	}
	return u, nil
}

func uploadThemeArchive(ctx context.Context, client *http.Client, address string, archive *os.File, size int64) error {
	u, err := marketplaceURL(address)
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
