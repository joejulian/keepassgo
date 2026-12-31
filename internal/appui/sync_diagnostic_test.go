package appui

import (
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"strings"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/semantic"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestGroupSyncErrorOffersResolutionForSavedTarget(t *testing.T) {
	for _, mode := range []string{"desktop", "phone", "tablet"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			manager := new(session.Manager)
			path := filepath.Join(dir, "bellagio.kdbx")
			if err := manager.Create(vault.Model{}, vault.MasterKey{Password: "rehearsal"}); err != nil {
				t.Fatalf("Create(Bellagio) = %v, want success", err)
			}
			if err := manager.SaveAs(path); err != nil {
				t.Fatalf("SaveAs(Bellagio) = %v, want success", err)
			}
			u := newUIWithState(mode, manager, defaultStatePaths(dir))
			u.vaultPath.SetText(path)
			u.selectedVaultRemoteProfileID = "bellagio"
			u.selectedVaultRemoteCredentialEntryID = "rusty"
			internalError := fmt.Errorf("private Bellagio group path: %w", vault.ErrGroupIdentityConflict)
			u.showRemoteSyncOnOpenError(internalError)
			if got := u.bannerSurface(); got.Kind != bannerError || !strings.Contains(got.Message, "No changes from this sync were written") || strings.Contains(got.Message, "Bellagio") {
				t.Errorf("bannerSurface() on open = %+v, want persistent plain-language conflict without private input", got)
			}
			if got := u.canDiagnoseSync(); got {
				t.Error("canDiagnoseSync() with an inferred target = true, want false")
			}
			u.recentRemotes = []recentRemoteRecord{{LocalVaultPath: path, RemoteProfileID: "bellagio", CredentialEntryID: "rusty"}}
			if got := u.bannerSurface().Detail; !strings.Contains(got, "Check Sync") || !strings.Contains(got, resolveSyncConflictLabel) {
				t.Errorf("folder conflict detail = %q, want button and Sync menu instructions", got)
			}
			if got, _ := u.bannerActionLabels(u.bannerSurface()); got != resolveSyncConflictLabel {
				t.Errorf("bannerActionLabels() on open = %q, want %q", got, resolveSyncConflictLabel)
			}
			u.state.ErrorMessage = u.describeActionError("synchronize vault", internalError)
			if got, _ := u.bannerActionLabels(u.bannerSurface()); got != resolveSyncConflictLabel {
				t.Errorf("bannerActionLabels() after Sync = %q, want %q", got, resolveSyncConflictLabel)
			}
			size := image.Pt(320, 640)
			if mode == "desktop" {
				size = image.Pt(1100, 720)
			}
			if !folderConflictActionReachable(u, size) {
				t.Errorf("%s rendered conflict banner: %q has no reachable hit target at %v", mode, resolveSyncConflictLabel, size)
			}
			if err := manager.Lock(); err != nil {
				t.Fatalf("Lock(Bellagio) = %v, want success", err)
			}
			if got := u.canDiagnoseSync(); got {
				t.Error("canDiagnoseSync() while locked = true, want false")
			}
		})
	}
}

func folderConflictActionReachable(u *ui, size image.Point) bool {
	var router input.Router
	gtx := entrySwitchContext(u, size)
	gtx.Source = router.Source()
	viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	semantic.DescriptionOp("Bellagio sync conflict").Add(gtx.Ops)
	u.layout(gtx)
	viewport.Pop()
	router.Frame(gtx.Ops)
	for _, node := range router.AppendSemantics(nil) {
		if node.Desc.Class != semantic.Button {
			continue
		}
		for _, child := range node.Children {
			if child.Desc.Label != resolveSyncConflictLabel {
				continue
			}
			center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
			if !center.In(image.Rectangle{Max: gtx.Constraints.Max}) {
				continue
			}
			hit, ok := router.SemanticAt(f32.Pt(float32(center.X), float32(center.Y)))
			return ok && (hit == node.ID || hit == child.ID)
		}
	}
	return false
}

func TestRemoteSyncOnOpenStillReportsOtherFailures(t *testing.T) {
	u := newUIWithState("desktop", new(session.Manager), defaultStatePaths(t.TempDir()))
	u.showRemoteSyncOnOpenError(errors.New("WebDAV unavailable"))
	if got := u.state.StatusMessage; got != "Remote sync on open failed: WebDAV unavailable" {
		t.Errorf("StatusMessage = %q, want nonfatal WebDAV unavailable notice", got)
	}
}

func TestBackgroundOpenPreservesFolderConflict(t *testing.T) {
	u := newUIWithState("desktop", new(session.Manager), defaultStatePaths(t.TempDir()))
	u.applyBackgroundResult(backgroundActionResult{label: "open vault", apply: func() error {
		u.showRemoteSyncOnOpenError(vault.ErrGroupIdentityConflict)
		return nil
	}})
	if got := u.state.ErrorMessage; got != syncGroupConflictMessage {
		t.Errorf("background Open conflict banner = %q, want %q", got, syncGroupConflictMessage)
	}
}
