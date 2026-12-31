package session

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

// WebDAVGroupDiagnostic separates shareable text from sensitive display data.
// Only Report should be copied, logged, or shared.
type WebDAVGroupDiagnostic struct {
	// ResolutionBlocked is a fixed, user-facing explanation, never a raw error.
	ResolutionBlocked string
	Report            string
	LocalOnly         []WebDAVGroupConflictDisplay `json:"-"`
	Resolution        vault.GroupConflictPreview   `json:"-"`
	remoteETag        string
	remoteTarget      string
	revision          MutationRevision
}

// WebDAVGroupConflictDisplay contains sensitive paths for on-device display.
// Groups are ordered by the report's labels for this operation.
type WebDAVGroupConflictDisplay struct {
	Operation    string
	ResolvedPath []string
	Groups       [2]WebDAVGroupDisplay
}

// WebDAVGroupDisplay holds root-relative input paths. A nil path means absent.
type WebDAVGroupDisplay struct {
	LocalPath, WebDAVPath []string
}

// HasStrongRemoteVersion reports whether the fetched vault had a strong ETag.
func (d WebDAVGroupDiagnostic) HasStrongRemoteVersion() bool {
	return d.remoteETag != ""
}

// MatchesRemoteVersion compares strong ETags. Use it only for a fresh read of
// the same WebDAV target; ETags do not identify the target.
func (d WebDAVGroupDiagnostic) MatchesRemoteVersion(version webdav.Version) bool {
	return d.HasStrongRemoteVersion() && d.remoteETag == version.ETag
}

// SyncDiagnosticRevision returns the live revision captured by this snapshot.
// Callers can discard the snapshot after diagnosing and keep just the token.
func (m *Manager) SyncDiagnosticRevision() MutationRevision {
	return m.diagnosticOrigin // Immutable after snapshot creation.
}

// SyncDiagnosticIsCurrent reports whether a diagnostic still refers to the
// same unlocked vault, without retaining the keyed synchronization snapshot.
func (m *Manager) SyncDiagnosticIsCurrent(revision MutationRevision) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.locked && revision == m.mutationRevision()
}

// DiagnoseWebDAVGroups returns only shareable group-tree diagnostic text.
// Call it on a snapshot created by SnapshotForSynchronization.
func (m *Manager) DiagnoseWebDAVGroups(client webdav.Client, path string) string {
	return m.diagnoseWebDAVGroups(client, path, false).Report
}

// DiagnoseWebDAVGroupsForDisplay also returns sensitive collision paths for
// on-device display. Like DiagnoseWebDAVGroups, it takes a single remote read
// and must be called on a snapshot created by SnapshotForSynchronization.
func (m *Manager) DiagnoseWebDAVGroupsForDisplay(client webdav.Client, path string) WebDAVGroupDiagnostic {
	return m.diagnoseWebDAVGroups(client, path, true)
}

func (m *Manager) diagnoseWebDAVGroups(client webdav.Client, path string, includeDisplay bool) WebDAVGroupDiagnostic {
	const header = "WebDAV group-tree diagnostic (read-only)\n"
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.syncOrigin.manager == nil || m.locked || !m.hasVault() {
		return WebDAVGroupDiagnostic{Report: header + "Both checks skipped: an unlocked vault snapshot is required.\n"}
	}
	client, ok := diagnosticWebDAVClient(client, path)
	if !ok {
		return WebDAVGroupDiagnostic{Report: header + "Both checks skipped: verified HTTPS without URL credentials, queries, or fragments is required.\n"}
	}
	content, version, err := client.Open(path)
	if err != nil {
		return WebDAVGroupDiagnostic{Report: header + "Both checks skipped: could not read the WebDAV vault. Redirects are not followed.\n"}
	}
	peer, err := vault.LoadKDBXWithKey(bytes.NewReader(content), m.key)
	if err != nil {
		return WebDAVGroupDiagnostic{Report: header + "Both checks skipped: could not decode the WebDAV vault.\n"}
	}
	local, err := m.currentModelForPersistence()
	if err != nil {
		return WebDAVGroupDiagnostic{Report: header + "Both checks skipped: could not read the local vault snapshot.\n"}
	}
	peer = normalizeUnderRoot(peer, m.vaultRoot)

	var result WebDAVGroupDiagnostic
	if includeDisplay && isStrongWebDAVETag(version.ETag) {
		result.remoteETag = version.ETag
		result.remoteTarget = diagnosticWebDAVTarget(client, path)
		result.revision = m.diagnosticOrigin
	}
	var report strings.Builder
	report.WriteString(header)
	report.WriteString("Checks group trees only, not whether synchronization will succeed.\n")
	var pullDisplay, pushDisplay *vault.GroupPathCollisionDisplay
	if includeDisplay {
		pullDisplay, pushDisplay = new(vault.GroupPathCollisionDisplay), new(vault.GroupPathCollisionDisplay)
	}

	const pull, push = "Open/pull", "Manual/push"
	base, baseErr := m.baseModel()
	if baseErr != nil {
		report.WriteString(pull + ": could not decode the local baseline.\n")
	} else {
		_, err := reconcileWebDAVGroupTrees(base, local, peer, pullDisplay)
		result.addGroupOutcome(&report, pull, err, pullDisplay)
	}
	_, err = reconcilePeerGroupsWithBaseline(local, peer, func() (vault.Model, error) {
		return base, baseErr
	}, pushDisplay)
	result.addGroupOutcome(&report, push, err, pushDisplay)
	result.Report = report.String()
	m.addGroupRepairGuidance(local, peer, &result, includeDisplay)
	return result
}

