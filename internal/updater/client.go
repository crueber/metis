package updater

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
	"time"
)

const (
	// DefaultRepo is the pinned GitHub release repository for Metis.
	DefaultRepo = "crueber/metis"
	// DefaultAPIBaseURL is the pinned GitHub REST API origin.
	DefaultAPIBaseURL = "https://api.github.com"

	maxReleaseJSONBytes = 2 << 20   // 2 MiB
	maxSumsBytes        = 1 << 20   // 1 MiB
	maxSigBytes         = 4096      // 4 KiB
	maxAssetBytes       = 256 << 20 // 256 MiB
	maxRedirects        = 5
)

// Kind identifies whether the update targets the CLI/server binary or desktop app bundle.
type Kind string

const (
	KindCLI     Kind = "cli"
	KindDesktop Kind = "desktop"
)

// Options configures an update check or apply operation.
type Options struct {
	Repo             string
	APIBaseURL       string
	CurrentVersion   string
	Kind             Kind
	GOOS             string
	GOARCH           string
	PubKeyOverride   string
	Getenv           func(string) string
	HTTPClient       *http.Client
	AllowLoopbackFor bool
}

// ReleaseInfo summarizes a candidate Metis release from GitHub Releases.
type ReleaseInfo struct {
	TagName              string `json:"tag_name"`
	CurrentVersion       string `json:"current_version"`
	UpdateAvailable      bool   `json:"update_available"`
	PublishedAt          string `json:"published_at,omitempty"`
	HTMLURL              string `json:"html_url,omitempty"`
	ReleaseNotes         string `json:"release_notes,omitempty"`
	AssetName            string `json:"asset_name"`
	AssetSize            int64  `json:"asset_size"`
	AssetURL             string `json:"asset_url"`
	SumsURL              string `json:"sums_url"`
	SigURL               string `json:"sig_url"`
	SigningKeyConfigured bool   `json:"signing_key_configured"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	PublishedAt string        `json:"published_at"`
	HTMLURL     string        `json:"html_url"`
	Body        string        `json:"body"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

func normalizeOptions(opts Options) Options {
	if strings.TrimSpace(opts.Repo) == "" {
		opts.Repo = DefaultRepo
	}
	if strings.TrimSpace(opts.APIBaseURL) == "" {
		opts.APIBaseURL = DefaultAPIBaseURL
	}
	if opts.Kind == "" {
		opts.Kind = KindCLI
	}
	if strings.TrimSpace(opts.GOOS) == "" {
		opts.GOOS = runtime.GOOS
	}
	if strings.TrimSpace(opts.GOARCH) == "" {
		opts.GOARCH = runtime.GOARCH
	}
	return opts
}

// NewSafeHTTPClient builds an HTTPS-only HTTP client that pins to GitHub release hosts and rejects private/SSRF targets.
func NewSafeHTTPClient(allowLoopback bool, extraAllowedHosts ...string) *http.Client {
	allowedExtra := make(map[string]bool, len(extraAllowedHosts))
	for _, h := range extraAllowedHosts {
		if clean := strings.ToLower(strings.TrimSpace(h)); clean != "" {
			allowedExtra[clean] = true
		}
	}

	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				ip = ip.Unmap()
				if !isAllowedRemoteIP(ip, allowLoopback) {
					return nil, fmt.Errorf("updater: blocked disallowed IP %s for host %s", ip, host)
				}
			}
			var lastErr error
			for _, ip := range ips {
				ip = ip.Unmap()
				conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
			}
			if lastErr == nil {
				return nil, fmt.Errorf("updater: no usable IP addresses for %s", host)
			}
			return nil, lastErr
		},
	}

	return &http.Client{
		Transport: transport,
		Timeout:   5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("updater: too many HTTP redirects")
			}
			if err := validateExternalURL(req.URL.String(), allowLoopback, allowedExtra); err != nil {
				return err
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
}

