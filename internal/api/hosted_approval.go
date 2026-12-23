package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// authorizeHosted advances the request only through its own remembered
// decision. Independent edits are never a valid continuation of an approval.
func (s *HostedServer) authorizeHosted(ctx context.Context, request *HostedRequest, token apitokens.Token, op apitokens.Operation, resource apitokens.Resource, details apiapproval.Details, decision apitokens.Decision) error {
	display := resource
	display.Path = displayAuthorizationPath(resource.Path)
	details = displayAuthorizationDetails(display, details)
	_, err := authorizeDecision(ctx, s.approvals, s.audit, token, op, display, details, decision, func(rule apitokens.PolicyRule) error {
		next, err := request.rememberApproval(ctx, token.ID, rule)
		switch {
		case errors.Is(err, vaultowner.ErrLocked):
			return status.Error(codes.Unimplemented, "permanent approvals are not supported while locked")
		case errors.Is(err, apitokens.ErrInvalidToken), errors.Is(err, apitokens.ErrDisabledToken), errors.Is(err, apitokens.ErrExpiredToken):
			return mapAuthenticationError(s.audit, err)
		case err != nil:
			return hostedRPCError(err)
		}
		if err := s.checkHostedRequest(ctx, next, token); err != nil {
			return err
		}
		*request = next
		return nil
	})
	return err
}

func (r HostedRequest) rememberApproval(ctx context.Context, tokenID string, rule apitokens.PolicyRule) (HostedRequest, error) {
	if err := ctx.Err(); err != nil {
		return HostedRequest{}, err
	}
	view := r.adapter.Snapshot()
	if view.state.Version != r.version {
		return HostedRequest{}, vaultowner.ErrStale
	}
	if view.state.Locked {
		return HostedRequest{}, vaultowner.ErrLocked
	}
	if view.auth.invalid {
		return HostedRequest{}, errHostedTokenData
	}
	_, err := eligibleHostedToken(view.auth.tokens, tokenID)
	if err != nil {
		return HostedRequest{}, err
	}
	rule.Resource.Path = slices.Clone(rule.Resource.Path)
	return r.mutate(ctx, func(model *vault.Model) error {
		return appendHostedApprovalRule(model, tokenID, rule)
	})
}

func eligibleHostedToken(tokens []apitokens.Token, id string) (apitokens.Token, error) {
	var match *apitokens.Token
	for i := range tokens {
		if id == "" || tokens[i].ID != id {
			continue
		}
		if match != nil {
			return apitokens.Token{}, apitokens.ErrInvalidToken
		}
		match = &tokens[i]
	}
	if match == nil {
		return apitokens.Token{}, apitokens.ErrInvalidToken
	}
	if match.Disabled || match.RevokedAt != nil {
		return apitokens.Token{}, apitokens.ErrDisabledToken
	}
	if match.ExpiresAt != nil && !match.ExpiresAt.After(time.Now()) {
		return apitokens.Token{}, apitokens.ErrExpiredToken
	}
	return *match, nil
}

// appendHostedApprovalRule edits only the policy field of the existing token
// entry, preserving its identity, verifier and unrelated KDBX metadata.
func appendHostedApprovalRule(model *vault.Model, tokenID string, rule apitokens.PolicyRule) error {
	tokens, err := apitokens.Entries(*model)
	if err != nil {
		return errHostedTokenData
	}
	token, err := eligibleHostedToken(tokens, tokenID)
	if err != nil {
		return err
	}
	if hasPolicyRule(token.Policies, rule) {
		return vaultowner.ErrStale
	}
	data, err := json.Marshal(append(token.Policies, rule))
	if err != nil {
		return err
	}
	for i := range model.Entries {
		entry := &model.Entries[i]
		if entry.Fields[apitokens.FieldType] == apitokens.EntryTypeAPIToken && entry.Fields[apitokens.FieldTokenID] == tokenID {
			entry.Fields[apitokens.FieldPolicies] = string(data)
			return nil
		}
	}
	return apitokens.ErrInvalidToken
}
