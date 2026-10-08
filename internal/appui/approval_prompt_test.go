package appui

import (
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
)

func TestApprovalPromptExplainsPasswordRetrieval(t *testing.T) {
	t.Parallel()

	request := apiapproval.Request{
		TokenName:  "Heist Planner",
		ClientName: "Basher's CLI",
		Operation:  apitokens.OperationCopyPassword,
		Resource: apitokens.Resource{
			Kind:        apitokens.ResourceEntry,
			EntryID:     "bellagio-access",
			DisplayName: "Bellagio Access",
			Path:        []string{"Root", "Las Vegas"},
		},
		Details: apiapproval.Details{
			Action:     apiapproval.ActionRetrieveCredential,
			TargetName: "Bellagio Access",
			TargetPath: []string{"Root", "Las Vegas"},
		},
	}

	got := approvalPrompt(request)
	if got.Title != "Allow password access?" {
		t.Errorf("approvalPrompt().Title = %q, want %q", got.Title, "Allow password access?")
	}
	if got.Action != "Read saved password" {
		t.Errorf("approvalPrompt().Action = %q, want %q", got.Action, "Read saved password")
	}
	if got.TargetName != "Bellagio Access" {
		t.Errorf("approvalPrompt().TargetName = %q, want %q", got.TargetName, "Bellagio Access")
	}
	if got.TargetPath != "Root / Las Vegas" {
		t.Errorf("approvalPrompt().TargetPath = %q, want %q", got.TargetPath, "Root / Las Vegas")
	}
	if got.Impact != "The saved password will be sent to the requesting client." {
		t.Errorf("approvalPrompt().Impact = %q, want explicit disclosure warning", got.Impact)
	}
}

func TestApprovalPromptExplainsEntryUpdate(t *testing.T) {
	t.Parallel()

	request := apiapproval.Request{
		TokenName:  "Heist Planner",
		ClientName: "Basher's CLI",
		Operation:  apitokens.OperationMutateEntry,
		Resource: apitokens.Resource{
			Kind:        apitokens.ResourceEntry,
			EntryID:     "bellagio-access",
			DisplayName: "Bellagio Access",
			Path:        []string{"Root", "Las Vegas"},
		},
		Details: apiapproval.Details{
			Action:        apiapproval.ActionUpdateEntry,
			TargetName:    "Bellagio Access",
			TargetPath:    []string{"Root", "Las Vegas"},
			ChangedFields: []string{"Password", "Title"},
		},
	}

	got := approvalPrompt(request)
	if got.Title != "Allow entry update?" {
		t.Errorf("approvalPrompt().Title = %q, want %q", got.Title, "Allow entry update?")
	}
	if got.Action != "Update existing entry" {
		t.Errorf("approvalPrompt().Action = %q, want %q", got.Action, "Update existing entry")
	}
	if !slices.Equal(got.ChangedFields, []string{"Password", "Title"}) {
		t.Errorf("approvalPrompt().ChangedFields = %v, want [Password Title]", got.ChangedFields)
	}
	if got.Impact != "The listed fields will be replaced in the vault." {
		t.Errorf("approvalPrompt().Impact = %q, want explicit mutation warning", got.Impact)
	}
}
