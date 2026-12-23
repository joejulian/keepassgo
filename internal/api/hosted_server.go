package api

import (
	"context"
	"errors"
	"os"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apiaudit"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	"git.julianfamily.org/keepassgo/internal/webdav"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// HostedServer serves the dormant adapter path without a legacy model or
// lifecycle backend. The embedded gRPC stubs reject all unmigrated RPCs.
type HostedServer struct {
	keepassgov1.UnimplementedVaultServiceServer

	adapter   HostedAdapter
	approvals *apiapproval.Broker
	audit     *apiaudit.Log
}

var _ keepassgov1.VaultServiceServer = (*HostedServer)(nil)

// NewHostedServer constructs the adapter-only service. StartHost deliberately
// does not use it while UI and RPC migration is incomplete.
func NewHostedServer(adapter HostedAdapter) *HostedServer {
	return &HostedServer{
		adapter:   adapter,
		approvals: apiapproval.NewBroker(30 * time.Second),
		audit:     apiaudit.New(200),
	}
}

// ApprovalBroker returns the broker for hosted approval requests.
func (s *HostedServer) ApprovalBroker() *apiapproval.Broker { return s.approvals }

// AuditLog returns the hosted service's audit log.
func (s *HostedServer) AuditLog() *apiaudit.Log { return s.audit }

func (s *HostedServer) GetSessionStatus(ctx context.Context, _ *keepassgov1.GetSessionStatusRequest) (*keepassgov1.GetSessionStatusResponse, error) {
	view, request, token, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	state := view.State()
	response := sessionStatus(s.approvals.Pending(), token.ID, state.Locked, state.Dirty, uint32(view.EntryCount()))
	if err := request.Check(ctx); err != nil {
		return nil, hostedRPCError(err)
	}
	return response, nil
}

func (s *HostedServer) OpenVault(ctx context.Context, req *keepassgov1.OpenVaultRequest) (*keepassgov1.OpenVaultResponse, error) {
	if err := s.lifecycle(ctx, HostedLifecycleChange{
		Kind: HostedOpen, Path: req.GetPath(),
		Key: vault.MasterKey{Password: req.GetPassword(), KeyFileData: req.GetKeyFileData()},
	}); err != nil {
		return nil, err
	}
	return &keepassgov1.OpenVaultResponse{}, nil
}

func (s *HostedServer) SaveVault(ctx context.Context, _ *keepassgov1.SaveVaultRequest) (*keepassgov1.SaveVaultResponse, error) {
	if err := s.lifecycle(ctx, HostedLifecycleChange{Kind: HostedSave}); err != nil {
		return nil, err
	}
	return &keepassgov1.SaveVaultResponse{}, nil
}

func (s *HostedServer) LockVault(ctx context.Context, _ *keepassgov1.LockVaultRequest) (*keepassgov1.LockVaultResponse, error) {
	if err := s.lifecycle(ctx, HostedLifecycleChange{Kind: HostedLock}); err != nil {
		return nil, err
	}
	return &keepassgov1.LockVaultResponse{}, nil
}

func (s *HostedServer) UnlockVault(ctx context.Context, req *keepassgov1.UnlockVaultRequest) (*keepassgov1.UnlockVaultResponse, error) {
	if err := s.lifecycle(ctx, HostedLifecycleChange{
		Kind: HostedUnlock,
		Key:  vault.MasterKey{Password: req.GetPassword(), KeyFileData: req.GetKeyFileData()},
	}); err != nil {
		return nil, err
	}
	return &keepassgov1.UnlockVaultResponse{}, nil
}

func (s *HostedServer) begin(ctx context.Context) (HostedSnapshot, HostedRequest, apitokens.Token, error) {
	if s.adapter == nil {
		return HostedSnapshot{}, HostedRequest{}, apitokens.Token{}, status.Error(codes.FailedPrecondition, "hosted vault adapter is not configured")
	}
	bearer, err := requestBearer(ctx, s.audit)
	if err != nil {
		return HostedSnapshot{}, HostedRequest{}, apitokens.Token{}, err
	}
	view, request := BeginHostedRequest(s.adapter)
	token, err := view.Authenticate(bearer, time.Now())
	return view, request, token, mapAuthenticationError(s.audit, err)
}

func (s *HostedServer) lifecycle(ctx context.Context, change HostedLifecycleChange) error {
	const op = apitokens.OperationManageVault
	resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: vaultPolicyPath}
	request, token, decision, err := s.lifecycleDecision(ctx, resource)
	if err != nil {
		return err
	}
	if err := s.authorizeHosted(ctx, &request, token, op, resource, apiapproval.Details{}, decision); err != nil {
		return err
	}
	if token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now()) {
		return mapAuthenticationError(s.audit, apitokens.ErrExpiredToken)
	}
	// Lifecycle rechecks the pinned version after approval; the dispatcher
	// checks again at admission and fences completion against the target.
	if err := request.Lifecycle(ctx, change); err != nil {
		return hostedRPCError(err)
	}
	return nil
}

func (s *HostedServer) checkHostedRequest(ctx context.Context, request HostedRequest, token apitokens.Token) error {
	if err := request.Check(ctx); err != nil {
		return hostedRPCError(err)
	}
	// Check can contend with the publisher; recheck cancellation afterward.
	if err := ctx.Err(); err != nil {
		return hostedRPCError(err)
	}
	if token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now()) {
		return mapAuthenticationError(s.audit, apitokens.ErrExpiredToken)
	}
	return nil
}

// lifecycleDecision drops the snapshot before any approval wait. The
// continuation carries only the adapter and the authorized version.
func (s *HostedServer) lifecycleDecision(ctx context.Context, resource apitokens.Resource) (HostedRequest, apitokens.Token, apitokens.Decision, error) {
	view, request, token, err := s.begin(ctx)
	if err != nil {
		return HostedRequest{}, apitokens.Token{}, apitokens.DecisionDeny, err
	}
	if err := request.Check(ctx); err != nil {
		return HostedRequest{}, apitokens.Token{}, apitokens.DecisionDeny, hostedRPCError(err)
	}
	return request, token, view.Evaluate(token, apitokens.OperationManageVault, resource), nil
}

// hostedRPCError classifies known errors without exposing backend error text,
// which can contain lifecycle inputs or filesystem details.
func hostedRPCError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "hosted vault request canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "hosted vault request timed out")
	case errors.Is(err, vaultowner.ErrStale), errors.Is(err, vaultowner.ErrWriteBusy), errors.Is(err, webdav.ErrConflict):
		return status.Error(codes.Aborted, "hosted vault changed or is busy")
	case errors.Is(err, vaultowner.ErrClosed):
		return status.Error(codes.Unavailable, "hosted vault owner is closed")
	case errors.Is(err, vaultowner.ErrQueueFull):
		return status.Error(codes.ResourceExhausted, "hosted vault queue is full")
	case errors.Is(err, vaultowner.ErrLocked), errors.Is(err, session.ErrLocked), errors.Is(err, session.ErrNoPath):
		return status.Error(codes.FailedPrecondition, "hosted vault state does not permit this operation")
	case errors.Is(err, os.ErrNotExist):
		return status.Error(codes.NotFound, "vault not found")
	case errors.Is(err, vault.ErrInvalidMasterKey):
		return status.Error(codes.InvalidArgument, "invalid master key")
	default:
		return status.Error(codes.Internal, "hosted vault operation failed")
	}
}
