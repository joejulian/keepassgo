package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apiaudit"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/passwords"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultview"
	"git.julianfamily.org/keepassgo/internal/webdav"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type Server struct {
	keepassgov1.UnimplementedVaultServiceServer

	mu                  sync.RWMutex
	model               vault.Model
	seedModel           vault.Model
	lockedAuthorization session.LockedAuthorization
	revision            session.MutationRevision
	locked              bool
	dirty               bool
	lifecycle           lifecycleBackend
	profiles            map[string]passwords.Profile
	clipboard           clipboard.Writer
	approvals           *apiapproval.Broker
	audit               *apiaudit.Log
	notify              func()
}

type lifecycleBackend interface {
	Current() (vault.Model, error)
	Open(string, vault.MasterKey) error
	OpenRemote(webdav.Client, string, vault.MasterKey) error
	Save() error
	Lock() error
	Unlock(vault.MasterKey) error
}

type modelReplaceableLifecycle interface {
	lifecycleBackend
	Replace(vault.Model)
}

// Hosted managers attach a revision to the snapshot used to authorize edits.
type revisionedMutationLifecycle interface {
	MutationSnapshot() (vault.Model, session.MutationRevision, error)
	CommitMutation(session.MutationRevision, vault.Model) (vault.Model, session.MutationRevision, error)
}

type revisionedVaultLifecycle interface {
	LifecycleSnapshot() session.LifecycleSnapshot
	OpenAtRevision(session.MutationRevision, string, vault.MasterKey) error
	OpenRemoteAtRevision(session.MutationRevision, webdav.Client, string, vault.MasterKey) error
	SaveAtRevision(session.MutationRevision) error
	LockAtRevision(session.MutationRevision) error
	UnlockAtRevision(session.MutationRevision, vault.MasterKey) error
}

type rankedBrowserMatch struct {
	match    *keepassgov1.BrowserLoginMatch
	score    int
	resource apitokens.Resource
	decision apitokens.Decision
}

func NewServer(model vault.Model, profiles map[string]passwords.Profile, clipboardWriter clipboard.Writer) *Server {
	return &Server{
		model:     model,
		profiles:  profiles,
		clipboard: clipboardWriter,
		approvals: apiapproval.NewBroker(30 * time.Second),
		audit:     apiaudit.New(200),
	}
}

func NewServerWithLifecycle(model vault.Model, profiles map[string]passwords.Profile, clipboardWriter clipboard.Writer, lifecycle lifecycleBackend) *Server {
	server := NewServer(model, profiles, clipboardWriter)
	server.lifecycle = lifecycle
	if _, ok := lifecycle.(revisionedVaultLifecycle); ok {
		server.seedModel = model.Clone()
	}
	return server
}

func (s *Server) ApprovalBroker() *apiapproval.Broker {
	return s.approvals
}

func (s *Server) AuditLog() *apiaudit.Log {
	return s.audit
}

func (s *Server) SetChangeNotifier(notify func()) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notify = notify
}

func (s *Server) ResolveApproval(id string, outcome apiapproval.Outcome) (apiapproval.Request, *apitokens.PolicyRule, error) {
	if outcome.IsPermanent() {
		_, locked := s.snapshotModel()
		if lifecycle, ok := s.lifecycle.(revisionedVaultLifecycle); ok {
			locked = lifecycle.LifecycleSnapshot().Locked
		}
		if locked {
			return apiapproval.Request{}, nil, status.Error(codes.FailedPrecondition, "unlock the vault before saving an approval rule")
		}
	}
	return s.approvals.Resolve(id, outcome)
}

func (s *Server) SetSessionState(model vault.Model, locked, dirty bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setModelLocked(model, locked)
	s.dirty = dirty
}

func (s *Server) setModelLocked(model vault.Model, locked bool) {
	if lifecycle, ok := s.lifecycle.(revisionedVaultLifecycle); ok {
		snapshot := lifecycle.LifecycleSnapshot()
		s.revision, s.lockedAuthorization = snapshot.Revision, snapshot.Projection
		model, locked = snapshot.Model, snapshot.Locked
		if snapshot.Initial {
			model = s.seedModel
		} else {
			s.seedModel = vault.Model{}
		}
	} else if lifecycle, ok := s.lifecycle.(revisionedMutationLifecycle); ok {
		current, revision, err := lifecycle.MutationSnapshot()
		s.revision = revision
		if err != nil {
			s.locked = true
			return
		}
		model, locked = current, false
	}
	s.model, s.locked = model, locked
}

type mutationAuthorizationKey struct{}

func (s *Server) beginMutation(ctx context.Context) (context.Context, *session.MutationRevision) {
	ctx, revision, _, _ := s.beginAuthorization(ctx)
	return ctx, revision
}

func (s *Server) beginAuthorization(ctx context.Context) (context.Context, *session.MutationRevision, vault.Model, bool) {
	ctx, revision, model, locked, _ := s.beginAuthorizationWithProjection(ctx)
	return ctx, revision, model, locked
}

func (s *Server) beginAuthorizationWithProjection(ctx context.Context) (context.Context, *session.MutationRevision, vault.Model, bool, session.LockedAuthorization) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setModelLocked(s.model, s.locked)
	// Only this request's own successful policy write may advance the
	// revision threaded through its sequential authorization checks.
	revision := s.revision
	return context.WithValue(ctx, mutationAuthorizationKey{}, &revision), &revision, s.model, s.locked, s.lockedAuthorization
}

