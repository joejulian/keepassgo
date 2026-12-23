package webdav

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

var ErrConflict = errors.New("webdav conflict")

// ErrNotFound is returned only for an HTTP 404 response to GET.
var ErrNotFound = errors.New("unexpected status 404")

// ErrSetupRevision means an existing resource cannot be conditionally updated.
var ErrSetupRevision = errors.New("remote setup requires a strong WebDAV ETag")

// ErrSetupOutcomeUnknown means a setup PUT may have committed.
var ErrSetupOutcomeUnknown = errors.New("WebDAV setup PUT outcome is unknown")

type Version struct {
	ETag string
}

type Client struct {
	HTTPClient *http.Client
	BaseURL    string
	Username   string
	Password   string
}

// ValidateTarget checks the base URL and file path without making a request.
// Errors intentionally omit the supplied URLs and parser diagnostics.
func (c Client) ValidateTarget(path string) error {
	base, err := url.Parse(c.BaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || strings.ContainsAny(c.BaseURL, "?#") {
		return errors.New("enter an HTTP or HTTPS WebDAV base URL without credentials, a query, or a fragment")
	}
	pathOnly := strings.TrimLeft(path, "/")
	if pathOnly == "" || strings.ContainsAny(path, "?#") {
		return errors.New("enter a WebDAV file path without a query or fragment")
	}
	if parsed, err := url.Parse(pathOnly); err == nil && parsed.IsAbs() {
		return errors.New("enter a file path relative to the WebDAV base URL")
	}
	// Validate the exact URL the client would use, including any path escapes.
	if _, err := url.Parse(c.url(path)); err != nil {
		return errors.New("enter a valid WebDAV file path")
	}
	return nil
}

func (c Client) Open(path string) ([]byte, Version, error) {
	return c.open(path, c.httpClient())
}

// OpenForSetup reads the exact resource to which setup may write.
func (c Client) OpenForSetup(path string) ([]byte, Version, error) {
	return c.open(path, c.setupHTTPClient())
}

func (c Client) open(path string, client *http.Client) ([]byte, Version, error) {
	req, err := http.NewRequest(http.MethodGet, c.url(path), nil)
	if err != nil {
		return nil, Version{}, fmt.Errorf("build GET request: %w", err)
	}
	c.applyAuth(req)

	resp, err := client.Do(req)
	if err != nil {
		return nil, Version{}, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, Version{}, fmt.Errorf("GET %s: %w", path, ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, Version{}, fmt.Errorf("GET %s: unexpected status %d", path, resp.StatusCode)
	}

	content, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, Version{}, fmt.Errorf("read %s: %w", path, err)
	}

	return content, Version{ETag: resp.Header.Get("ETag")}, nil
}

func (c Client) Save(path string, content io.Reader, version Version) (Version, error) {
	return c.save(path, content, "If-Match", version.ETag, false)
}

// SaveForSetup requires either a strong revision or a preceding HTTP 404.
func (c Client) SaveForSetup(path string, content io.Reader, version Version, missing bool) (Version, error) {
	if missing {
		return c.save(path, content, "If-None-Match", "*", true)
	}
	if !IsStrongETag(version.ETag) {
		return Version{}, ErrSetupRevision
	}
	return c.save(path, content, "If-Match", version.ETag, true)
}

// IsStrongETag reports whether tag is a single strong entity tag.
func IsStrongETag(tag string) bool {
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for i := 1; i < len(tag)-1; i++ {
		if tag[i] <= ' ' || tag[i] == '"' || tag[i] == 0x7f {
			return false
		}
	}
	return true
}

// SetupTarget identifies the destination independently of submitted credentials.
func (c Client) SetupTarget(path string) string {
	raw := c.url(path)
	target, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	target.Host = strings.ToLower(target.Host)
	if (target.Scheme == "https" && target.Port() == "443") ||
		(target.Scheme == "http" && target.Port() == "80") {
		target.Host = strings.TrimSuffix(target.Host, ":"+target.Port())
	}
	return target.String()
}

func (c Client) save(path string, content io.Reader, condition, value string, setup bool) (Version, error) {
	req, err := http.NewRequest(http.MethodPut, c.url(path), content)
	if err != nil {
		return Version{}, fmt.Errorf("build PUT request: %w", err)
	}
	c.applyAuth(req)
	if value != "" {
		req.Header.Set(condition, value)
	}

	client := c.httpClient()
	if setup {
		client = c.setupHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		if setup {
			return Version{}, fmt.Errorf("%w: %w", ErrSetupOutcomeUnknown, err)
		}
		return Version{}, fmt.Errorf("PUT %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusPreconditionFailed {
		return Version{}, ErrConflict
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		if setup && (resp.StatusCode < 400 || resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout) {
			return Version{}, fmt.Errorf("%w: PUT returned status %d", ErrSetupOutcomeUnknown, resp.StatusCode)
		}
		return Version{}, fmt.Errorf("PUT %s: unexpected status %d", path, resp.StatusCode)
	}

	return Version{ETag: resp.Header.Get("ETag")}, nil
}

func (c Client) setupHTTPClient() *http.Client {
	// Keep the GET precondition and PUT on the same resource, and do not
	// replay or convert a setup PUT across a redirect.
	client := *c.httpClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

func (c Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c Client) applyAuth(req *http.Request) {
	if c.Username == "" && c.Password == "" {
		return
	}
	req.SetBasicAuth(c.Username, c.Password)
}

func (c Client) url(path string) string {
	base := strings.TrimRight(c.BaseURL, "/")
	path = strings.TrimLeft(path, "/")
	return base + "/" + path
}