func (m *Manager) addGroupRepairGuidance(local, peer vault.Model, result *WebDAVGroupDiagnostic, includeDisplay bool) {
	if includeDisplay && len(result.LocalOnly) != 0 && result.ResolutionBlocked == "" {
		result.Resolution, result.ResolutionBlocked = m.previewWebDAVGroupResolution(local, peer, *result)
	}
	if result.ResolutionBlocked != "" {
		result.Report += "Repair unavailable: " + result.ResolutionBlocked + "\n"
	}
}

func diagnosticWebDAVClient(client webdav.Client, path string) (webdav.Client, bool) {
	// Validate the URL that Client.Open constructs, including its path.
	raw := diagnosticWebDAVTarget(client, path)
	target, err := url.Parse(raw)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" ||
		target.User != nil || target.ForceQuery || target.RawQuery != "" || strings.Contains(raw, "#") {
		return webdav.Client{}, false
	}

	if client.HTTPClient == nil {
		client.HTTPClient = http.DefaultClient
	}
	client = boundedRemoteClient(client)
	httpClient := *client.HTTPClient
	transport := httpClient.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	// Custom TLS dialers or opaque transports can bypass certificate checks.
	if !verifiedDiagnosticTransport(transport) {
		return webdav.Client{}, false
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	httpClient.Jar = nil // Do not send or update the caller's cookie jar.
	client.HTTPClient = &httpClient
	return client, true
}

func verifiedDiagnosticTransport(transport http.RoundTripper) bool {
	tls, ok := transport.(*http.Transport)
	//nolint:staticcheck // Deprecated custom TLS dialers can still bypass verification.
	return ok && tls != nil && tls.DialTLS == nil && tls.DialTLSContext == nil &&
		(tls.TLSClientConfig == nil || !tls.TLSClientConfig.InsecureSkipVerify)
}

func diagnosticWebDAVTarget(client webdav.Client, path string) string {
	return strings.TrimRight(client.BaseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

func (d *WebDAVGroupDiagnostic) addGroupOutcome(report *strings.Builder, operation string, err error, display *vault.GroupPathCollisionDisplay) {
	report.WriteString(operation + ": ")
	var collision *vault.GroupPathCollisionError
	switch {
	case err == nil:
		report.WriteString("no group-tree conflict detected.\n")
	case errors.As(err, &collision):
		report.WriteString("two different group identities resolve to the same path.\n")
		for i, group := range collision.Groups {
			fmt.Fprintf(report, "  Group %d: local %s; WebDAV %s.\n", i+1, describeGroupInput(group.Local), describeGroupInput(group.Peer))
			if group.Local != vault.GroupInputAbsent && group.Peer != vault.GroupInputAbsent {
				if group.SameInputPath {
					report.WriteString("    This identity has the same input path on both sides.\n")
				} else {
					report.WriteString("    This identity has different input paths on the two sides.\n")
				}
			}
		}
		if collision.SharedInputPath {
			report.WriteString("  The two identities already share an input path across sides.\n")
		} else {
			report.WriteString("  The identities have different input paths and converge during reconciliation.\n")
		}
		if display != nil {
			conflict := WebDAVGroupConflictDisplay{Operation: operation, ResolvedPath: display.ResolvedPath}
			for i, group := range display.Groups {
				conflict.Groups[i] = WebDAVGroupDisplay{LocalPath: group.LocalPath, WebDAVPath: group.PeerPath}
			}
			d.LocalOnly = append(d.LocalOnly, conflict)
		}
	case errors.Is(err, vault.ErrGroupIdentityConflict):
		report.WriteString("a group identity conflict prevented reconciliation.\n")
		d.ResolutionBlocked = "KeePassGO couldn't safely reconcile folder identities or changes. Leave both copies unchanged and select Copy redacted report below to ask for help."
	default:
		report.WriteString("could not complete group-tree reconciliation.\n")
	}
}

func describeGroupInput(input vault.GroupInputPath) string {
	switch input {
	case vault.GroupInputAtResolvedPath:
		return "present at the resolved path"
	case vault.GroupInputAtDifferentPath:
		return "present at a different path"
	default:
		return "absent"
	}
}
