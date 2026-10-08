package appui

import (
	"slices"
	"strings"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	apiui "git.julianfamily.org/keepassgo/internal/appui/api"
)

type approvalPromptDetails struct {
	Title         string
	Summary       string
	Action        string
	TargetLabel   string
	TargetName    string
	TargetPath    string
	ChangedFields []string
	Impact        string
}

func approvalPrompt(request apiapproval.Request) approvalPromptDetails {
	action := approvalAction(request)
	requester := formatAutofillRequester(request.ClientName, request.TokenName)
	targetName, targetPath := approvalTarget(request)

	return approvalPromptDetails{
		Title:         approvalTitle(request),
		Summary:       approvalSummary(request, requester),
		Action:        action,
		TargetLabel:   approvalTargetLabel(request),
		TargetName:    targetName,
		TargetPath:    targetPath,
		ChangedFields: slices.Clone(request.Details.ChangedFields),
		Impact:        approvalImpact(request),
	}
}

func approvalTitle(request apiapproval.Request) string {
	switch {
	case request.Details.Action == apiapproval.ActionCreateEntry:
		return "Allow new entry?"
	case request.Details.Action == apiapproval.ActionUpdateEntry:
		return "Allow entry update?"
	case request.Operation == apitokens.OperationCopyPassword:
		return "Allow password access?"
	case request.Operation == apitokens.OperationCopyUsername:
		return "Allow username access?"
	case request.Operation == apitokens.OperationCopyURL:
		return "Allow website access?"
	case request.Operation == apitokens.OperationReadEntry:
		return "Allow entry access?"
	case request.Operation == apitokens.OperationMutateEntry:
		return "Allow entry change?"
	default:
		return "Allow API request?"
	}
}

func approvalSummary(request apiapproval.Request, requester string) string {
	switch {
	case request.Details.Action == apiapproval.ActionCreateEntry:
		return requester + " wants to create a new entry in your vault."
	case request.Details.Action == apiapproval.ActionUpdateEntry:
		return requester + " wants to change an existing entry in your vault."
	case request.Operation == apitokens.OperationCopyPassword:
		return requester + " wants KeePassGO to reveal a saved password."
	case request.Operation == apitokens.OperationCopyUsername:
		return requester + " wants KeePassGO to reveal a saved username."
	case request.Operation == apitokens.OperationCopyURL:
		return requester + " wants KeePassGO to reveal a saved website address."
	case request.Operation == apitokens.OperationReadEntry:
		return requester + " wants to read data from a saved entry."
	default:
		return requester + " requested access to your vault."
	}
}

func approvalAction(request apiapproval.Request) string {
	switch request.Details.Action {
	case apiapproval.ActionCreateEntry:
		return "Create new entry"
	case apiapproval.ActionUpdateEntry:
		return "Update existing entry"
	}

	switch request.Operation {
	case apitokens.OperationListEntries:
		return "View entry list"
	case apitokens.OperationListGroups:
		return "View group list"
	case apitokens.OperationListTemplates:
		return "View template list"
	case apitokens.OperationReadEntry:
		return "Read entry details"
	case apitokens.OperationCopyPassword:
		return "Read saved password"
	case apitokens.OperationCopyUsername:
		return "Read saved username"
	case apitokens.OperationCopyURL:
		return "Read saved website address"
	case apitokens.OperationMutateEntry:
		return "Change entry"
	case apitokens.OperationMutateGroup:
		return "Change group"
	case apitokens.OperationMutateTemplate:
		return "Change template"
	case apitokens.OperationGeneratePassword:
		return "Generate password"
	case apitokens.OperationManageVault:
		return "Manage vault"
	default:
		return "Access vault"
	}
}

func approvalTarget(request apiapproval.Request) (string, string) {
	name := strings.TrimSpace(request.Details.TargetName)
	path := request.Details.TargetPath
	if name == "" {
		name = strings.TrimSpace(request.Resource.DisplayName)
	}
	if len(path) == 0 {
		path = request.Resource.Path
	}
	if name == "" && request.Resource.Kind == apitokens.ResourceEntry {
		name = strings.TrimSpace(request.Resource.EntryID)
	}
	if name == "" && len(path) > 0 {
		name = path[len(path)-1]
	}
	if name == "" {
		name = "Vault root"
	}
	return name, apiui.FormatResourcePath(path)
}

func approvalTargetLabel(request apiapproval.Request) string {
	if request.Details.Action == apiapproval.ActionCreateEntry || request.Details.Action == apiapproval.ActionUpdateEntry {
		return "Entry"
	}
	switch request.Resource.Kind {
	case apitokens.ResourceEntry:
		return "Entry"
	case apitokens.ResourceGroup:
		return "Group"
	default:
		return "Target"
	}
}

func approvalImpact(request apiapproval.Request) string {
	switch {
	case request.Details.Action == apiapproval.ActionCreateEntry:
		return "The listed fields will be stored as a new vault entry."
	case request.Details.Action == apiapproval.ActionUpdateEntry:
		return "The listed fields will be replaced in the vault."
	case request.Operation == apitokens.OperationCopyPassword:
		return "The saved password will be sent to the requesting client."
	case request.Operation == apitokens.OperationCopyUsername:
		return "The saved username will be sent to the requesting client."
	case request.Operation == apitokens.OperationCopyURL:
		return "The saved website address will be sent to the requesting client."
	case request.Operation == apitokens.OperationReadEntry:
		return "Saved entry data will be sent to the requesting client."
	default:
		return "This grants the requesting client the action shown above."
	}
}
