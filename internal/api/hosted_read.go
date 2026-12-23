package api

import (
	"context"
	"slices"
	"strings"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type hostedReadPlan struct {
	resource apitokens.Resource
	decision apitokens.Decision
}

// ListEntries lists one group or searches its subtree in the checked vault.
func (s *HostedServer) ListEntries(ctx context.Context, req *keepassgov1.ListEntriesRequest) (*keepassgov1.ListEntriesResponse, error) {
	const op = apitokens.OperationListEntries
	query := req.GetQuery()
	search := strings.TrimSpace(query) != ""
	return hostedRead(ctx, s, op, func(view HostedSnapshot, token apitokens.Token) (hostedReadPlan, error) {
		model := visibleModel(view.State().Model.Clone())
		path := expandClientPath(model, req.GetPath())
		if !search {
			return hostedGroupReadPlan(view, token, op, path), nil
		}
		// As in the legacy search, prefer existing allows to a prompt.
		var prompt hostedReadPlan
		for _, result := range model.Search(query) {
			if !hasPathPrefix(path, result.Entry.Path) {
				continue
			}
			plan := hostedGroupReadPlan(view, token, op, result.Entry.Path)
			switch plan.decision {
			case apitokens.DecisionAllow:
				return hostedReadPlan{decision: apitokens.DecisionAllow}, nil
			case apitokens.DecisionPrompt:
				if prompt.resource.Kind == "" {
					prompt = plan
				}
			}
		}
		if prompt.resource.Kind != "" {
			return prompt, nil
		}
		return hostedReadPlan{decision: apitokens.DecisionAllow}, nil
	}, func(view HostedSnapshot, token apitokens.Token, plan hostedReadPlan) (*keepassgov1.ListEntriesResponse, error) {
		model := visibleModel(view.State().Model.Clone())
		path := expandClientPath(model, req.GetPath())
		if !search {
			return &keepassgov1.ListEntriesResponse{Entries: projectHostedEntries(model, model.EntriesInPath(path))}, nil
		}
		var entries []vault.Entry
		for _, result := range model.Search(query) {
			entry := result.Entry
			if !hasPathPrefix(path, entry.Path) {
				continue
			}
			decision := hostedGroupReadPlan(view, token, op, entry.Path).decision
			if decision == apitokens.DecisionAllow ||
				(plan.decision == apitokens.DecisionPrompt && decision == apitokens.DecisionPrompt && hasPathPrefix(plan.resource.Path, entry.Path)) {
				entries = append(entries, entry)
			}
		}
		return &keepassgov1.ListEntriesResponse{Entries: projectHostedEntries(model, entries)}, nil
	})
}

// ListGroups lists the visible children of an authorized group.
func (s *HostedServer) ListGroups(ctx context.Context, req *keepassgov1.ListGroupsRequest) (*keepassgov1.ListGroupsResponse, error) {
	const op = apitokens.OperationListGroups
	return hostedRead(ctx, s, op, func(view HostedSnapshot, token apitokens.Token) (hostedReadPlan, error) {
		path := expandClientPath(visibleModel(view.State().Model.Clone()), req.GetPath())
		return hostedGroupReadPlan(view, token, op, path), nil
	}, func(view HostedSnapshot, _ apitokens.Token, plan hostedReadPlan) (*keepassgov1.ListGroupsResponse, error) {
		model := visibleModel(view.State().Model.Clone())
		return &keepassgov1.ListGroupsResponse{Names: model.ChildGroups(plan.resource.Path)}, nil
	})
}

// ListEntryHistory returns the history of an authorized entry.
func (s *HostedServer) ListEntryHistory(ctx context.Context, req *keepassgov1.ListEntryHistoryRequest) (*keepassgov1.ListEntryHistoryResponse, error) {
	return hostedEntryRead(ctx, s, req.GetId(), func(model vault.Model, entry vault.Entry) (*keepassgov1.ListEntryHistoryResponse, error) {
		return &keepassgov1.ListEntryHistoryResponse{Entries: projectHostedEntries(model, entry.History)}, nil
	})
}

// ListTemplates returns the authorized template collection.
func (s *HostedServer) ListTemplates(ctx context.Context, _ *keepassgov1.ListTemplatesRequest) (*keepassgov1.ListTemplatesResponse, error) {
	const op = apitokens.OperationListTemplates
	return hostedRead(ctx, s, op, func(view HostedSnapshot, token apitokens.Token) (hostedReadPlan, error) {
		return hostedGroupReadPlan(view, token, op, templatePolicyPath), nil
	}, func(view HostedSnapshot, _ apitokens.Token, _ hostedReadPlan) (*keepassgov1.ListTemplatesResponse, error) {
		model := visibleModel(view.State().Model.Clone())
		return &keepassgov1.ListTemplatesResponse{Templates: projectHostedEntries(model, model.Templates)}, nil
	})
}

// ListAttachments returns sorted attachment names for an authorized entry.
func (s *HostedServer) ListAttachments(ctx context.Context, req *keepassgov1.ListAttachmentsRequest) (*keepassgov1.ListAttachmentsResponse, error) {
	return hostedEntryRead(ctx, s, req.GetEntryId(), func(_ vault.Model, entry vault.Entry) (*keepassgov1.ListAttachmentsResponse, error) {
		names := make([]string, 0, len(entry.Attachments))
		for name := range entry.Attachments {
			names = append(names, name)
		}
		slices.Sort(names)
		return &keepassgov1.ListAttachmentsResponse{Names: names}, nil
	})
}

// DownloadAttachment returns detached bytes for an authorized entry.
func (s *HostedServer) DownloadAttachment(ctx context.Context, req *keepassgov1.DownloadAttachmentRequest) (*keepassgov1.DownloadAttachmentResponse, error) {
	return hostedEntryRead(ctx, s, req.GetEntryId(), func(_ vault.Model, entry vault.Entry) (*keepassgov1.DownloadAttachmentResponse, error) {
		content, ok := entry.Attachments[req.GetName()]
		if !ok {
			return nil, status.Error(codes.NotFound, "attachment not found")
		}
		return &keepassgov1.DownloadAttachmentResponse{Content: slices.Clone(content)}, nil
	})
}

func hostedEntryRead[T any](ctx context.Context, s *HostedServer, id string, project func(vault.Model, vault.Entry) (*T, error)) (*T, error) {
	const op = apitokens.OperationReadEntry
	return hostedRead(ctx, s, op, func(view HostedSnapshot, token apitokens.Token) (hostedReadPlan, error) {
		entry, err := findHostedReadEntry(visibleModel(view.State().Model.Clone()), id)
		if err != nil {
			return hostedReadPlan{}, err
		}
		resource := apitokens.Resource{Kind: apitokens.ResourceEntry, EntryID: entry.ID, Path: entry.Path, DisplayName: strings.TrimSpace(entry.Title)}
		return hostedReadPlan{resource: resource, decision: view.Evaluate(token, op, resource)}, nil
	}, func(view HostedSnapshot, _ apitokens.Token, _ hostedReadPlan) (*T, error) {
		model := visibleModel(view.State().Model.Clone())
		entry, err := findHostedReadEntry(model, id)
		if err != nil {
			return nil, err
		}
		return project(model, entry)
	})
}

func findHostedReadEntry(model vault.Model, id string) (vault.Entry, error) {
	var found vault.Entry
	for _, entry := range model.Entries {
		if id == "" || entry.ID != id {
			continue
		}
		if found.ID != "" {
			return vault.Entry{}, status.Error(codes.FailedPrecondition, "entry identity is ambiguous")
		}
		found = entry
	}
	if found.ID == "" {
		return vault.Entry{}, status.Error(codes.NotFound, vault.ErrEntryNotFound.Error())
	}
	return found, nil
}

func hostedGroupReadPlan(view HostedSnapshot, token apitokens.Token, op apitokens.Operation, path []string) hostedReadPlan {
	resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: path}
	return hostedReadPlan{resource: resource, decision: view.Evaluate(token, op, resource)}
}

