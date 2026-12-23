package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	"git.julianfamily.org/keepassgo/internal/vaultview"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const hostedEntryOperation = apitokens.OperationMutateEntry

type hostedEntryCheck struct {
	resource apitokens.Resource
	details  apiapproval.Details
	decision apitokens.Decision
}

type hostedEntryPlan struct {
	checks   []hostedEntryCheck
	edit     func(*vault.Model) error
	resultID string // Empty for DeleteEntry, which returns no entry.
}

// UpsertEntry creates an entry or replaces its editable fields.
func (s *HostedServer) UpsertEntry(ctx context.Context, req *keepassgov1.UpsertEntryRequest) (*keepassgov1.UpsertEntryResponse, error) {
	input := req.GetEntry()
	if input == nil {
		return nil, status.Error(codes.InvalidArgument, "missing entry")
	}
	entry, err := s.changeHostedEntry(ctx, func(view HostedSnapshot, token apitokens.Token, model vault.Model) (hostedEntryPlan, error) {
		return planHostedUpsert(view, token, model, entryFromProtoWithModel(visibleModel(model), input))
	})
	if err != nil {
		return nil, err
	}
	return &keepassgov1.UpsertEntryResponse{Entry: entry}, nil
}

// RestoreEntry returns a recycled entry to its original group.
func (s *HostedServer) RestoreEntry(ctx context.Context, req *keepassgov1.RestoreEntryRequest) (*keepassgov1.RestoreEntryResponse, error) {
	id := req.GetId()
	entry, err := s.changeHostedEntry(ctx, func(view HostedSnapshot, token apitokens.Token, model vault.Model) (hostedEntryPlan, error) {
		target, err := requireHostedEntryTarget(model, id, true /* recycled */)
		if err != nil {
			return hostedEntryPlan{}, err
		}
		if err := validateHostedEntryDestination(model, target.Path); err != nil {
			return hostedEntryPlan{}, err
		}
		return hostedEntryPlan{
			checks: []hostedEntryCheck{planHostedEntryCheck(view, token, hostedEntryResource(target), apiapproval.Details{})},
			edit:   func(model *vault.Model) error { return model.RestoreEntry(id) }, resultID: id,
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return &keepassgov1.RestoreEntryResponse{Entry: entry}, nil
}

// RestoreEntryHistory applies the selected history version as a new edit.
func (s *HostedServer) RestoreEntryHistory(ctx context.Context, req *keepassgov1.RestoreEntryHistoryRequest) (*keepassgov1.RestoreEntryHistoryResponse, error) {
	id, index := req.GetId(), req.GetHistoryIndex()
	entry, err := s.changeHostedEntry(ctx, func(view HostedSnapshot, token apitokens.Token, model vault.Model) (hostedEntryPlan, error) {
		target, err := requireHostedEntryTarget(model, id, false /* recycled */)
		if err != nil {
			return hostedEntryPlan{}, err
		}
		if uint64(index) >= uint64(len(target.History)) || isHostedTokenEntry(target.History[index]) {
			return hostedEntryPlan{}, hostedEntryNotFound()
		}
		return hostedEntryPlan{
			checks: []hostedEntryCheck{planHostedEntryCheck(view, token, hostedEntryResource(target), apiapproval.Details{})},
			edit:   func(model *vault.Model) error { return model.RestoreEntryVersion(id, int(index)) }, resultID: id,
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return &keepassgov1.RestoreEntryHistoryResponse{Entry: entry}, nil
}

func planHostedUpsert(view HostedSnapshot, token apitokens.Token, model vault.Model, entry vault.Entry) (hostedEntryPlan, error) {
	if strings.TrimSpace(entry.ID) == "" {
		return hostedEntryPlan{}, status.Error(codes.InvalidArgument, "missing entry ID")
	}
	if isHostedTokenEntry(entry) {
		return hostedEntryPlan{}, status.Error(codes.FailedPrecondition, "API token entries are managed separately")
	}
	existing, err := findHostedEntryTarget(model, entry.ID, false /* recycled */)
	if err != nil {
		return hostedEntryPlan{}, err
	}
	if existing.ID == "" && hostedEntryIDInUse(entry.ID, model.RecycleBin, model.Templates) {
		return hostedEntryPlan{}, status.Error(codes.FailedPrecondition, "entry ID is already in use")
	}
	if err := validateHostedEntryDestination(model, entry.Path); err != nil {
		return hostedEntryPlan{}, err
	}
	destination := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: entry.Path}
	plan := hostedEntryPlan{
		edit: func(model *vault.Model) error {
			model.UpsertEntry(entry)
			return nil
		},
		resultID: entry.ID,
	}
	if existing.ID == "" {
		details := apiapproval.Details{
			Action: apiapproval.ActionCreateEntry, TargetName: entry.Title,
			TargetPath: entry.Path, ChangedFields: populatedEntryFields(entry),
		}
		plan.checks = []hostedEntryCheck{planHostedEntryCheck(view, token, destination, details)}
		return plan, nil
	}
	details := apiapproval.Details{
		Action: apiapproval.ActionUpdateEntry, TargetName: existing.Title,
		TargetPath: existing.Path, ChangedFields: changedEntryFields(existing, entry),
	}
	plan.checks = []hostedEntryCheck{planHostedEntryCheck(view, token, hostedEntryResource(existing), details)}
	if !slices.Equal(existing.Path, entry.Path) {
		details.TargetPath = entry.Path
		plan.checks = append(plan.checks, planHostedEntryCheck(view, token, destination, details))
	}
	return plan, nil
}

func (s *HostedServer) changeHostedEntry(ctx context.Context, prepare func(HostedSnapshot, apitokens.Token, vault.Model) (hostedEntryPlan, error)) (*keepassgov1.Entry, error) {
	request, token, plan, err := s.prepareHostedEntry(ctx, prepare)
	if err != nil {
		return nil, err
	}
	// Check every scope for explicit denies before any prompt can persist a rule.
	for _, check := range plan.checks {
		if check.decision == apitokens.DecisionDeny {
			return nil, status.Error(codes.PermissionDenied, "access is not allowed for this token")
		}
	}
	for _, check := range plan.checks {
		if err := s.checkHostedRequest(ctx, request, token); err != nil {
			return nil, err
		}
		authErr := s.authorizeHosted(ctx, &request, token, hostedEntryOperation, check.resource, check.details, check.decision)
		if authErr != nil && status.Code(authErr) != codes.PermissionDenied {
			return nil, authErr
		}
		if err := s.checkHostedRequest(ctx, request, token); err != nil {
			return nil, err
		}
		if authErr != nil {
			return nil, authErr
		}
	}
	edit, expiresAt := plan.edit, token.ExpiresAt
	next, err := request.mutate(ctx, func(model *vault.Model) error {
		if err := checkHostedEntryAdmission(ctx, expiresAt); err != nil {
			return err
		}
		if err := edit(model); err != nil {
			return err
		}
		return checkHostedEntryAdmission(ctx, expiresAt)
	})
	if errors.Is(err, apitokens.ErrExpiredToken) {
		return nil, mapAuthenticationError(s.audit, apitokens.ErrExpiredToken)
	}
	if err != nil {
		return nil, hostedRPCError(err)
	}
	return s.hostedEntryMutationResult(ctx, next, token, plan.resultID)
}

func checkHostedEntryAdmission(ctx context.Context, expiresAt *time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return apitokens.ErrExpiredToken
	}
	return nil
}

// prepareHostedEntry drops the decoded publication before approval.
func (s *HostedServer) prepareHostedEntry(ctx context.Context, prepare func(HostedSnapshot, apitokens.Token, vault.Model) (hostedEntryPlan, error)) (HostedRequest, apitokens.Token, hostedEntryPlan, error) {
	view, request, token, err := s.begin(ctx)
	if err != nil {
		return HostedRequest{}, apitokens.Token{}, hostedEntryPlan{}, err
	}
	if err := s.checkHostedRequest(ctx, request, token); err != nil {
		return HostedRequest{}, apitokens.Token{}, hostedEntryPlan{}, err
	}
	if view.State().Locked {
		return HostedRequest{}, apitokens.Token{}, hostedEntryPlan{}, hostedRPCError(vaultowner.ErrLocked)
	}
	plan, err := prepare(view, token, view.State().Model.Clone())
	if checkErr := s.checkHostedRequest(ctx, request, token); checkErr != nil {
		return HostedRequest{}, apitokens.Token{}, hostedEntryPlan{}, checkErr
	}
	return request, token, plan, err
}

func (s *HostedServer) hostedEntryMutationResult(ctx context.Context, request HostedRequest, token apitokens.Token, id string) (*keepassgov1.Entry, error) {
	if err := s.checkHostedRequest(ctx, request, token); err != nil || id == "" {
		return nil, err
	}
	state := request.adapter.Snapshot().State()
	if state.Version != request.version || state.Locked {
		return nil, hostedRPCError(vaultowner.ErrStale)
	}
	model := state.Model.Clone()
	entry, err := requireHostedEntryTarget(model, id, false /* recycled */)
	if err != nil {
		return nil, err
	}
	result := entryToProtoWithModel(visibleModel(model), entry)
	if err := s.checkHostedRequest(ctx, request, token); err != nil {
		return nil, err
	}
	return result, nil
}

func hostedEntryResource(entry vault.Entry) apitokens.Resource {
	return apitokens.Resource{
		Kind: apitokens.ResourceEntry, EntryID: entry.ID, Path: entry.Path,
		DisplayName: strings.TrimSpace(entry.Title),
	}
}

func planHostedEntryCheck(view HostedSnapshot, token apitokens.Token, resource apitokens.Resource, details apiapproval.Details) hostedEntryCheck {
	root := view.auth.root
	resource.Path = hostedEntryPolicyPath(root, resource.Path)
	details.TargetPath = hostedEntryPolicyPath(root, details.TargetPath)
	if len(root) != 0 {
		root = []string{vaultview.KeepassRoot}
	}
	decision := evaluateAuthorizationWithRoot(root, token, hostedEntryOperation, resource)
	return hostedEntryCheck{resource: resource, details: details, decision: decision}
}

func hostedEntryPolicyPath(root, path []string) []string {
	if len(root) != 0 && hasPathPrefix(root, path) {
		return append([]string{vaultview.KeepassRoot}, path[len(root):]...)
	}
	return path
}

func validateHostedEntryDestination(model vault.Model, path []string) error {
	root := vaultview.HiddenRoot(visibleModel(model))
	relative := path
	if root != "" && len(path) != 0 && path[0] == root {
		relative = path[1:]
	}
	if (len(relative) != 0 && relative[0] == "API Tokens") ||
		hasPathPrefix(model.NormalizeEntryPath(apitokens.EntryPath), model.NormalizeEntryPath(path)) {
		return status.Error(codes.FailedPrecondition, "reserved entry destination")
	}
	for _, segment := range path {
		if strings.ContainsRune(segment, 0) {
			return status.Error(codes.InvalidArgument, "invalid entry path")
		}
	}
	if err := model.ValidateEntryPath(path); err != nil {
		return status.Error(codes.FailedPrecondition, "reserved entry destination")
	}
	return nil
}

func isHostedTokenEntry(entry vault.Entry) bool {
	return entry.Fields[apitokens.FieldType] == apitokens.EntryTypeAPIToken
}

func hostedEntryNotFound() error {
	return status.Error(codes.NotFound, vault.ErrEntryNotFound.Error())
}

func requireHostedEntryTarget(model vault.Model, id string, recycled bool) (vault.Entry, error) {
	entry, err := findHostedEntryTarget(model, id, recycled)
	if err == nil && entry.ID == "" {
		err = hostedEntryNotFound()
	}
	return entry, err
}

// findHostedEntryTarget treats another collection's ID as occupied, not available for upsert or restore.
func findHostedEntryTarget(model vault.Model, id string, recycled bool) (vault.Entry, error) {
	if id == "" {
		return vault.Entry{}, hostedEntryNotFound()
	}
	target, other := model.Entries, model.RecycleBin
	if recycled {
		target, other = other, target
	}
	var found vault.Entry
	for _, entry := range target {
		if entry.ID != id {
			continue
		}
		if isHostedTokenEntry(entry) {
			return vault.Entry{}, hostedEntryNotFound()
		}
		if found.ID != "" {
			return vault.Entry{}, status.Error(codes.FailedPrecondition, "entry identity is ambiguous")
		}
		found = entry
	}
	if found.ID != "" && hostedEntryIDInUse(id, other, model.Templates) {
		return vault.Entry{}, status.Error(codes.FailedPrecondition, "entry ID is already in use")
	}
	return found, nil
}

func hostedEntryIDInUse(id string, collections ...[]vault.Entry) bool {
	for _, entries := range collections {
		if slices.ContainsFunc(entries, func(entry vault.Entry) bool { return entry.ID == id }) {
			return true
		}
	}
	return false
}
