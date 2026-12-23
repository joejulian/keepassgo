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
	"gioui.org/io/key"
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
	if runtime.GOOS != "linux" {
		t.Skip("encrypted-copy publication is Linux only")
	}
	dir := t.TempDir()
	active, destination := filepath.Join(dir, "bellagio.kdbx"), filepath.Join(dir, "mirage.kdbx")
	var manager session.Manager
	masterKey := vault.MasterKey{Password: "ocean-rehearsal"}
	if _, err := manager.CreateLocal(active, masterKey, vault.SecuritySettings{KDF: vault.KDFAES}, false); err != nil {
		t.Fatal(err)
	}
	u := newUIWithState("desktop", &manager, statePaths{})
	// Synchronous test ownership only; production must not bind a raw Manager.
	u.beginEncryptedCopy = func() (finishEncryptedCopy, error) {
		source, err := manager.EncryptedCopySource()
		if err != nil {
			return nil, err
		}
		return func(parent *os.Root, name string) error {
			return manager.SaveEncryptedCopy(source, parent, name)
		}, nil
	}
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
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) || u.copyDialog != nil || u.state.ErrorMessage == "" {
		t.Errorf("failed picker: stat=%v, fallback=%t, error=%q; want no destination, no fallback and a reported error", err, u.copyDialog != nil, u.state.ErrorMessage)
	}
	u.state.ErrorMessage = ""

	u.startSaveEncryptedCopy("linux", func(string) (string, error) {
		return destination, explorer.ErrUserDecline
	})
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) || u.copyDialog != nil || u.state.ErrorMessage != "" {
		t.Errorf("cancel left a destination, opened fallback or reported an error: stat=%v, fallback=%t, error=%q", err, u.copyDialog != nil, u.state.ErrorMessage)
	}

	stale := binding
	stale.LocalVaultPath = destination
	u.recentRemotes = append(u.recentRemotes, stale)
	u.startSaveEncryptedCopy("linux", func(string) (string, error) { return destination, nil })
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("associated destination was published: stat=%v", err)
	}
	u.recentRemotes = u.recentRemotes[:1]

	u.startSaveEncryptedCopy("linux", func(string) (string, error) { return "", errNoCopyPicker })
	if u.copyDialog == nil {
		t.Fatal("no picker did not open the desktop destination form")
	}
	form := u.copyDialog
	form.destination.SetText(destination)
	form.cancel.Click()
	form.confirm.Click()
	if !u.updateEncryptedCopyFrame(layout.Context{}) || u.updateEncryptedCopyFrame(layout.Context{}) {
		t.Error("cancel must block background input until the next frame")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) || u.copyDialog != nil {
		t.Errorf("form cancel left a destination or the form open: stat=%v, fallback=%t", err, u.copyDialog != nil)
	}
	u.startSaveEncryptedCopy("linux", func(string) (string, error) { return "", errNoCopyPicker })
	if u.copyDialog == nil || u.copyDialog == form || u.copyDialog.destination.Text() != "" {
		t.Fatal("reopening did not allocate a fresh empty form")
	}
	if !u.updateEncryptedCopyFrame(layout.Context{}) || u.copyDialog == nil || u.state.ErrorMessage != "" {
		t.Fatal("reopening replayed stale modal input")
	}
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(1280, 800))
	gtx.Source = router.Source()
	u.encryptedCopyDialog(gtx)
	router.Frame(gtx.Ops)
	gtx.Execute(key.FocusCmd{Tag: &u.copyDialog.destination})
	if !gtx.Focused(&u.copyDialog.destination) {
		t.Fatal("could not focus the reopened destination editor")
	}
	router.Queue(key.Event{Name: "Z", Modifiers: key.ModShortcut, State: key.Press})
	gtx.Reset()
	u.encryptedCopyDialog(gtx)
	if got := u.copyDialog.destination.Text(); got != "" {
		t.Errorf("undo in reopened form restored %q, want empty", got)
	}
	if err := manager.Open(active, masterKey); err != nil {
		t.Fatal(err)
	}
	u.copyDialog.destination.SetText(destination)
	u.copyDialog.confirm.Click()
	if !u.updateEncryptedCopyFrame(layout.Context{}) || u.copyDialog != nil {
		t.Fatal("stale manual submission must close the form and block its closing frame")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) ||
		u.state.ErrorMessage != session.ErrStaleEncryptedCopySource.Error() {
		t.Fatalf("reopen during manual form: stat=%v, error=%q; want stale source and no file", err, u.state.ErrorMessage)
	}

	u.startSaveEncryptedCopy("linux", func(string) (string, error) {
		if err := manager.Open(active, masterKey); err != nil {
			t.Fatal(err)
		}
		return destination, nil
	})
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) ||
		u.state.ErrorMessage != session.ErrStaleEncryptedCopySource.Error() {
		t.Fatalf("reopen during picker: stat=%v, error=%q; want stale source and no file", err, u.state.ErrorMessage)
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
	if u.canSaveEncryptedCopy("android") || u.canSaveEncryptedCopy("windows") {
		t.Error("Android or Windows offers the Linux-only copy action")
	}
}