func (s *Server) beginAuthorizedRead(ctx context.Context) (context.Context, *session.MutationRevision, vault.Model, apitokens.Token, error) {
	ctx, revision, model, locked := s.beginAuthorization(ctx)
	if locked {
		return ctx, nil, vault.Model{}, apitokens.Token{}, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	token, err := s.authenticateModel(ctx, model)
	return ctx, revision, model, token, err
}

func (s *Server) GetSessionStatus(ctx context.Context, _ *keepassgov1.GetSessionStatusRequest) (*keepassgov1.GetSessionStatusResponse, error) {
	_, revision, model, locked, projection := s.beginAuthorizationWithProjection(ctx)
	token, err := s.authenticateLifecycleModel(ctx, model, locked, projection)
	if err != nil {
		return nil, err
	}
	pendingApprovals := s.approvals.Pending()
	var tokenPending uint32
	for _, pending := range pendingApprovals {
		if pending.TokenID == token.ID {
			tokenPending++
		}
	}
	s.mu.RLock()
	dirty := s.dirty
	s.mu.RUnlock()
	if !s.authorizationRevisionMatches(*revision, locked) {
		return nil, mapLifecycleError("return session status", session.ErrVaultSelectionChanged)
	}

	count := len(model.Entries)
	if _, ok := s.lifecycle.(revisionedVaultLifecycle); ok && locked {
		count = projection.EntryCount
	}
	return &keepassgov1.GetSessionStatusResponse{
		Locked:                    locked,
		Dirty:                     dirty,
		EntryCount:                uint32(count),
		PendingApprovalCount:      uint32(len(pendingApprovals)),
		TokenPendingApprovalCount: tokenPending,
	}, nil
}

func (s *Server) OpenVault(ctx context.Context, req *keepassgov1.OpenVaultRequest) (*keepassgov1.OpenVaultResponse, error) {

	key := vault.MasterKey{Password: req.GetPassword(), KeyFileData: append([]byte(nil), req.GetKeyFileData()...)}
	if err := s.runVaultLifecycle(ctx, "open vault",
		func(l lifecycleBackend) error { return l.Open(req.GetPath(), key) },
		func(l revisionedVaultLifecycle, rev session.MutationRevision) error {
			return l.OpenAtRevision(rev, req.GetPath(), key)
		},
	); err != nil {
		return nil, err
	}

	model, err := s.lifecycle.Current()
	if err != nil {
		return nil, mapLifecycleError("load opened vault", err)
	}

	s.mu.Lock()
	s.setModelLocked(model, false)
	s.dirty = false
	s.mu.Unlock()

	return &keepassgov1.OpenVaultResponse{}, nil
}

func (s *Server) OpenRemoteVault(ctx context.Context, req *keepassgov1.OpenRemoteVaultRequest) (*keepassgov1.OpenRemoteVaultResponse, error) {

	client := webdav.Client{
		BaseURL:  req.GetBaseUrl(),
		Username: req.GetUsername(),
		Password: req.GetPassword(),
	}
	key := vault.MasterKey{Password: req.GetMasterPassword(), KeyFileData: append([]byte(nil), req.GetKeyFileData()...)}
	if err := s.runVaultLifecycle(ctx, "open remote vault",
		func(l lifecycleBackend) error { return l.OpenRemote(client, req.GetPath(), key) },
		func(l revisionedVaultLifecycle, rev session.MutationRevision) error {
			return l.OpenRemoteAtRevision(rev, client, req.GetPath(), key)
		},
	); err != nil {
		return nil, err
	}

	model, err := s.lifecycle.Current()
	if err != nil {
		return nil, mapLifecycleError("load opened remote vault", err)
	}

	s.mu.Lock()
	s.setModelLocked(model, false)
	s.dirty = false
	s.mu.Unlock()

	return &keepassgov1.OpenRemoteVaultResponse{}, nil
}

func (s *Server) SaveVault(ctx context.Context, _ *keepassgov1.SaveVaultRequest) (*keepassgov1.SaveVaultResponse, error) {

	if err := s.runVaultLifecycle(ctx, "save vault",
		func(l lifecycleBackend) error { return l.Save() },
		func(l revisionedVaultLifecycle, rev session.MutationRevision) error { return l.SaveAtRevision(rev) },
	); err != nil {
		return nil, err
	}

	s.mu.Lock()
	s.dirty = false
	s.mu.Unlock()

	return &keepassgov1.SaveVaultResponse{}, nil
}

func (s *Server) LockVault(ctx context.Context, _ *keepassgov1.LockVaultRequest) (*keepassgov1.LockVaultResponse, error) {

	if err := s.runVaultLifecycle(ctx, "lock vault",
		func(l lifecycleBackend) error { return l.Lock() },
		func(l revisionedVaultLifecycle, rev session.MutationRevision) error { return l.LockAtRevision(rev) },
	); err != nil {
		return nil, err
	}

	s.mu.Lock()
	if _, ok := s.lifecycle.(revisionedVaultLifecycle); ok {
		s.setModelLocked(vault.Model{}, true)
	} else {
		s.locked = true
	}
	s.mu.Unlock()

	return &keepassgov1.LockVaultResponse{}, nil
}

func (s *Server) UnlockVault(ctx context.Context, req *keepassgov1.UnlockVaultRequest) (*keepassgov1.UnlockVaultResponse, error) {

	key := vault.MasterKey{Password: req.GetPassword(), KeyFileData: append([]byte(nil), req.GetKeyFileData()...)}
	if err := s.runVaultLifecycle(ctx, "unlock vault",
		func(l lifecycleBackend) error { return l.Unlock(key) },
		func(l revisionedVaultLifecycle, rev session.MutationRevision) error {
			return l.UnlockAtRevision(rev, key)
		},
	); err != nil {
		return nil, err
	}

	model, err := s.lifecycle.Current()
	if err != nil {
		return nil, mapLifecycleError("load unlocked vault", err)
	}

	s.mu.Lock()
	s.setModelLocked(model, false)
	s.mu.Unlock()

	return &keepassgov1.UnlockVaultResponse{}, nil
}

func (s *Server) FindBrowserLogins(ctx context.Context, req *keepassgov1.FindBrowserLoginsRequest) (*keepassgov1.FindBrowserLoginsResponse, error) {
	ctx, revision, model, locked := s.beginAuthorization(ctx)
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	displayModel := visibleModel(model)
	token, err := s.authenticateModel(ctx, model)
	if err != nil {
		return nil, err
	}
	pageHost, err := normalizedBrowserHost(req.GetPageUrl())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	var matches []rankedBrowserMatch
	for _, entry := range displayModel.Entries {
		quality, score := classifyBrowserEntry(pageHost, entry)
		if score == 0 {
			continue
		}
		resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: entry.Path}
		matches = append(matches, rankedBrowserMatch{
			match: &keepassgov1.BrowserLoginMatch{
				Id:       entry.ID,
				Title:    entry.Title,
				Username: entry.Username,
				Url:      entry.URL,
				Path:     append([]string(nil), entry.Path...),
				Quality:  quality,
			},
			score:    score,
			resource: resource,
			decision: evaluateAuthorization(model, token, apitokens.OperationListEntries, resource),
		})
	}
	slices.SortFunc(matches, func(a, b rankedBrowserMatch) int {
		switch {
		case a.score != b.score:
			return b.score - a.score
		case a.match.GetTitle() != b.match.GetTitle():
			return strings.Compare(a.match.GetTitle(), b.match.GetTitle())
		case a.match.GetUsername() != b.match.GetUsername():
			return strings.Compare(a.match.GetUsername(), b.match.GetUsername())
		default:
			return strings.Compare(a.match.GetId(), b.match.GetId())
		}
	})
	out, err := s.authorizedBrowserMatches(ctx, token, matches)
	if err != nil {
		return nil, err
	}
	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return browser login matches", session.ErrVaultSelectionChanged)
	}
	switch len(out) {
	case 1:
		s.audit.Record(apiaudit.Event{
			Type:       apiaudit.EventAutofillFound,
			TokenID:    token.ID,
			TokenName:  token.Name,
			ClientName: token.ClientName,
			Operation:  apitokens.OperationListEntries,
			Message:    "browser login match found for " + pageHost,
		})
	case 2, 3, 4, 5:
		s.audit.Record(apiaudit.Event{
			Type:       apiaudit.EventAutofillAmbiguous,
			TokenID:    token.ID,
			TokenName:  token.Name,
			ClientName: token.ClientName,
			Operation:  apitokens.OperationListEntries,
			Message:    "browser login search returned multiple matches for " + pageHost,
		})
	}
	return &keepassgov1.FindBrowserLoginsResponse{Matches: out}, nil
}

func (s *Server) authorizedBrowserMatches(ctx context.Context, token apitokens.Token, matches []rankedBrowserMatch) ([]*keepassgov1.BrowserLoginMatch, error) {
	out := make([]*keepassgov1.BrowserLoginMatch, 0, len(matches))
	for _, match := range matches {
		if match.decision == apitokens.DecisionAllow {
			out = append(out, match.match)
		}
	}
	if len(out) != 0 {
		return out, nil
	}
	for _, match := range matches {
		if match.decision != apitokens.DecisionPrompt {
			continue
		}
		if _, err := s.authorizeResourceRequest(ctx, token, apitokens.OperationListEntries, match.resource); err != nil {
			return nil, err
		}
		return s.authorizedBrowserMatchesWithinPath(ctx, token, matches, match.resource.Path)
	}
	return out, nil
}

func (s *Server) authorizedBrowserMatchesWithinPath(_ context.Context, _ apitokens.Token, matches []rankedBrowserMatch, path []string) ([]*keepassgov1.BrowserLoginMatch, error) {
	out := make([]*keepassgov1.BrowserLoginMatch, 0, len(matches))
	for _, match := range matches {
		if len(path) > len(match.resource.Path) {
			continue
		}
		if !slices.Equal(path, match.resource.Path[:len(path)]) {
			continue
		}
		if match.decision == apitokens.DecisionDeny {
			continue
		}
		out = append(out, match.match)
	}
	return out, nil
}

