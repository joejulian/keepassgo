package api

import (
	"context"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
)

// DeleteEntry moves an authorized active entry to the recycle bin.
func (s *HostedServer) DeleteEntry(ctx context.Context, req *keepassgov1.DeleteEntryRequest) (*keepassgov1.DeleteEntryResponse, error) {
	id := req.GetId()
	_, err := s.changeHostedEntry(ctx, func(view HostedSnapshot, token apitokens.Token, model vault.Model) (hostedEntryPlan, error) {
		entry, err := requireHostedEntryTarget(model, id, false /* recycled */)
		if err != nil {
			return hostedEntryPlan{}, err
		}
		return hostedEntryPlan{
			checks: []hostedEntryCheck{planHostedEntryCheck(view, token, hostedEntryResource(entry), apiapproval.Details{})},
			edit:   func(model *vault.Model) error { return model.DeleteEntry(id) },
		}, nil
	})
	if err != nil {
		return nil, err
	}
	return &keepassgov1.DeleteEntryResponse{}, nil
}