func TestSaveEncryptedCopyMenuActionIsReachable(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("desktop action is Linux only")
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
		if node.Desc.Label == "Save Encrypted Copy" {
			t.Fatal("production UI exposes the copy action without an owner adapter")
		}
	}
	u.beginEncryptedCopy = func() (finishEncryptedCopy, error) {
		t.Fatal("copy adapter called with an unsaved draft")
		return nil, nil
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
			if u.mainMenuOpen || u.copyDialog != nil || u.state.ErrorMessage == "" {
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

func TestEncryptedCopyDenialStopsBeforePicker(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{model: vault.Model{
		Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}},
	}}, statePaths{})
	denied := errors.New("Mirage copy denied")
	u.beginEncryptedCopy = func() (finishEncryptedCopy, error) { return nil, denied }
	u.startSaveEncryptedCopy("linux", func(string) (string, error) {
		t.Fatal("denied copy reached the picker")
		return "", nil
	})
	if u.copyDialog != nil || u.state.ErrorMessage != denied.Error() {
		t.Errorf("denied copy: dialog=%t error=%q; want no dialog and a denial", u.copyDialog != nil, u.state.ErrorMessage)
	}
}

func TestEncryptedCopyValidatesResolvedParent(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux destination semantics")
	}
	u := newUIWithState("desktop", &uiSession{model: vault.Model{
		Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}},
	}}, statePaths{})
	dir := t.TempDir()
	actual := filepath.Join(dir, "bellagio")
	child := filepath.Join(actual, "count-room")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "mirage")
	if err := os.Symlink(child, alias); err != nil {
		t.Fatal(err)
	}
	path := alias + "/../rehearsal.kdbx"
	destination := filepath.Join(actual, "rehearsal.kdbx")
	u.recentRemotes = []recentRemoteRecord{{LocalVaultPath: destination}}
	finish := func(parent *os.Root, name string) error {
		t.Fatal("associated target reached publication")
		return nil
	}
	if err := u.saveEncryptedCopyTo(path, finish); err == nil {
		t.Fatal("symlink/.. bypassed the destination association")
	}
	u.recentRemotes = nil
	if err := u.saveEncryptedCopyTo(path, func(parent *os.Root, name string) error {
		// Retarget the alias after validation; publication must use the open directory.
		if err := os.Remove(alias); err != nil {
			return err
		}
		if err := os.Symlink(actual, alias); err != nil {
			return err
		}
		return parent.WriteFile(name, []byte("rehearsal"), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(destination); err != nil {
		t.Errorf("validated directory did not receive copy: %v", err)
	}
	if _, err := os.Stat(filepath.Clean(path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lexically cleaned directory received copy: %v", err)
	}
}