func projectHostedEntries(model vault.Model, entries []vault.Entry) []*keepassgov1.Entry {
	out := make([]*keepassgov1.Entry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entryToProtoWithModel(model, entry))
	}
	return out
}

func hostedRead[T any](
	ctx context.Context,
	s *HostedServer,
	op apitokens.Operation,
	prepare func(HostedSnapshot, apitokens.Token) (hostedReadPlan, error),
	project func(HostedSnapshot, apitokens.Token, hostedReadPlan) (*T, error),
) (*T, error) {
	request, token, plan, err := s.prepareHostedRead(ctx, prepare)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeHosted(ctx, &request, token, op, plan.resource, apiapproval.Details{}, plan.decision); err != nil {
		return nil, err
	}
	if err := s.checkHostedRequest(ctx, request, token); err != nil {
		return nil, err
	}
	view := request.adapter.Snapshot()
	if state := view.State(); state.Version != request.version || state.Locked {
		return nil, hostedRPCError(vaultowner.ErrStale)
	}
	response, projectionErr := project(view, token, plan)
	if err := s.checkHostedRequest(ctx, request, token); err != nil {
		return nil, err
	}
	if projectionErr != nil {
		return nil, projectionErr
	}
	return response, nil
}

// prepareHostedRead drops the snapshot before a prompt can block.
func (s *HostedServer) prepareHostedRead(ctx context.Context, prepare func(HostedSnapshot, apitokens.Token) (hostedReadPlan, error)) (HostedRequest, apitokens.Token, hostedReadPlan, error) {
	view, request, token, err := s.begin(ctx)
	if err != nil {
		return HostedRequest{}, apitokens.Token{}, hostedReadPlan{}, err
	}
	if err := s.checkHostedRequest(ctx, request, token); err != nil {
		return HostedRequest{}, apitokens.Token{}, hostedReadPlan{}, err
	}
	if view.State().Locked {
		return HostedRequest{}, apitokens.Token{}, hostedReadPlan{}, hostedRPCError(vaultowner.ErrLocked)
	}
	plan, err := prepare(view, token)
	if checkErr := s.checkHostedRequest(ctx, request, token); checkErr != nil {
		return HostedRequest{}, apitokens.Token{}, hostedReadPlan{}, checkErr
	}
	return request, token, plan, err
}