func isAllowedRemoteIP(ip netip.Addr, allowLoopback bool) bool {
	if allowLoopback && ip.IsLoopback() {
		return true
	}
	if !ip.IsValid() || !ip.IsGlobalUnicast() {
		return false
	}
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, pfx := range disallowedIPPrefixes {
		if pfx.Contains(ip) {
			return false
		}
	}
	return true
}

var disallowedIPPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

func isAllowedUpdateHost(host string, allowLoopback bool, extra map[string]bool) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	if extra[h] {
		return true
	}
	if allowLoopback && (h == "127.0.0.1" || h == "::1" || h == "localhost") {
		return true
	}
	switch h {
	case "api.github.com", "github.com":
		return true
	}
	return strings.HasSuffix(h, ".githubusercontent.com")
}

func validateExternalURL(raw string, allowLoopback bool, extra map[string]bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("updater: invalid URL %q: %w", raw, err)
	}
	if u.User != nil {
		return errors.New("updater: userinfo in release URL is forbidden")
	}
	hostname := strings.ToLower(u.Hostname())
	switch u.Scheme {
	case "https":
	case "http":
		if !allowLoopback || (hostname != "127.0.0.1" && hostname != "::1" && hostname != "localhost") {
			return fmt.Errorf("updater: insecure HTTP URL %q rejected (HTTPS required)", raw)
		}
	default:
		return fmt.Errorf("updater: unsupported URL scheme %q", u.Scheme)
	}
	if !isAllowedUpdateHost(hostname, allowLoopback, extra) {
		return fmt.Errorf("updater: untrusted release host %q", hostname)
	}
	return nil
}

func clientAndExtraHosts(opts Options) (*http.Client, map[string]bool, error) {
	extra := map[string]bool{}
	if u, err := url.Parse(strings.TrimSpace(opts.APIBaseURL)); err == nil && u.Hostname() != "" {
		extra[strings.ToLower(u.Hostname())] = true
	}
	if err := validateExternalURL(opts.APIBaseURL, opts.AllowLoopbackFor, extra); err != nil {
		return nil, nil, err
	}
	if opts.HTTPClient != nil {
		return opts.HTTPClient, extra, nil
	}
	return NewSafeHTTPClient(opts.AllowLoopbackFor, opts.APIBaseURL), extra, nil
}

