package appui

import (
	"errors"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/apiaudit"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestUIAPITokenIssuePersistsInitialDisabledState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		disabled bool
		authErr  error
	}{
		{name: "unchecked"},
		{name: "checked", disabled: true, authErr: apitokens.ErrDisabledToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := &apiTokenIssueSession{}
			u := newUIWithState("phone", sess, statePaths{})
			u.state.AuditLog = apiaudit.New(10)
			u.showAPITokensSection()
			u.apiTokenName.SetText(" Bellagio Console ")
			u.apiTokenClientName.SetText(" Rusty's Crew ")
			u.apiTokenDisabled.Value = tc.disabled

			if err := u.issueAPITokenAction(); err != nil {
				t.Fatalf("issueAPITokenAction(Disabled=%t) error = %v", tc.disabled, err)
			}
			if got := len(sess.replacements); got != 1 {
				t.Errorf("vault replacements after issuance = %d, want 1", got)
			}
			if got := len(sess.saves); got != 1 {
				t.Fatalf("vault saves after issuance = %d, want 1", got)
			}
			tokens, err := apitokens.Entries(sess.saves[0])
			if err != nil || len(tokens) != 1 {
				t.Fatalf("read first save: got %d tokens, decode error present = %t; want 1 token without error", len(tokens), err != nil)
			}
			token := tokens[0]
			if token.Disabled != tc.disabled || u.apiTokenDisabled.Value != tc.disabled {
				t.Errorf("issueAPITokenAction(Disabled=%t): first save Disabled=%t, editor Disabled=%t; want both %t", tc.disabled, token.Disabled, u.apiTokenDisabled.Value, tc.disabled)
			}
			if token.ID != u.state.SelectedEntryID || token.Name != "Bellagio Console" || token.ClientName != "Rusty's Crew" {
				t.Error("issued Bellagio token was not selected or did not retain its trimmed identity")
			}
			if token.RevokedAt != nil || len(token.Policies) != 0 {
				t.Error("new Bellagio token must not be revoked or have any policy rules")
			}
			if u.apiTokenSecret == "" {
				t.Fatal("issueAPITokenAction() did not present a one-time secret")
			}
			_, err = apitokens.Authenticate(tokens, u.apiTokenSecret, token.CreatedAt)
			if !errors.Is(err, tc.authErr) {
				t.Errorf("issued token authentication: error present = %t, disabled error = %t; want error %v", err != nil, errors.Is(err, apitokens.ErrDisabledToken), tc.authErr)
			}
			resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Bellagio Vault"}}
			if got := apitokens.Evaluate(token, apitokens.OperationListEntries, resource); got != apitokens.DecisionPrompt {
				t.Errorf("Evaluate(new token, list entries, Bellagio Vault) = %v, want approval required", got)
			}
			if events := u.state.AuditLog.Events(); len(events) != 1 || events[0].Type != apiaudit.EventTokenIssued {
				t.Error("issuance must record exactly one token-issued audit event")
			}
		})
	}
}

func TestUIAPITokenRevokeClearsPresentedSecret(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{}, statePaths{})
	u.showAPITokensSection()
	u.apiTokenName.SetText("Bellagio Console")
	if err := u.issueAPITokenAction(); err != nil {
		t.Fatalf("issueAPITokenAction() error = %v", err)
	}
	id, secret := u.state.SelectedEntryID, u.apiTokenSecret
	if id == "" || secret == "" {
		t.Fatal("issuance did not select a token and present its secret")
	}

	if err := u.revokeAPITokenAction(); err != nil {
		t.Fatalf("revokeAPITokenAction() error = %v", err)
	}
	if u.apiTokenSecret != "" {
		t.Error("revokeAPITokenAction() left a one-time secret visible")
	}
	token, ok := u.selectedAPIToken()
	if !ok || token.ID != id || !token.Disabled || token.RevokedAt == nil {
		t.Fatal("revokeAPITokenAction() did not leave the selected token disabled and revoked")
	}
	_, err := apitokens.Authenticate([]apitokens.Token{token}, secret, token.CreatedAt)
	if !errors.Is(err, apitokens.ErrDisabledToken) {
		t.Error("Authenticate(revoked Bellagio token) did not reject it as disabled")
	}
}

