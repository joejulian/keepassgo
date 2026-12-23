package api

import (
	"context"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// FindBrowserLogins returns authorized matches from a single publication.
func (s *HostedServer) FindBrowserLogins(ctx context.Context, req *keepassgov1.FindBrowserLoginsRequest) (*keepassgov1.FindBrowserLoginsResponse, error) {
	pageHost, request, token, matches, err := s.hostedBrowserMatches(ctx, req.GetPageUrl())
	if err != nil {
		return nil, err
	}
	out, err := authorizedBrowserMatches(matches, func(candidate rankedBrowserMatch) error {
		return s.authorizeHostedBrowser(ctx, request, token, apitokens.OperationListEntries, candidate.resource, apiapproval.Details{}, candidate.decision)
	})
	if err != nil {
		return nil, err
	}
	if err := s.checkHostedBrowser(ctx, request, token); err != nil {
		return nil, err
	}
	auditBrowserMatches(s.audit, token, pageHost, len(out))
	return &keepassgov1.FindBrowserLoginsResponse{Matches: out}, nil
}

// hostedBrowserMatches retains only match metadata and the pinned continuation.
func (s *HostedServer) hostedBrowserMatches(ctx context.Context, pageURL string) (string, HostedRequest, apitokens.Token, []rankedBrowserMatch, error) {
	view, request, token, err := s.beginHostedBrowser(ctx)
	if err != nil {
		return "", HostedRequest{}, apitokens.Token{}, nil, err
	}
	pageHost, err := normalizedBrowserHost(pageURL)
	if err != nil {
		return "", HostedRequest{}, apitokens.Token{}, nil, err
	}
	matches := rankBrowserMatches(view.State().Model.Clone(), pageHost, func(resource apitokens.Resource) apitokens.Decision {
		return view.Evaluate(token, apitokens.OperationListEntries, resource)
	})
	return pageHost, request, token, matches, nil
}

type hostedCredentialPlan struct {
	resource apitokens.Resource
	details  apiapproval.Details
	fields   []hostedFieldDecision
}

type hostedFieldDecision struct {
	op       apitokens.Operation
	decision apitokens.Decision
}

// GetBrowserCredential releases fields only after authorizing them against
// the same publication used to identify the entry.
func (s *HostedServer) GetBrowserCredential(ctx context.Context, req *keepassgov1.GetBrowserCredentialRequest) (*keepassgov1.GetBrowserCredentialResponse, error) {
	request, token, plan, err := s.hostedBrowserCredentialPlan(ctx, req)
	if err != nil {
		return nil, err
	}
	for _, field := range plan.fields {
		if err := s.authorizeHostedBrowser(ctx, request, token, field.op, plan.resource, plan.details, field.decision); err != nil {
			return nil, err
		}
	}

	// Reacquire only the publication that authorized the request. Never
	// resolve an approved ID against a different revision or attachment.
	if err := s.checkHostedBrowser(ctx, request, token); err != nil {
		return nil, err
	}
	state := request.adapter.Snapshot().State()
	if state.Version != request.version || state.Locked {
		return nil, hostedRPCError(vaultowner.ErrStale)
	}
	entry, err := hostedBrowserEntry(state.Model, plan.resource.EntryID)
	if err != nil {
		return nil, err
	}
	if err := s.checkHostedBrowser(ctx, request, token); err != nil {
		return nil, err
	}
	return browserCredentialResponse(s.audit, token, plan.resource, entry), nil
}

// hostedBrowserCredentialPlan drops the decoded model and credential before
// any approval can block.
func (s *HostedServer) hostedBrowserCredentialPlan(ctx context.Context, req *keepassgov1.GetBrowserCredentialRequest) (HostedRequest, apitokens.Token, hostedCredentialPlan, error) {
	view, request, token, err := s.beginHostedBrowser(ctx)
	if err != nil {
		return HostedRequest{}, apitokens.Token{}, hostedCredentialPlan{}, err
	}
	entry, err := hostedBrowserEntry(view.State().Model, req.GetId())
	if err != nil {
		return HostedRequest{}, apitokens.Token{}, hostedCredentialPlan{}, err
	}
	if err := validateBrowserCredentialPage(entry, req.GetPageUrl()); err != nil {
		return HostedRequest{}, apitokens.Token{}, hostedCredentialPlan{}, err
	}
	resource, details, operations := browserCredentialAuthorization(entry)
	plan := hostedCredentialPlan{resource: resource, details: details}
	for _, op := range operations {
		plan.fields = append(plan.fields, hostedFieldDecision{op: op, decision: view.Evaluate(token, op, resource)})
	}
	return request, token, plan, nil
}

func hostedBrowserEntry(model vaultowner.FrozenModel, id string) (vault.Entry, error) {
	var target vault.Entry
	found := false
	for _, entry := range visibleModel(model.Clone()).Entries {
		if entry.ID != id || id == "" {
			continue
		}
		if found {
			return vault.Entry{}, status.Error(codes.FailedPrecondition, "browser entry identity is ambiguous")
		}
		target, found = entry, true
	}
	if !found {
		return vault.Entry{}, status.Error(codes.NotFound, "browser entry not found")
	}
	return target, nil
}

func (s *HostedServer) beginHostedBrowser(ctx context.Context) (HostedSnapshot, HostedRequest, apitokens.Token, error) {
	view, request, token, err := s.begin(ctx)
	if err != nil {
		return HostedSnapshot{}, HostedRequest{}, apitokens.Token{}, err
	}
	if err := s.checkHostedBrowser(ctx, request, token); err != nil {
		return HostedSnapshot{}, HostedRequest{}, apitokens.Token{}, err
	}
	if view.State().Locked {
		return HostedSnapshot{}, HostedRequest{}, apitokens.Token{}, hostedRPCError(vaultowner.ErrLocked)
	}
	return view, request, token, nil
}

func (s *HostedServer) authorizeHostedBrowser(ctx context.Context, request HostedRequest, token apitokens.Token, op apitokens.Operation, resource apitokens.Resource, details apiapproval.Details, decision apitokens.Decision) error {
	if err := s.checkHostedBrowser(ctx, request, token); err != nil {
		return err
	}
	resource.Path = displayAuthorizationPath(resource.Path)
	details = displayAuthorizationDetails(resource, details)
	// A remembered decision requires owned, version-bound rule persistence.
	_, err := authorizeDecision(ctx, s.approvals, s.audit, token, op, resource, details, decision, nil)
	return err
}

func (s *HostedServer) checkHostedBrowser(ctx context.Context, request HostedRequest, token apitokens.Token) error {
	if err := request.Check(ctx); err != nil {
		return hostedRPCError(err)
	}
	// Check can contend with the publisher; cancellation during it must
	// not turn into a successful credential response.
	if err := ctx.Err(); err != nil {
		return hostedRPCError(err)
	}
	if token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now()) {
		return mapAuthenticationError(s.audit, apitokens.ErrExpiredToken)
	}
	return nil
}
