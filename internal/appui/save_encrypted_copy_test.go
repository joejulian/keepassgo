package appui

import (
	"errors"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/x/explorer"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestSaveEncryptedCopyDesktopFlow(t *testing.T) {
	dir := t.TempDir()
	active, destination := filepath.Join(dir, "bellagio.kdbx"), filepath.Join(dir, "mirage.kdbx")
	var manager session.Manager
	key := vault.MasterKey{Password: "ocean-rehearsal"}
	if _, err := manager.CreateLocal(active, key, vault.SecuritySettings{KDF: vault.KDFAES}, false); err != nil {
		t.Fatal(err)
	}
	u := newUIWithState("desktop", &manager, statePaths{})
	u.setSelectedVaultPath(active)
	u.state.Dirty = true
	binding := recentRemoteRecord{LocalVaultPath: active, RemoteProfileID: "mirage", CredentialEntryID: "rusty"}
	u.recentRemotes = []recentRemoteRecord{binding}
	u.selectedVaultRemoteProfileID = binding.RemoteProfileID
	u.selectedVaultRemoteCredentialEntryID = binding.CredentialEntryID
	u.selectedVaultRemoteSyncMode = appstate.SyncModeAutomaticOnOpenSave

	u.editingEntry = true
	u.entryTitle.SetText("Rusty's unsaved plan")
	u.startSaveEncryptedCopy("linux", func(string) (string, error) {
		t.Fatal("destination picker opened with an unsaved draft")
		return "", nil
	})
	if u.state.ErrorMessage == "" {
		t.Error("copy with a real draft did not report an error")
	}
	u.editingEntry = false
	u.state.ErrorMessage = ""

	u.startSaveEncryptedCopy("linux", func(string) (string, error) {
		return destination, errors.New("Mirage picker could not start")
	})
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) || u.copyDestinationOpen || u.state.ErrorMessage == "" {
		t.Errorf("failed picker: stat=%v, fallback=%t, error=%q; want no destination, no fallback and a reported error", err, u.copyDestinationOpen, u.state.ErrorMessage)
	}
	u.state.ErrorMessage = ""

	u.startSaveEncryptedCopy("linux", func(string) (string, error) {
		return destination, explorer.ErrUserDecline
	})
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) || u.copyDestinationOpen || u.state.ErrorMessage != "" {
		t.Errorf("cancel left a destination, opened fallback or reported an error: stat=%v, fallback=%t, error=%q", err, u.copyDestinationOpen, u.state.ErrorMessage)
	}

	stale := binding
	stale.LocalVaultPath = destination
	u.recentRemotes = append(u.recentRemotes, stale)
	if err := u.saveEncryptedCopyTo(destination); err == nil {
		t.Error("Save Encrypted Copy accepted a missing path with a remote association")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("associated destination was published: stat=%v", err)
	}
	u.recentRemotes = u.recentRemotes[:1]

	u.startSaveEncryptedCopy("windows", func(string) (string, error) { return "", errNoCopyPicker })
	if !u.copyDestinationOpen {
		t.Fatal("no picker did not open the desktop destination form")
	}
	u.copyDestination.SetText(destination)
	u.cancelEncryptedCopy.Click()
	u.handleEncryptedCopyDialog(layout.Context{})
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) || u.copyDestinationOpen {
		t.Errorf("form cancel left a destination or the form open: stat=%v, fallback=%t", err, u.copyDestinationOpen)
	}

	u.startSaveEncryptedCopy("linux", func(string) (string, error) { return destination, nil })
	if _, err := os.Stat(destination); err != nil {
		t.Fatal(err)
	}
	if u.state.Session != &manager || !u.state.Dirty || u.selectedLocalVaultPath != active ||
		u.vaultPath.Text() != active || !reflect.DeepEqual(u.recentRemotes, []recentRemoteRecord{binding}) ||
		u.selectedVaultRemoteProfileID != binding.RemoteProfileID ||
		u.selectedVaultRemoteCredentialEntryID != binding.CredentialEntryID ||
		u.selectedVaultRemoteSyncMode != appstate.SyncModeAutomaticOnOpenSave {
		t.Error("copy changed the active session, dirty flag, path or remote association")
	}
	if u.canSaveEncryptedCopy("android") {
		t.Error("Android offers the desktop copy action")
	}
}

func TestSaveEncryptedCopyMenuActionIsReachable(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("desktop action is Linux/Windows only")
	}
	// Never launch an external picker, even if the draft check regresses.
	t.Setenv("PATH", t.TempDir())
	u := newUIWithState("desktop", &uiSession{model: vault.Model{
		Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}},
	}}, statePaths{})
	u.mainMenuOpen = true
	u.editingEntry = true
	u.entryTitle.SetText("Danny's uncommitted plan")
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(1280, 800))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
		semantic.DescriptionOp("Bellagio copy workflow").Add(gtx.Ops)
		u.layout(gtx)
		viewport.Pop()
		router.Frame(gtx.Ops)
	}
	frame()
	for _, node := range router.AppendSemantics(nil) {
		if node.Desc.Class != semantic.Button {
			continue
		}
		for _, child := range node.Children {
			if child.Desc.Label != "Save Encrypted Copy" {
				continue
			}
			center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
			pos := f32.Pt(float32(center.X), float32(center.Y))
			if hit, ok := router.SemanticAt(pos); !ok || (hit != node.ID && hit != child.ID) {
				continue
			}
			router.Queue(
				pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
				pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
			)
			frame()
			if u.mainMenuOpen || u.copyDestinationOpen || u.state.ErrorMessage == "" {
				t.Error("clicking Save Encrypted Copy did not reach the draft guard")
			}
			return
		}
	}
	t.Error("Save Encrypted Copy is not reachable in the desktop menu")
}

func TestEncryptedCopyPickerStopsOnCancel(t *testing.T) {
	var calls []string
	_, err := pickEncryptedCopyDestinationWith("linux", func(name string, _ ...string) (string, error) {
		calls = append(calls, name)
		if name == "kdialog" {
			return "", exec.ErrNotFound
		}
		return "", explorer.ErrUserDecline
	})
	if !errors.Is(err, explorer.ErrUserDecline) || !reflect.DeepEqual(calls, []string{"kdialog", "zenity"}) {
		t.Errorf("save picker calls = %v, error = %v; want kdialog then zenity cancellation", calls, err)
	}
}
