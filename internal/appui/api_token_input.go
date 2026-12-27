package appui

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/clipboard"
)

type apiTokenIdentity struct {
	basis              apiTokenIdentityBasis
	loadedName         string
	loadedClientName   string
	loadedExpiry       string
	apiTokenName       widget.Editor
	apiTokenClientName widget.Editor
	apiTokenExpiresAt  widget.Editor
	apiTokenDisabled   widget.Bool
}

func (i *apiTokenIdentity) captureLoadedText() {
	i.loadedName = i.apiTokenName.Text()
	i.loadedClientName = i.apiTokenClientName.Text()
	i.loadedExpiry = i.apiTokenExpiresAt.Text()
}

// apiTokenIdentityBasis snapshots the selected token fields that Save Token can
// overwrite. Policy-only changes don't invalidate an identity draft.
type apiTokenIdentityBasis struct {
	id, name, clientName, expiry string
	disabled                     bool
}

func tokenIdentityBasis(token apitokens.Token) apiTokenIdentityBasis {
	basis := apiTokenIdentityBasis{
		id: token.ID, name: token.Name, clientName: token.ClientName, disabled: token.Disabled,
	}
	if token.ExpiresAt != nil {
		basis.expiry = token.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return basis
}

func newAPITokenIdentity() *apiTokenIdentity {
	return &apiTokenIdentity{
		apiTokenName:       widget.Editor{SingleLine: true},
		apiTokenClientName: widget.Editor{SingleLine: true},
		apiTokenExpiresAt:  widget.Editor{SingleLine: true},
	}
}

type apiPolicyComposer struct {
	apiPolicyOperation   widget.Editor
	apiPolicyPath        widget.Editor
	apiPolicyEntryID     widget.Editor
	apiPolicyAllow       widget.Bool
	apiPolicyGroupScopeW widget.Bool
}

func newAPIPolicyComposer() *apiPolicyComposer {
	return &apiPolicyComposer{
		apiPolicyOperation:   widget.Editor{SingleLine: true},
		apiPolicyPath:        widget.Editor{SingleLine: true},
		apiPolicyEntryID:     widget.Editor{SingleLine: true},
		apiPolicyAllow:       widget.Bool{Value: true},
		apiPolicyGroupScopeW: widget.Bool{Value: true},
	}
}

// apiTokenButtons owns the Gio tags for one token view. A new view gets fresh
// tags, so even a press released after the view changed cannot follow a button
// to a different token or a rule that moved into the same slot.
type apiTokenButtons struct {
	token     apitokens.Token
	editIndex int
	retired   bool
	rows      map[string]*widget.Clickable

	issueAPIToken             widget.Clickable
	saveAPIToken              widget.Clickable
	rotateAPIToken            widget.Clickable
	disableAPIToken           widget.Clickable
	revokeAPIToken            widget.Clickable
	deleteAPIToken            widget.Clickable
	copyAPITokenSecret        widget.Clickable
	addAPIPolicyRule          widget.Clickable
	saveAPIPolicyRule         widget.Clickable
	cancelAPIPolicyEdit       widget.Clickable
	useCurrentGroupForPolicy  widget.Clickable
	useSelectedEntryForPolicy widget.Clickable
	clearAPIPolicyTarget      widget.Clickable
	apiPolicyEdits            []widget.Clickable
	apiPolicyRemoves          []widget.Clickable
}

func (b *apiTokenButtons) matches(token apitokens.Token, editIndex int) bool {
	return b != nil && !b.retired && b.editIndex == editIndex && reflect.DeepEqual(b.token, token)
}

func (u *ui) prepareAPITokenButtons() {
	locked := u.isVaultLocked()
	u.observeAPITokenVaultTransition(locked)
	if u.state.Section != appstate.SectionAPITokens || locked {
		u.apiTokenButtons = nil
		return
	}
	token, _ := u.selectedAPIToken()
	u.clearStaleAPITokenSecret(token)
	if basis := tokenIdentityBasis(token); u.apiTokenIdentity.basis != basis {
		u.loadAPITokenIdentity(basis)
	}
	old := u.apiTokenButtons
	if old.matches(token, u.selectedAPIPolicyIndex) {
		return
	}
	// The model can change even when autosave fails, and permanent approvals
	// can change the policy outside this editor. Don't carry an index across
	// a different list of rules.
	if old != nil && u.selectedAPIPolicyIndex >= 0 &&
		(old.token.ID != token.ID || !reflect.DeepEqual(old.token.Policies, token.Policies)) {
		u.resetAPIPolicyComposer()
	}
	u.apiTokenButtons = &apiTokenButtons{
		token: token, editIndex: u.selectedAPIPolicyIndex,
		rows:             make(map[string]*widget.Clickable),
		apiPolicyEdits:   make([]widget.Clickable, len(token.Policies)),
		apiPolicyRemoves: make([]widget.Clickable, len(token.Policies)),
	}
}

func (b *apiTokenButtons) rowClick(id string) *widget.Clickable {
	if b.rows[id] == nil {
		b.rows[id] = new(widget.Clickable)
	}
	return b.rows[id]
}

func (u *ui) handleAPITokenClicks(gtx layout.Context) {
	locked := u.isVaultLocked()
	u.observeAPITokenVaultTransition(locked)
	b := u.apiTokenButtons
	if b == nil || u.state.Section != appstate.SectionAPITokens || locked {
		return
	}
	tokens, err := u.state.APITokens()
	if err != nil || !b.matches(apiTokenByID(tokens, u.state.SelectedEntryID), u.selectedAPIPolicyIndex) {
		return
	}
	// Navigation takes precedence over actions from the old detail panel.
	for _, token := range tokens {
		if click := b.rows[token.ID]; click != nil && click.Clicked(gtx) {
			u.state.SelectedEntryID = token.ID
			u.clearAPITokenSecret()
			u.resetAPIPolicyComposer()
			u.loadSelectedAPITokenIntoEditor()
			return
		}
	}
	u.updateAPITokenInputs(gtx)
	if action, ok := u.queuedAPITokenAction(gtx, b); ok {
		u.observeAPITokenVaultTransition(u.isVaultLocked())
		if u.apiTokenButtons != b {
			return
		}
		// Only one command may consume this view. The next command must come
		// from the resulting render, including after errors or cancellation.
		b.retired = true
		u.runAction(action.label, action.run)
	}
}

type apiTokenAction struct {
	click *widget.Clickable
	label string
	run   func() error
}

func (u *ui) queuedAPITokenAction(gtx layout.Context, b *apiTokenButtons) (apiTokenAction, bool) {
	actions := []apiTokenAction{
		{&b.issueAPIToken, "issue API token", u.issueAPITokenAction},
		{&b.saveAPIToken, "save API token", u.saveAPITokenAction},
		{&b.rotateAPIToken, "rotate API token", u.rotateAPITokenAction},
		{&b.disableAPIToken, "disable API token", u.disableAPITokenAction},
		{&b.revokeAPIToken, "revoke API token", u.revokeAPITokenAction},
		{&b.deleteAPIToken, "delete API token", u.deleteAPITokenAction},
		{&b.copyAPITokenSecret, "copy API token secret", u.copyAPITokenSecret},
		{&b.addAPIPolicyRule, "add API policy rule", u.addAPIPolicyRuleAction},
		{&b.saveAPIPolicyRule, "save API policy rule", u.saveAPIPolicyRuleAction},
		{&b.cancelAPIPolicyEdit, "cancel API policy edit", u.cancelAPIPolicyEditAction},
		{&b.useCurrentGroupForPolicy, "use current group for API policy", u.useCurrentGroupForPolicyAction},
		{&b.useSelectedEntryForPolicy, "use selected entry for API policy", u.useSelectedEntryForPolicyAction},
		{&b.clearAPIPolicyTarget, "clear API policy target", u.clearAPIPolicyTargetAction},
	}
	for _, action := range actions {
		if action.click.Clicked(gtx) {
			return action, true
		}
	}
	for i := range b.apiPolicyEdits {
		if b.apiPolicyEdits[i].Clicked(gtx) {
			return apiTokenAction{label: "edit API policy rule", run: func() error { return u.editAPIPolicyRuleAction(i) }}, true
		}
	}
	for i := range b.apiPolicyRemoves {
		if b.apiPolicyRemoves[i].Clicked(gtx) {
			return apiTokenAction{label: "remove API policy rule", run: func() error { return u.removeAPIPolicyRuleAction(i) }}, true
		}
	}
	return apiTokenAction{}, false
}

func (u *ui) updateAPITokenInputs(gtx layout.Context) {
	// A form input and its submit click can both arrive in the same frame.
	u.apiTokenDisabled.Update(gtx)
	u.apiPolicyAllow.Update(gtx)
	u.apiPolicyGroupScopeW.Update(gtx)
	for _, editor := range []*widget.Editor{
		&u.apiTokenName, &u.apiTokenClientName, &u.apiTokenExpiresAt,
		&u.apiPolicyOperation, &u.apiPolicyPath, &u.apiPolicyEntryID,
	} {
		for {
			if _, ok := editor.Update(gtx); !ok {
				break
			}
		}
	}
}

func (u *ui) copyAPITokenSecretAction() error {
	if !u.vaultTransitionGate.TryLock() {
		u.retireAPITokenView()
		return fmt.Errorf("no API token secret to copy")
	}
	defer u.vaultTransitionGate.Unlock()
	return u.copyAPITokenSecret()
}

func (u *ui) copyAPITokenSecret() error {
	secret := u.selectedAPITokenSecret()
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("no API token secret to copy")
	}
	if u.clipboardWriter != nil {
		return u.clipboardWriter.WriteText(secret)
	}
	return clipboard.WriteText(secret)
}