func (s *Server) GetBrowserCredential(ctx context.Context, req *keepassgov1.GetBrowserCredentialRequest) (*keepassgov1.GetBrowserCredentialResponse, error) {
	ctx, revision, model, locked := s.beginAuthorization(ctx)
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	token, err := s.authenticateModel(ctx, model)
	if err != nil {
		return nil, err
	}
	entry, err := findEntryByID(model, req.GetId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if pageURL := strings.TrimSpace(req.GetPageUrl()); pageURL != "" {
		pageHost, err := normalizedBrowserHost(pageURL)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		if _, score := classifyBrowserEntry(pageHost, entry); score == 0 {
			return nil, status.Error(codes.InvalidArgument, "entry url does not match requested page")
		}
	}
	return s.browserCredential(ctx, revision, token, entry)
}

func (s *Server) browserCredential(ctx context.Context, revision *session.MutationRevision, token apitokens.Token, entry vault.Entry) (*keepassgov1.GetBrowserCredentialResponse, error) {
	resource := apitokens.Resource{
		Kind:        apitokens.ResourceEntry,
		EntryID:     entry.ID,
		Path:        entry.Path,
		DisplayName: entry.Title,
	}
	details := apiapproval.Details{
		Action:     apiapproval.ActionRetrieveCredential,
		TargetName: entry.Title,
		TargetPath: entry.Path,
	}
	if strings.TrimSpace(entry.Username) != "" {
		if _, err := s.authorizeResourceRequestWithDetails(ctx, token, apitokens.OperationCopyUsername, resource, details); err != nil {
			return nil, err
		}
	}
	if _, err := s.authorizeResourceRequestWithDetails(ctx, token, apitokens.OperationCopyPassword, resource, details); err != nil {
		return nil, err
	}
	if strings.TrimSpace(entry.URL) != "" {
		if _, err := s.authorizeResourceRequestWithDetails(ctx, token, apitokens.OperationCopyURL, resource, details); err != nil {
			return nil, err
		}
	}
	// A one-time approval has no policy commit to catch a vault change.
	// Recheck the live revision, even if the hosted cache has not refreshed.
	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return browser credential", session.ErrVaultSelectionChanged)
	}
	s.audit.Record(apiaudit.Event{
		Type:       apiaudit.EventAutofillFound,
		TokenID:    token.ID,
		TokenName:  token.Name,
		ClientName: token.ClientName,
		Operation:  apitokens.OperationCopyPassword,
		Resource:   resource,
		Message:    browserCredentialAuditMessage(entry),
	})
	return &keepassgov1.GetBrowserCredentialResponse{
		Id:       entry.ID,
		Username: entry.Username,
		Password: entry.Password,
		Url:      entry.URL,
	}, nil
}

func (s *Server) authorizationRevisionCurrent(revision session.MutationRevision) bool {
	return s.authorizationRevisionMatches(revision, false)
}

func (s *Server) authorizationRevisionMatches(revision session.MutationRevision, locked bool) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.locked != locked || revision != s.revision {
		return false
	}
	if lifecycle, ok := s.lifecycle.(revisionedMutationLifecycle); ok {
		_, current, err := lifecycle.MutationSnapshot()
		return current == revision && ((!locked && err == nil) || (locked && errors.Is(err, session.ErrLocked)))
	}
	return true
}

func browserCredentialAuditMessage(entry vault.Entry) string {
	name := strings.TrimSpace(entry.Title)
	if name == "" {
		name = entry.ID
	}
	return "browser credential returned for " + name
}

func mapLifecycleError(operation string, err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return status.Errorf(codes.NotFound, "%s: %v", operation, err)
	case errors.Is(err, vault.ErrInvalidMasterKey):
		return status.Errorf(codes.InvalidArgument, "%s: %v", operation, err)
	case errors.Is(err, session.ErrLocked), errors.Is(err, session.ErrNoPath):
		return status.Errorf(codes.FailedPrecondition, "%s: %v", operation, err)
	case errors.Is(err, webdav.ErrConflict), errors.Is(err, session.ErrVaultSelectionChanged):
		return status.Errorf(codes.Aborted, "%s: %v", operation, err)
	default:
		return status.Errorf(codes.Internal, "%s: %v", operation, err)
	}
}

func (s *Server) ListEntries(ctx context.Context, req *keepassgov1.ListEntriesRequest) (*keepassgov1.ListEntriesResponse, error) {
	ctx, revision, model, locked := s.beginAuthorization(ctx)
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	displayModel := visibleModel(model)
	internalPath := expandClientPath(displayModel, req.GetPath())
	token, err := s.authenticateModel(ctx, model)
	if err != nil {
		return nil, err
	}
	var entries []vault.Entry
	if strings.TrimSpace(req.GetQuery()) != "" {
		results := displayModel.Search(req.GetQuery())
		entries, err = s.authorizedSearchEntries(ctx, displayModel, token, internalPath, results)
		if err != nil {
			return nil, err
		}
	} else {
		resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: internalPath}
		if _, err := s.authorizeResourceRequest(ctx, token, apitokens.OperationListEntries, resource); err != nil {
			return nil, err
		}
		entries = displayModel.EntriesInPath(internalPath)
	}

	resp := &keepassgov1.ListEntriesResponse{
		Entries: make([]*keepassgov1.Entry, 0, len(entries)),
	}
	for _, entry := range entries {
		resp.Entries = append(resp.Entries, entryToProtoWithModel(displayModel, entry))
	}

	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return listed entries", session.ErrVaultSelectionChanged)
	}
	return resp, nil
}

func (s *Server) authorizedSearchEntries(ctx context.Context, model vault.Model, token apitokens.Token, path []string, results []vault.SearchResult) ([]vault.Entry, error) {
	entries := make([]vault.Entry, 0, len(results))
	var promptResource *apitokens.Resource
	for _, result := range results {
		entry := result.Entry
		if !hasPathPrefix(path, entry.Path) {
			continue
		}
		resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: entry.Path}
		switch evaluateAuthorization(model, token, apitokens.OperationListEntries, resource) {
		case apitokens.DecisionAllow:
			entries = append(entries, entry)
		case apitokens.DecisionPrompt:
			if promptResource == nil {
				candidate := resource
				promptResource = &candidate
			}
		}
	}
	if len(entries) != 0 || promptResource == nil {
		return entries, nil
	}
	if _, err := s.authorizeResourceRequest(ctx, token, apitokens.OperationListEntries, *promptResource); err != nil {
		return nil, err
	}
	return authorizedSearchEntriesWithinPath(path, promptResource.Path, results), nil
}