func TestUIAPITokenIssueLayoutRequiresSelectionForPolicy(t *testing.T) {
	const guidance = "Issue or select an API token before adding policy rules."
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			u := newUIWithState(tc.mode, &uiSession{model: vault.Model{
				Groups: [][]string{{"Bellagio Vault"}},
			}}, statePaths{})
			u.invalidate = func() {}
			u.showAPITokensSection()

			var router input.Router
			gtx := entrySwitchContext(u, tc.size)
			gtx.Source = router.Source()
			frame := func() []input.SemanticNode {
				gtx.Reset()
				viewport := clip.Rect{Max: tc.size}.Push(gtx.Ops)
				semantic.DescriptionOp("Bellagio token workflow").Add(gtx.Ops)
				u.layout(gtx)
				viewport.Pop()
				router.Frame(gtx.Ops)
				return router.AppendSemantics(nil)
			}
			hasLabel := func(nodes []input.SemanticNode, label string) bool {
				for _, node := range nodes {
					if node.Desc.Label == label {
						return true
					}
				}
				return false
			}
			controlCenter := func(nodes []input.SemanticNode, class semantic.ClassOp, label string) f32.Point {
				t.Helper()
				for _, node := range nodes {
					if node.Desc.Class != class || node.Desc.Disabled {
						continue
					}
					for _, child := range node.Children {
						if child.Desc.Label != label {
							continue
						}
						center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
						pos := f32.Pt(float32(center.X), float32(center.Y))
						if hit, ok := router.SemanticAt(pos); ok && (hit == node.ID || hit == child.ID) {
							return pos
						}
					}
				}
				t.Fatalf("token issuance layout: %q is not reachable", label)
				return f32.Point{}
			}
			tap := func(pos f32.Point) {
				router.Queue(
					pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
					pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
				)
			}

			frame()
			// Scroll past the management summary to the issuance form.
			u.detailList.ScrollTo(2)
			u.detailList.Position.Offset = 150
			nodes := frame()
			if hasLabel(nodes, "Add Rule") || hasLabel(nodes, "Policy Composer") {
				t.Error("issuance layout showed the policy composer without a selected token")
			}
			if !hasLabel(nodes, guidance) {
				t.Error("issuance layout did not say to issue or select a token before adding rules")
			}
			issue := controlCenter(nodes, semantic.Button, "Issue API Token")
			disabled := controlCenter(nodes, semantic.CheckBox, "Disabled")
			if tc.name == "phone" && issue.Y <= disabled.Y {
				t.Errorf("scrolled phone form: issue action center %v, Disabled center %v; want action below Disabled", issue, disabled)
			}
			u.apiTokenName.SetText("Bellagio Console")
			// A fast tap on each control can reach the UI in the same frame.
			tap(disabled)
			tap(issue)
			frame()
			if token, ok := u.selectedAPIToken(); !ok || !token.Disabled {
				t.Fatal("tapping Disabled then Issue API Token did not select a new disabled token")
			}
			u.detailList.ScrollTo(8)
			u.detailList.Position.Offset = 300
			nodes = frame()
			if !hasLabel(nodes, "Add Rule") {
				t.Error("policy composer did not appear after issuing and selecting the token")
			}
		})
	}
}

type apiTokenIssueSession struct {
	uiSession
	replacements []vault.Model
	saves        []vault.Model
}

func (s *apiTokenIssueSession) Replace(model vault.Model) {
	s.replacements = append(s.replacements, model)
	s.uiSession.Replace(model)
}

func (s *apiTokenIssueSession) Save() error {
	s.saves = append(s.saves, s.model)
	return nil
}