// Check queries GitHub Releases for the latest release (or targetTag when specified) without modifying disk.
func Check(ctx context.Context, opts Options, targetTag string) (ReleaseInfo, error) {
	opts = normalizeOptions(opts)
	tag := strings.TrimSpace(targetTag)
	if tag != "" {
		if strings.ContainsAny(tag, "/\\?# \t\r\n") || strings.Contains(tag, "..") {
			return ReleaseInfo{}, fmt.Errorf("updater: invalid target release tag %q", targetTag)
		}
	}
	if strings.Count(opts.Repo, "/") != 1 || strings.ContainsAny(opts.Repo, "?# \t\r\n") {
		return ReleaseInfo{}, fmt.Errorf("updater: invalid repository %q", opts.Repo)
	}

	httpClient, extraHosts, err := clientAndExtraHosts(opts)
	if err != nil {
		return ReleaseInfo{}, err
	}

	apiBase := strings.TrimRight(opts.APIBaseURL, "/")
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, opts.Repo)
	if tag != "" {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBase, opts.Repo, url.PathEscape(tag))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ReleaseInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "metis-updater/1.0")

	resp, err := httpClient.Do(req) // #nosec G704 -- URL validated against pinned GitHub API host allowlist and SSRF IP dial filter
	if err != nil {
		return ReleaseInfo{}, fmt.Errorf("updater: check release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ReleaseInfo{}, fmt.Errorf("updater: GitHub release check returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseJSONBytes+1))
	if err != nil {
		return ReleaseInfo{}, fmt.Errorf("updater: read release metadata: %w", err)
	}
	if len(raw) > maxReleaseJSONBytes {
		return ReleaseInfo{}, errors.New("updater: release metadata exceeded 2 MiB limit")
	}

	var rel githubRelease
	if err := json.Unmarshal(raw, &rel); err != nil {
		return ReleaseInfo{}, fmt.Errorf("updater: decode release metadata: %w", err)
	}
	if rel.Draft {
		return ReleaseInfo{}, fmt.Errorf("updater: release %q is a draft", rel.TagName)
	}
	if tag == "" && rel.Prerelease {
		return ReleaseInfo{}, fmt.Errorf("updater: latest release %q is a prerelease", rel.TagName)
	}
	if _, err := ParseVersion(rel.TagName); err != nil {
		return ReleaseInfo{}, fmt.Errorf("updater: invalid release tag %q: %w", rel.TagName, err)
	}

	cmp, err := CompareVersion(rel.TagName, opts.CurrentVersion)
	if err != nil {
		return ReleaseInfo{}, err
	}

	asset, sumsAsset, sigAsset, err := selectReleaseAssets(rel, opts.Kind, opts.GOOS, opts.GOARCH)
	if err != nil {
		return ReleaseInfo{}, err
	}
	if asset.Size > maxAssetBytes {
		return ReleaseInfo{}, fmt.Errorf("updater: asset %s exceeds maximum size (%d bytes)", asset.Name, maxAssetBytes)
	}
	for _, u := range []string{asset.BrowserDownloadURL, sumsAsset.BrowserDownloadURL, sigAsset.BrowserDownloadURL} {
		if err := validateExternalURL(u, opts.AllowLoopbackFor, extraHosts); err != nil {
			return ReleaseInfo{}, err
		}
	}

	_, _, pubErr := ResolvePublicKey(opts.PubKeyOverride, opts.Getenv)
	notes := strings.TrimSpace(rel.Body)
	if len(notes) > 2000 {
		notes = notes[:2000] + "…"
	}

	return ReleaseInfo{
		TagName:              rel.TagName,
		CurrentVersion:       opts.CurrentVersion,
		UpdateAvailable:      cmp > 0,
		PublishedAt:          rel.PublishedAt,
		HTMLURL:              rel.HTMLURL,
		ReleaseNotes:         notes,
		AssetName:            asset.Name,
		AssetSize:            asset.Size,
		AssetURL:             asset.BrowserDownloadURL,
		SumsURL:              sumsAsset.BrowserDownloadURL,
		SigURL:               sigAsset.BrowserDownloadURL,
		SigningKeyConfigured: pubErr == nil,
	}, nil
}

func selectReleaseAssets(rel githubRelease, kind Kind, goos, goarch string) (target, sums, sig githubAsset, err error) {
	byName := make(map[string]githubAsset, len(rel.Assets))
	for _, a := range rel.Assets {
		byName[a.Name] = a
	}
	sums, ok := byName["SHA256SUMS"]
	if !ok {
		return githubAsset{}, githubAsset{}, githubAsset{}, fmt.Errorf("updater: release %s missing SHA256SUMS asset", rel.TagName)
	}
	sig, ok = byName["SHA256SUMS.sig"]
	if !ok {
		return githubAsset{}, githubAsset{}, githubAsset{}, fmt.Errorf("updater: release %s missing SHA256SUMS.sig asset (fail closed)", rel.TagName)
	}

	var candidates []string
	switch kind {
	case KindDesktop:
		candidates = []string{
			fmt.Sprintf("metis-desktop-%s-%s-%s.tar.gz", rel.TagName, goos, goarch),
		}
	case KindCLI:
		ext := ""
		if goos == "windows" {
			ext = ".exe"
		}
		candidates = []string{
			fmt.Sprintf("metis-%s-%s%s", goos, goarch, ext),
			fmt.Sprintf("metis-server-%s-%s-%s.tar.gz", rel.TagName, goos, goarch),
		}
	default:
		return githubAsset{}, githubAsset{}, githubAsset{}, fmt.Errorf("updater: unsupported install kind %q", kind)
	}

	for _, name := range candidates {
		if a, found := byName[name]; found {
			return a, sums, sig, nil
		}
	}
	return githubAsset{}, githubAsset{}, githubAsset{}, fmt.Errorf("updater: release %s has no matching %s artifact for %s/%s (tried %s)", rel.TagName, kind, goos, goarch, strings.Join(candidates, ", "))
}