func authorizedSearchEntriesWithinPath(requestPath, approvedPath []string, results []vault.SearchResult) []vault.Entry {
	entries := make([]vault.Entry, 0, len(results))
	for _, result := range results {
		entry := result.Entry
		if !hasPathPrefix(requestPath, entry.Path) {
			continue
		}
		if !hasPathPrefix(approvedPath, entry.Path) {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

func (s *Server) ListGroups(ctx context.Context, req *keepassgov1.ListGroupsRequest) (*keepassgov1.ListGroupsResponse, error) {
	ctx, revision, model, token, err := s.beginAuthorizedRead(ctx)
	if err != nil {
		return nil, err
	}
	displayModel := visibleModel(model)
	internalPath := expandClientPath(displayModel, req.GetPath())
	if _, err := s.authorizeResourceRequest(ctx, token, apitokens.OperationListGroups, apitokens.Resource{Kind: apitokens.ResourceGroup, Path: internalPath}); err != nil {
		return nil, err
	}

	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return vault data", session.ErrVaultSelectionChanged)
	}
	return &keepassgov1.ListGroupsResponse{
		Names: displayModel.ChildGroups(internalPath),
	}, nil
}

func (s *Server) mutateAuthorizedVisiblePath(ctx context.Context, clientPath []string, op apitokens.Operation, mutate func(*vault.Model, []string) error) error {
	ctx, revision := s.beginMutation(ctx)
	model, locked := s.snapshotModel()
	if locked {
		return status.Error(codes.FailedPrecondition, "vault is locked")
	}
	internalPath := expandClientPath(visibleModel(model), clientPath)
	if _, err := s.authorizePathRequest(ctx, op, internalPath); err != nil {
		return err
	}
	return s.mutateAuthorizedModel(*revision, func(model *vault.Model) error {
		return mutate(model, internalPath)
	})
}

func (s *Server) mutateAuthorizedModel(revision session.MutationRevision, mutate func(*vault.Model) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()
	if err := mutate(&next); err != nil {
		return err
	}
	return s.syncMutationLocked(revision, next)
}

func (s *Server) CreateGroup(ctx context.Context, req *keepassgov1.CreateGroupRequest) (*keepassgov1.CreateGroupResponse, error) {
	if err := s.mutateAuthorizedVisiblePath(ctx, req.GetParentPath(), apitokens.OperationMutateGroup, func(model *vault.Model, parentPath []string) error {
		if err := model.CreateGroup(parentPath, req.GetName()); err != nil {
			return status.Error(codes.FailedPrecondition, err.Error())
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &keepassgov1.CreateGroupResponse{}, nil
}

func (s *Server) RenameGroup(ctx context.Context, req *keepassgov1.RenameGroupRequest) (*keepassgov1.RenameGroupResponse, error) {
	if err := s.mutateAuthorizedVisiblePath(ctx, req.GetPath(), apitokens.OperationMutateGroup, func(model *vault.Model, groupPath []string) error {
		if err := model.RenameGroup(groupPath, req.GetNewName()); err != nil {
			if errors.Is(err, vault.ErrEntryNotFound) {
				return status.Error(codes.NotFound, err.Error())
			}
			if errors.Is(err, vault.ErrReservedGroupPath) || errors.Is(err, vault.ErrGroupAnchor) {
				return status.Error(codes.FailedPrecondition, err.Error())
			}
			return status.Errorf(codes.Internal, "rename group: %v", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &keepassgov1.RenameGroupResponse{}, nil
}

func (s *Server) DeleteGroup(ctx context.Context, req *keepassgov1.DeleteGroupRequest) (*keepassgov1.DeleteGroupResponse, error) {
	if err := s.mutateAuthorizedVisiblePath(ctx, req.GetPath(), apitokens.OperationMutateGroup, func(model *vault.Model, groupPath []string) error {
		if err := model.DeleteGroup(groupPath); err != nil {
			switch {
			case errors.Is(err, vault.ErrEntryNotFound):
				return status.Error(codes.NotFound, err.Error())
			case errors.Is(err, vault.ErrGroupNotEmpty), errors.Is(err, vault.ErrReservedGroupPath), errors.Is(err, vault.ErrGroupAnchor):
				return status.Error(codes.FailedPrecondition, err.Error())
			default:
				return status.Errorf(codes.Internal, "delete group: %v", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &keepassgov1.DeleteGroupResponse{}, nil
}

func (s *Server) UpsertEntry(ctx context.Context, req *keepassgov1.UpsertEntryRequest) (*keepassgov1.UpsertEntryResponse, error) {
	if req.GetEntry() == nil {
		return nil, status.Error(codes.InvalidArgument, "missing entry")
	}

	ctx, revision := s.beginMutation(ctx)
	model, locked := s.snapshotModel()
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	entry := entryFromProtoWithModel(visibleModel(model), req.GetEntry())
	if _, err := s.authorizeUpsertEntryRequest(ctx, entry); err != nil {
		return nil, err
	}
	if err := s.mutateAuthorizedModel(*revision, func(model *vault.Model) error {
		if err := model.ValidateEntryPath(entry.Path); err != nil {
			return status.Error(codes.FailedPrecondition, err.Error())
		}
		model.UpsertEntry(entry)
		return nil
	}); err != nil {
		return nil, err
	}

	return &keepassgov1.UpsertEntryResponse{Entry: entryToProtoWithModel(visibleModel(model), entry)}, nil
}

func (s *Server) DeleteEntry(ctx context.Context, req *keepassgov1.DeleteEntryRequest) (*keepassgov1.DeleteEntryResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	model, locked := s.snapshotModel()
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	if entry, err := findEntryByID(model, req.GetId()); err == nil {
		if _, err := s.authorizeEntryRequest(ctx, apitokens.OperationMutateEntry, entry); err != nil {
			return nil, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()

	if err := next.DeleteEntry(req.GetId()); err != nil {
		if errors.Is(err, vault.ErrEntryNotFound) {
			return nil, status.Error(codes.NotFound, err.Error())
		}
		return nil, status.Errorf(codes.Internal, "delete entry: %v", err)
	}

	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}
	return &keepassgov1.DeleteEntryResponse{}, nil
}

func (s *Server) RestoreEntry(ctx context.Context, req *keepassgov1.RestoreEntryRequest) (*keepassgov1.RestoreEntryResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	model, locked := s.snapshotModel()
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}

	var restored vault.Entry
	for _, entry := range model.RecycleBin {
		if entry.ID == req.GetId() {
			restored = entry
			break
		}
	}
	if restored.ID != "" {
		if _, err := s.authorizeEntryRequest(ctx, apitokens.OperationMutateEntry, restored); err != nil {
			return nil, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()

	if err := next.RestoreEntry(req.GetId()); err != nil {
		if errors.Is(err, vault.ErrEntryNotFound) {
			return nil, status.Error(codes.NotFound, err.Error())
		}
		if errors.Is(err, vault.ErrReservedGroupPath) {
			return nil, status.Error(codes.FailedPrecondition, err.Error())
		}
		return nil, status.Errorf(codes.Internal, "restore entry: %v", err)
	}

	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}
	return &keepassgov1.RestoreEntryResponse{Entry: entryToProtoWithModel(visibleModel(model), restored)}, nil
}

func (s *Server) ListEntryHistory(ctx context.Context, req *keepassgov1.ListEntryHistoryRequest) (*keepassgov1.ListEntryHistoryResponse, error) {
	ctx, revision, model, token, err := s.beginAuthorizedRead(ctx)
	if err != nil {
		return nil, err
	}

	entry, err := findEntryByID(model, req.GetId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if _, err := s.authorizeModelEntry(ctx, token, apitokens.OperationReadEntry, entry); err != nil {
		return nil, err
	}

	resp := &keepassgov1.ListEntryHistoryResponse{
		Entries: make([]*keepassgov1.Entry, 0, len(entry.History)),
	}
	for _, historical := range entry.History {
		resp.Entries = append(resp.Entries, entryToProtoWithModel(visibleModel(model), historical))
	}
	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return vault data", session.ErrVaultSelectionChanged)
	}
	return resp, nil
}

func (s *Server) RestoreEntryHistory(ctx context.Context, req *keepassgov1.RestoreEntryHistoryRequest) (*keepassgov1.RestoreEntryHistoryResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	model, locked := s.snapshotModel()
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	entry, err := findEntryByID(model, req.GetId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if _, err := s.authorizeEntryRequest(ctx, apitokens.OperationMutateEntry, entry); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()
	if err := next.RestoreEntryVersion(req.GetId(), int(req.GetHistoryIndex())); err != nil {
		if errors.Is(err, vault.ErrEntryNotFound) {
			return nil, status.Error(codes.NotFound, err.Error())
		}
		return nil, status.Errorf(codes.Internal, "restore entry history: %v", err)
	}

	entry, err = findEntryByID(next, req.GetId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}
	return &keepassgov1.RestoreEntryHistoryResponse{Entry: entryToProtoWithModel(visibleModel(s.model), entry)}, nil
}

func (s *Server) ListTemplates(ctx context.Context, _ *keepassgov1.ListTemplatesRequest) (*keepassgov1.ListTemplatesResponse, error) {
	ctx, revision, model, token, err := s.beginAuthorizedRead(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.authorizeResourceRequest(ctx, token, apitokens.OperationListTemplates, apitokens.Resource{Kind: apitokens.ResourceGroup, Path: templatePolicyPath}); err != nil {
		return nil, err
	}
	resp := &keepassgov1.ListTemplatesResponse{
		Templates: make([]*keepassgov1.Entry, 0, len(model.Templates)),
	}
	for _, template := range model.Templates {
		resp.Templates = append(resp.Templates, entryToProtoWithModel(visibleModel(model), template))
	}

	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return vault data", session.ErrVaultSelectionChanged)
	}
	return resp, nil
}

func (s *Server) UpsertTemplate(ctx context.Context, req *keepassgov1.UpsertTemplateRequest) (*keepassgov1.UpsertTemplateResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	if req.GetTemplate() == nil {
		return nil, status.Error(codes.InvalidArgument, "missing template")
	}
	if _, err := s.authorizeTemplateRequest(ctx, apitokens.OperationMutateTemplate, req.GetTemplate().GetId()); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()

	if s.locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}

	entry := entryFromProtoWithModel(visibleModel(next), req.GetTemplate())
	next.UpsertTemplate(entry)
	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}

	return &keepassgov1.UpsertTemplateResponse{Template: entryToProtoWithModel(visibleModel(s.model), entry)}, nil
}

func (s *Server) DeleteTemplate(ctx context.Context, req *keepassgov1.DeleteTemplateRequest) (*keepassgov1.DeleteTemplateResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	if _, err := s.authorizeTemplateRequest(ctx, apitokens.OperationMutateTemplate, req.GetId()); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()

	if s.locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}

	if err := next.DeleteTemplate(req.GetId()); err != nil {
		if errors.Is(err, vault.ErrEntryNotFound) {
			return nil, status.Error(codes.NotFound, err.Error())
		}
		return nil, status.Errorf(codes.Internal, "delete template: %v", err)
	}
	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}

	return &keepassgov1.DeleteTemplateResponse{}, nil
}

func (s *Server) InstantiateTemplate(ctx context.Context, req *keepassgov1.InstantiateTemplateRequest) (*keepassgov1.InstantiateTemplateResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	if req.GetOverrides() == nil {
		return nil, status.Error(codes.InvalidArgument, "missing overrides")
	}
	if _, err := s.authorizeTemplateRequest(ctx, apitokens.OperationListTemplates, req.GetTemplateId()); err != nil {
		return nil, err
	}
	model, _ := s.snapshotModel()
	overridePath := expandClientPath(visibleModel(model), req.GetOverrides().GetPath())
	if _, err := s.authorizePathRequest(ctx, apitokens.OperationMutateEntry, overridePath); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()

	if s.locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}

	overrides := entryFromProtoWithModel(visibleModel(next), req.GetOverrides())
	entry, err := next.InstantiateTemplate(req.GetTemplateId(), overrides)
	if err != nil {
		if errors.Is(err, vault.ErrEntryNotFound) {
			return nil, status.Error(codes.NotFound, err.Error())
		}
		return nil, status.Errorf(codes.Internal, "instantiate template: %v", err)
	}

	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}
	return &keepassgov1.InstantiateTemplateResponse{Entry: entryToProtoWithModel(visibleModel(s.model), entry)}, nil
}

func (s *Server) ListAttachments(ctx context.Context, req *keepassgov1.ListAttachmentsRequest) (*keepassgov1.ListAttachmentsResponse, error) {
	ctx, revision, model, token, err := s.beginAuthorizedRead(ctx)
	if err != nil {
		return nil, err
	}

	entry, err := findEntryByID(model, req.GetEntryId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if _, err := s.authorizeModelEntry(ctx, token, apitokens.OperationReadEntry, entry); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(entry.Attachments))
	for name := range entry.Attachments {
		names = append(names, name)
	}
	slices.Sort(names)

	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return vault data", session.ErrVaultSelectionChanged)
	}
	return &keepassgov1.ListAttachmentsResponse{Names: names}, nil
}

func (s *Server) UploadAttachment(ctx context.Context, req *keepassgov1.UploadAttachmentRequest) (*keepassgov1.UploadAttachmentResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	model, locked := s.snapshotModel()
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	entry, err := findEntryByID(model, req.GetEntryId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if _, err := s.authorizeEntryRequest(ctx, apitokens.OperationMutateEntry, entry); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()
	entry, index, err := findMutableEntryByID(&next, req.GetEntryId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}

	if entry.Attachments == nil {
		entry.Attachments = map[string][]byte{}
	}
	entry.Attachments[req.GetName()] = append([]byte(nil), req.GetContent()...)
	next.Entries[index] = entry
	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}

	return &keepassgov1.UploadAttachmentResponse{}, nil
}

func (s *Server) DownloadAttachment(ctx context.Context, req *keepassgov1.DownloadAttachmentRequest) (*keepassgov1.DownloadAttachmentResponse, error) {
	ctx, revision, model, token, err := s.beginAuthorizedRead(ctx)
	if err != nil {
		return nil, err
	}

	entry, err := findEntryByID(model, req.GetEntryId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if _, err := s.authorizeModelEntry(ctx, token, apitokens.OperationReadEntry, entry); err != nil {
		return nil, err
	}

	content, ok := entry.Attachments[req.GetName()]
	if !ok {
		return nil, status.Error(codes.NotFound, "attachment not found")
	}

	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return vault data", session.ErrVaultSelectionChanged)
	}
	return &keepassgov1.DownloadAttachmentResponse{
		Content: append([]byte(nil), content...),
	}, nil
}

func (s *Server) DeleteAttachment(ctx context.Context, req *keepassgov1.DeleteAttachmentRequest) (*keepassgov1.DeleteAttachmentResponse, error) {
	ctx, revision := s.beginMutation(ctx)
	model, locked := s.snapshotModel()
	if locked {
		return nil, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	entry, err := findEntryByID(model, req.GetEntryId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if _, err := s.authorizeEntryRequest(ctx, apitokens.OperationMutateEntry, entry); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.model.Clone()
	entry, index, err := findMutableEntryByID(&next, req.GetEntryId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}

	if _, ok := entry.Attachments[req.GetName()]; !ok {
		return nil, status.Error(codes.NotFound, "attachment not found")
	}

	delete(entry.Attachments, req.GetName())
	if len(entry.Attachments) == 0 {
		entry.Attachments = nil
	}
	next.Entries[index] = entry
	if err := s.syncMutationLocked(*revision, next); err != nil {
		return nil, err
	}

	return &keepassgov1.DeleteAttachmentResponse{}, nil
}

func (s *Server) CopyEntryField(ctx context.Context, req *keepassgov1.CopyEntryFieldRequest) (*keepassgov1.CopyEntryFieldResponse, error) {
	ctx, revision, model, token, err := s.beginAuthorizedRead(ctx)
	if err != nil {
		return nil, err
	}
	entry, err := findEntryByID(model, req.GetId())
	if err != nil {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	if _, err := s.authorizeModelEntry(ctx, token, copyOperation(req.GetTarget()), entry); err != nil {
		return nil, err
	}

	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("copy entry field", session.ErrVaultSelectionChanged)
	}
	service := clipboard.Service{Writer: s.clipboard}
	if err := service.Copy(model, req.GetId(), clipboard.Target(req.GetTarget())); err != nil {
		switch {
		case errors.Is(err, vault.ErrEntryNotFound):
			return nil, status.Error(codes.NotFound, err.Error())
		case errors.Is(err, clipboard.ErrUnsupportedTarget):
			return nil, status.Error(codes.InvalidArgument, err.Error())
		default:
			return nil, status.Errorf(codes.Internal, "copy entry field: %v", err)
		}
	}

	return &keepassgov1.CopyEntryFieldResponse{}, nil
}

func (s *Server) GeneratePassword(ctx context.Context, req *keepassgov1.GeneratePasswordRequest) (*keepassgov1.GeneratePasswordResponse, error) {
	ctx, revision, _, token, err := s.beginAuthorizedRead(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.authorizeResourceRequest(ctx, token, apitokens.OperationGeneratePassword, apitokens.Resource{Kind: apitokens.ResourceGroup, Path: vaultPolicyPath}); err != nil {
		return nil, err
	}
	profile, err := passwords.LookupProfile(req.GetProfile(), s.profiles)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	password, err := passwords.Generate(profile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "generate password: %v", err)
	}

	if !s.authorizationRevisionCurrent(*revision) {
		return nil, mapLifecycleError("return vault data", session.ErrVaultSelectionChanged)
	}
	return &keepassgov1.GeneratePasswordResponse{Password: password}, nil
}

func entryToProtoWithModel(model vault.Model, entry vault.Entry) *keepassgov1.Entry {
	return &keepassgov1.Entry{
		Id:       entry.ID,
		Title:    entry.Title,
		Username: entry.Username,
		Password: entry.Password,
		Url:      entry.URL,
		Notes:    entry.Notes,
		Tags:     append([]string(nil), entry.Tags...),
		Path:     collapseInternalPath(model, entry.Path),
		Fields:   maps.Clone(entry.Fields),
	}
}

func entryFromProtoWithModel(model vault.Model, entry *keepassgov1.Entry) vault.Entry {
	return vault.Entry{
		ID:       entry.GetId(),
		Title:    entry.GetTitle(),
		Username: entry.GetUsername(),
		Password: entry.GetPassword(),
		URL:      entry.GetUrl(),
		Notes:    entry.GetNotes(),
		Tags:     append([]string(nil), entry.GetTags()...),
		Path:     expandClientPath(model, entry.GetPath()),
		Fields:   maps.Clone(entry.GetFields()),
	}
}

func expandClientPath(model vault.Model, path []string) []string {
	root := vaultview.HiddenRoot(model)
	if root == "" {
		return append([]string(nil), path...)
	}
	if len(path) == 0 {
		return []string{root}
	}
	if path[0] == root {
		return append([]string(nil), path...)
	}
	return append([]string{root}, path...)
}

func collapseInternalPath(model vault.Model, path []string) []string {
	root := vaultview.HiddenRoot(model)
	if root == "" || len(path) == 0 || path[0] != root {
		return append([]string(nil), path...)
	}
	return append([]string(nil), path[1:]...)
}

func findEntryByID(model vault.Model, id string) (vault.Entry, error) {
	for _, entry := range model.Entries {
		if entry.ID == id {
			return entry, nil
		}
	}
	return vault.Entry{}, vault.ErrEntryNotFound
}

func findMutableEntryByID(model *vault.Model, id string) (vault.Entry, int, error) {
	for i, entry := range model.Entries {
		if entry.ID == id {
			entry.Attachments = maps.Clone(entry.Attachments)
			return entry, i, nil
		}
	}
	return vault.Entry{}, -1, vault.ErrEntryNotFound
}

func normalizedBrowserHost(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("parse page url: %w", err)
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", fmt.Errorf("page url must include a hostname")
	}
	return host, nil
}

func normalizedBrowserEntryHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err == nil {
		if host := strings.ToLower(parsed.Hostname()); host != "" {
			return host
		}
	}
	if !strings.Contains(raw, "://") {
		parsed, err = url.Parse("https://" + raw)
		if err == nil {
			return strings.ToLower(parsed.Hostname())
		}
	}
	return ""
}

func browserURLFieldKey(key string) bool {
	if strings.EqualFold(key, "KP2A_URL") {
		return true
	}
	if len(key) > len("KP2A_URL_") && strings.EqualFold(key[:len("KP2A_URL_")], "KP2A_URL_") {
		return numericBrowserURLSuffix(key[len("KP2A_URL_"):])
	}
	if len(key) <= len("URL") || !strings.EqualFold(key[:len("URL")], "URL") {
		return false
	}
	return numericBrowserURLSuffix(key[len("URL"):])
}

func numericBrowserURLSuffix(suffix string) bool {
	if suffix == "" {
		return false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func browserEntryURLs(entry vault.Entry) []string {
	urls := make([]string, 0, 1+len(entry.Fields))
	if raw := strings.TrimSpace(entry.URL); raw != "" {
		urls = append(urls, raw)
	}
	if len(entry.Fields) == 0 {
		return urls
	}
	keys := slices.Collect(maps.Keys(entry.Fields))
	slices.Sort(keys)
	for _, key := range keys {
		if !browserURLFieldKey(key) {
			continue
		}
		if raw := strings.TrimSpace(entry.Fields[key]); raw != "" {
			urls = append(urls, raw)
		}
	}
	return urls
}

func classifyBrowserEntry(pageHost string, entry vault.Entry) (string, int) {
	bestQuality := ""
	bestScore := 0
	for _, rawURL := range browserEntryURLs(entry) {
		quality, score := classifyBrowserEntryMatch(pageHost, rawURL)
		if score > bestScore {
			bestQuality = quality
			bestScore = score
		}
	}
	return bestQuality, bestScore
}

func classifyBrowserEntryMatch(pageHost, rawEntryURL string) (string, int) {
	entryHost := normalizedBrowserEntryHost(rawEntryURL)
	if entryHost == "" {
		return "", 0
	}
	switch {
	case pageHost == entryHost:
		return "exact-host", 3
	case strings.HasSuffix(pageHost, "."+entryHost):
		return "subdomain", 2
	default:
		return "", 0
	}
}

func hasPathPrefix(prefix, path []string) bool {
	if len(prefix) > len(path) {
		return false
	}
	return slices.Equal(prefix, path[:len(prefix)])
}

func visibleModel(model vault.Model) vault.Model {
	out := model
	out.Entries = nil
	for _, entry := range model.Entries {
		token, ok, err := apitokens.TokenFromEntry(entry)
		if err == nil && ok && token.ID != "" {
			continue
		}
		out.Entries = append(out.Entries, entry)
	}
	out.Groups = nil
	tokenPath := model.NormalizeEntryPath(apitokens.EntryPath)
	for _, path := range model.Groups {
		if hasPathPrefix(tokenPath, model.NormalizeEntryPath(path)) {
			continue
		}
		out.Groups = append(out.Groups, path)
	}
	return out
}

func (s *Server) snapshotModel() (vault.Model, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.model, s.locked
}

var timeNow = func() time.Time { return time.Now().UTC() }

var (
	vaultPolicyPath    = []string{"Root"}
	templatePolicyPath = []string{"Root", "Templates"}
)

func (s *Server) authenticateRequest(ctx context.Context) (apitokens.Token, error) {
	model, _ := s.snapshotModel()
	return s.authenticateModel(ctx, model)
}

func (s *Server) authenticateModel(ctx context.Context, model vault.Model) (apitokens.Token, error) {
	return s.authenticateTokens(ctx, func() ([]apitokens.Token, error) { return apitokens.Entries(model) })
}

func (s *Server) authenticateLifecycleModel(ctx context.Context, model vault.Model, locked bool, projection session.LockedAuthorization) (apitokens.Token, error) {
	if _, ok := s.lifecycle.(revisionedVaultLifecycle); !ok || !locked {
		return s.authenticateModel(ctx, model)
	}
	return s.authenticateTokens(ctx, func() ([]apitokens.Token, error) {
		if projection.Malformed {
			return nil, errors.New("invalid locked token metadata")
		}
		return projection.Tokens, nil
	})
}

func (s *Server) authenticateTokens(ctx context.Context, load func() ([]apitokens.Token, error)) (apitokens.Token, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return apitokens.Token{}, status.Error(codes.Unauthenticated, "missing metadata")
	}
	values := md.Get("authorization")
	if len(values) == 0 {
		s.audit.Record(apiaudit.Event{Type: apiaudit.EventAuthRejected, Message: "missing authorization"})
		return apitokens.Token{}, status.Error(codes.Unauthenticated, "missing authorization")
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(values[0], prefix) {
		s.audit.Record(apiaudit.Event{Type: apiaudit.EventAuthRejected, Message: "invalid bearer token"})
		return apitokens.Token{}, status.Error(codes.Unauthenticated, "invalid bearer token")
	}
	tokens, err := load()
	if err != nil {
		return apitokens.Token{}, status.Errorf(codes.Internal, "load api tokens: %v", err)
	}
	token, err := apitokens.Authenticate(tokens, strings.TrimSpace(strings.TrimPrefix(values[0], prefix)), timeNow())
	if err != nil {
		switch err {
		case apitokens.ErrInvalidToken, apitokens.ErrExpiredToken, apitokens.ErrDisabledToken:
			s.audit.Record(apiaudit.Event{Type: apiaudit.EventAuthRejected, Message: err.Error()})
			return apitokens.Token{}, status.Error(codes.Unauthenticated, err.Error())
		default:
			return apitokens.Token{}, status.Errorf(codes.Internal, "authenticate api token: %v", err)
		}
	}
	return token, nil
}

func (s *Server) authorizePathRequest(ctx context.Context, op apitokens.Operation, path []string) (apitokens.Token, error) {
	token, err := s.authenticateRequest(ctx)
	if err != nil {
		return apitokens.Token{}, err
	}
	return s.authorizeResourceRequest(ctx, token, op, apitokens.Resource{Kind: apitokens.ResourceGroup, Path: path})
}

func (s *Server) authorizeVaultRequest(ctx context.Context, op apitokens.Operation) (apitokens.Token, error) {
	return s.authorizePathRequest(ctx, op, vaultPolicyPath)
}

func (s *Server) runVaultLifecycle(ctx context.Context, operation string, legacy func(lifecycleBackend) error, commit func(revisionedVaultLifecycle, session.MutationRevision) error) error {
	if lifecycle, ok := s.lifecycle.(revisionedVaultLifecycle); ok {
		ctx, revision, model, locked, projection := s.beginAuthorizationWithProjection(ctx)
		token, err := s.authenticateLifecycleModel(ctx, model, locked, projection)
		if err != nil {
			return err
		}
		resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: vaultPolicyPath}
		if _, err := s.authorizeResourceRequest(ctx, token, apitokens.OperationManageVault, resource); err != nil {
			return err
		}
		if err := commit(lifecycle, *revision); err != nil {
			return mapLifecycleError(operation, err)
		}
		return nil
	}
	if _, err := s.authorizeVaultRequest(ctx, apitokens.OperationManageVault); err != nil {
		return err
	}
	if s.lifecycle == nil {
		return status.Error(codes.FailedPrecondition, "vault lifecycle backend is not configured")
	}
	if err := legacy(s.lifecycle); err != nil {
		return mapLifecycleError(operation, err)
	}
	return nil
}

func (s *Server) authorizeEntryRequest(ctx context.Context, op apitokens.Operation, entry vault.Entry) (apitokens.Token, error) {
	token, err := s.authenticateRequest(ctx)
	if err != nil {
		return apitokens.Token{}, err
	}
	return s.authorizeModelEntry(ctx, token, op, entry)
}

func (s *Server) authorizeModelEntry(ctx context.Context, token apitokens.Token, op apitokens.Operation, entry vault.Entry) (apitokens.Token, error) {
	return s.authorizeResourceRequest(ctx, token, op, apitokens.Resource{Kind: apitokens.ResourceEntry, EntryID: entry.ID, Path: entry.Path})
}

func (s *Server) authorizeUpsertEntryRequest(ctx context.Context, entry vault.Entry) (apitokens.Token, error) {
	token, err := s.authenticateRequest(ctx)
	if err != nil {
		return apitokens.Token{}, err
	}
	model, locked := s.snapshotModel()
	if locked {
		return apitokens.Token{}, status.Error(codes.FailedPrecondition, "vault is locked")
	}
	existing, err := findEntryByID(model, entry.ID)
	switch {
	case err == nil:
		details := apiapproval.Details{
			Action:        apiapproval.ActionUpdateEntry,
			TargetName:    existing.Title,
			TargetPath:    existing.Path,
			ChangedFields: changedEntryFields(existing, entry),
		}
		if _, err := s.authorizeResourceRequestWithDetails(ctx, token, apitokens.OperationMutateEntry, apitokens.Resource{
			Kind:    apitokens.ResourceEntry,
			EntryID: existing.ID,
			Path:    existing.Path,
		}, details); err != nil {
			return apitokens.Token{}, err
		}
		if !slices.Equal(existing.Path, entry.Path) {
			if _, err := s.authorizeResourceRequestWithDetails(ctx, token, apitokens.OperationMutateEntry, apitokens.Resource{
				Kind: apitokens.ResourceGroup,
				Path: entry.Path,
			}, details); err != nil {
				return apitokens.Token{}, err
			}
		}
		return token, nil
	case errors.Is(err, vault.ErrEntryNotFound):
		return s.authorizeResourceRequestWithDetails(ctx, token, apitokens.OperationMutateEntry, apitokens.Resource{
			Kind: apitokens.ResourceGroup,
			Path: entry.Path,
		}, apiapproval.Details{
			Action:        apiapproval.ActionCreateEntry,
			TargetName:    entry.Title,
			TargetPath:    entry.Path,
			ChangedFields: populatedEntryFields(entry),
		})
	default:
		return apitokens.Token{}, status.Errorf(codes.Internal, "lookup existing entry: %v", err)
	}
}

func (s *Server) authorizeTemplateRequest(ctx context.Context, op apitokens.Operation, templateID string) (apitokens.Token, error) {
	token, err := s.authenticateRequest(ctx)
	if err != nil {
		return apitokens.Token{}, err
	}
	return s.authorizeResourceRequest(ctx, token, op, apitokens.Resource{
		Kind:    apitokens.ResourceEntry,
		Path:    templatePolicyPath,
		EntryID: templateID,
	})
}

func (s *Server) authorizeResourceRequest(ctx context.Context, token apitokens.Token, op apitokens.Operation, resource apitokens.Resource) (apitokens.Token, error) {
	return s.authorizeResourceRequestWithDetails(ctx, token, op, resource, apiapproval.Details{})
}

func (s *Server) authorizeResourceRequestWithDetails(
	ctx context.Context,
	token apitokens.Token,
	op apitokens.Operation,
	resource apitokens.Resource,
	details apiapproval.Details,
) (apitokens.Token, error) {
	s.mu.RLock()
	model, revision := s.model, s.revision
	if s.locked && s.lockedAuthorization.Root != "" {
		// Only the root shape is needed to canonicalize a locked policy.
		model = vault.Model{Groups: [][]string{{s.lockedAuthorization.Root}}}
	}
	s.mu.RUnlock()
	mutation, _ := ctx.Value(mutationAuthorizationKey{}).(*session.MutationRevision)
	if mutation != nil && *mutation != revision {
		return apitokens.Token{}, mapLifecycleError("authorize hosted edit", session.ErrVaultSelectionChanged)
	}
	displayResource := displayAuthorizationResource(model, resource)
	displayDetails := displayAuthorizationDetails(displayResource, details)
	switch evaluateAuthorization(model, token, op, resource) {
	case apitokens.DecisionAllow:
		return token, nil
	case apitokens.DecisionDeny:
		return apitokens.Token{}, status.Error(codes.PermissionDenied, "access is not allowed for this token")
	case apitokens.DecisionPrompt:
		s.audit.Record(apiaudit.Event{
			Type:       apiaudit.EventApprovalRequested,
			TokenID:    token.ID,
			TokenName:  token.Name,
			ClientName: token.ClientName,
			Operation:  op,
			Resource:   displayResource,
		})
		result, err := s.approvals.RequestWithDetails(ctx, token, op, displayResource, displayDetails)
		if result.Rule != nil {
			committed, persistErr := s.persistApprovalRule(revision, token.ID, *result.Rule)
			if persistErr != nil {
				return apitokens.Token{}, persistErr
			}
			if mutation != nil {
				*mutation = committed
			}
		}
		switch {
		case err == nil:
			s.audit.Record(apiaudit.Event{
				Type:       apiaudit.EventApprovalAllowed,
				TokenID:    token.ID,
				TokenName:  token.Name,
				ClientName: token.ClientName,
				Operation:  op,
				Resource:   displayResource,
			})
			return token, nil
		case errors.Is(err, apiapproval.ErrRequestDenied):
			s.audit.Record(apiaudit.Event{
				Type:       apiaudit.EventApprovalDenied,
				TokenID:    token.ID,
				TokenName:  token.Name,
				ClientName: token.ClientName,
				Operation:  op,
				Resource:   displayResource,
			})
			return apitokens.Token{}, status.Error(codes.PermissionDenied, "access denied by user approval")
		case errors.Is(err, apiapproval.ErrRequestCanceled):
			s.audit.Record(apiaudit.Event{
				Type:       apiaudit.EventApprovalCanceled,
				TokenID:    token.ID,
				TokenName:  token.Name,
				ClientName: token.ClientName,
				Operation:  op,
				Resource:   displayResource,
			})
			return apitokens.Token{}, status.Error(codes.Unauthenticated, "authorization request canceled")
		case errors.Is(err, apiapproval.ErrRequestTimedOut):
			s.audit.Record(apiaudit.Event{
				Type:       apiaudit.EventApprovalTimedOut,
				TokenID:    token.ID,
				TokenName:  token.Name,
				ClientName: token.ClientName,
				Operation:  op,
				Resource:   displayResource,
			})
			return apitokens.Token{}, status.Error(codes.DeadlineExceeded, "authorization request timed out")
		case errors.Is(err, context.Canceled):
			return apitokens.Token{}, status.Error(codes.Canceled, "authorization request canceled")
		case errors.Is(err, context.DeadlineExceeded):
			return apitokens.Token{}, status.Error(codes.DeadlineExceeded, "authorization request timed out")
		default:
			return apitokens.Token{}, status.Errorf(codes.Internal, "await authorization request: %v", err)
		}
	default:
		return apitokens.Token{}, status.Error(codes.PermissionDenied, "access is not allowed for this token")
	}
}

func changedEntryFields(existing, updated vault.Entry) []string {
	var fields []string
	if existing.Title != updated.Title {
		fields = append(fields, "Title")
	}
	if existing.Username != updated.Username {
		fields = append(fields, "Username")
	}
	if existing.Password != updated.Password {
		fields = append(fields, "Password")
	}
	if existing.URL != updated.URL {
		fields = append(fields, "Website URL")
	}
	if existing.Notes != updated.Notes {
		fields = append(fields, "Notes")
	}
	if !slices.Equal(existing.Tags, updated.Tags) {
		fields = append(fields, "Tags")
	}
	if !maps.Equal(existing.Fields, updated.Fields) {
		fields = append(fields, "Custom fields")
	}
	if !slices.Equal(existing.Path, updated.Path) {
		fields = append(fields, "Location")
	}
	slices.Sort(fields)
	return fields
}

func populatedEntryFields(entry vault.Entry) []string {
	var fields []string
	if strings.TrimSpace(entry.Title) != "" {
		fields = append(fields, "Title")
	}
	if strings.TrimSpace(entry.Username) != "" {
		fields = append(fields, "Username")
	}
	if entry.Password != "" {
		fields = append(fields, "Password")
	}
	if strings.TrimSpace(entry.URL) != "" {
		fields = append(fields, "Website URL")
	}
	if strings.TrimSpace(entry.Notes) != "" {
		fields = append(fields, "Notes")
	}
	if len(entry.Tags) > 0 {
		fields = append(fields, "Tags")
	}
	if len(entry.Fields) > 0 {
		fields = append(fields, "Custom fields")
	}
	slices.Sort(fields)
	return fields
}

func displayAuthorizationDetails(resource apitokens.Resource, details apiapproval.Details) apiapproval.Details {
	if strings.TrimSpace(details.TargetName) == "" {
		details.TargetName = resource.DisplayName
	}
	if len(details.TargetPath) == 0 {
		details.TargetPath = resource.Path
	} else {
		details.TargetPath = displayAuthorizationPath(details.TargetPath)
	}
	details.ChangedFields = slices.Clone(details.ChangedFields)
	return details
}

func (s *Server) persistApprovalRule(revision session.MutationRevision, tokenID string, rule apitokens.PolicyRule) (session.MutationRevision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if revision != s.revision {
		return session.MutationRevision{}, mapLifecycleError("persist approval decision", session.ErrVaultSelectionChanged)
	}
	if _, ok := s.lifecycle.(revisionedVaultLifecycle); ok && s.locked {
		return session.MutationRevision{}, status.Error(codes.FailedPrecondition, "unlock the vault before saving an approval rule")
	}

	next := s.model.Clone()
	for i, entry := range next.Entries {
		token, ok, err := apitokens.TokenFromEntry(entry)
		if err != nil || !ok || token.ID != tokenID {
			continue
		}
		if !hasPolicyRule(token.Policies, rule) {
			token.Policies = append(token.Policies, rule)
		}
		next.Entries[i] = token.Entry(entry.Path)
		if err := s.syncMutationLocked(revision, next); err != nil {
			return session.MutationRevision{}, err
		}
		return s.revision, nil
	}
	return session.MutationRevision{}, status.Error(codes.NotFound, "api token entry not found")
}

func (s *Server) syncMutationLocked(revision session.MutationRevision, next vault.Model) error {
	if lifecycle, ok := s.lifecycle.(revisionedMutationLifecycle); ok {
		if revision != s.revision {
			return mapLifecycleError("commit hosted edit", session.ErrVaultSelectionChanged)
		}
		model, committed, err := lifecycle.CommitMutation(revision, next)
		if err != nil {
			return mapLifecycleError("commit hosted edit", err)
		}
		next, s.revision = model, committed
	} else if lifecycle, ok := s.lifecycle.(modelReplaceableLifecycle); ok {
		lifecycle.Replace(next)
		// Replacement can assign identities to groups implied by entry
		// paths. Feed those records into the next API mutation without
		// guessing identity by path after a deliberate delete or recreate.
		if normalized, err := lifecycle.Current(); err == nil {
			next = normalized.Clone()
		}
	}
	s.model, s.dirty = next, true
	if s.notify != nil {
		s.notify()
	}
	return nil
}

func hasPolicyRule(rules []apitokens.PolicyRule, target apitokens.PolicyRule) bool {
	for _, rule := range rules {
		if rule.Effect != target.Effect || rule.Operation != target.Operation {
			continue
		}
		if rule.Resource.Kind != target.Resource.Kind || rule.Resource.EntryID != target.Resource.EntryID {
			continue
		}
		if slices.Equal(rule.Resource.Path, target.Resource.Path) {
			return true
		}
	}
	return false
}

func evaluateAuthorization(model vault.Model, token apitokens.Token, op apitokens.Operation, resource apitokens.Resource) apitokens.Decision {
	return apitokens.Evaluate(canonicalizeTokenForAuthorization(model, token), op, canonicalizeAuthorizationResource(model, resource))
}

func canonicalizeTokenForAuthorization(model vault.Model, token apitokens.Token) apitokens.Token {
	token.Policies = append([]apitokens.PolicyRule(nil), token.Policies...)
	for i := range token.Policies {
		token.Policies[i].Resource = canonicalizeAuthorizationResource(model, token.Policies[i].Resource)
	}
	return token
}

func canonicalizeAuthorizationResource(model vault.Model, resource apitokens.Resource) apitokens.Resource {
	resource.Path = canonicalAuthorizationPath(model, resource.Path)
	return resource
}

func displayAuthorizationResource(model vault.Model, resource apitokens.Resource) apitokens.Resource {
	resource.Path = displayAuthorizationPath(resource.Path)
	if resource.Kind == apitokens.ResourceEntry && strings.TrimSpace(resource.DisplayName) == "" {
		for _, entry := range model.Entries {
			if entry.ID != resource.EntryID {
				continue
			}
			resource.DisplayName = strings.TrimSpace(entry.Title)
			break
		}
	}
	return resource
}

func canonicalAuthorizationPath(model vault.Model, path []string) []string {
	if len(path) == 0 {
		return nil
	}
	if path[0] == vaultview.KeepassRoot {
		return append([]string(nil), path...)
	}
	if path[0] == "Root" {
		if len(path) > 1 && (path[1] == "Templates" || path[1] == "API Tokens") {
			return append([]string(nil), path...)
		}
		return vaultview.VaultRoot(model).ToPhysicalPath(path[1:])
	}
	if path[0] == "Templates" || path[0] == "API Tokens" {
		return append([]string(nil), path...)
	}
	return vaultview.VaultRoot(model).ToPhysicalPath(path)
}

func displayAuthorizationPath(path []string) []string {
	if len(path) == 0 {
		return nil
	}
	if path[0] == vaultview.KeepassRoot {
		return append([]string{"Root"}, append([]string(nil), path[1:]...)...)
	}
	if path[0] == "Root" {
		return append([]string(nil), path...)
	}
	return append([]string(nil), path...)
}

func copyOperation(target string) apitokens.Operation {
	switch clipboard.Target(target) {
	case clipboard.TargetUsername:
		return apitokens.OperationCopyUsername
	case clipboard.TargetURL:
		return apitokens.OperationCopyURL
	default:
		return apitokens.OperationCopyPassword
	}
}
