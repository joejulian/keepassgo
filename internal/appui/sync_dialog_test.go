package appui

import (
	"context"
	"errors"
	"image"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"gioui.org/x/explorer"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

type localSyncSpy struct {
	summarySession
	pullPath, pullName, pullContent, pushPath string
}

func (s *localSyncSpy) SynchronizeFromLocal(path string) error {
	s.pullPath = path
	return nil
}

func (s *localSyncSpy) SynchronizeFromLocalBytes(name string, content []byte) error {
	s.pullName, s.pullContent = name, string(content)
	return nil
}

func (s *localSyncSpy) SynchronizeToLocal(path string) error {
	s.pushPath = path
	return nil
}

func (s *localSyncSpy) SynchronizeFromRemote(webdav.Client, string) error {
	panic("unexpected WebDAV pull")
}

func (s *localSyncSpy) SynchronizeToRemote(webdav.Client, string) error {
	panic("unexpected WebDAV push")
}

type namedSyncDocument struct {
	io.ReadCloser
	name string
}

func (d namedSyncDocument) Name() string { return d.name }

func TestAdvancedSyncLocalPickerAvailability(t *testing.T) {
	for _, tt := range []struct {
		goos   string
		source syncSourceMode
		dir    syncDirection
		want   syncLocalPickerKind
	}{
		{goos: "android", source: syncSourceLocal, dir: syncDirectionPull, want: syncLocalPickerDocument},
		{goos: "android", source: syncSourceLocal, dir: syncDirectionPush, want: syncLocalPickerNone},
		{goos: "android", source: syncSourceRemote, dir: syncDirectionPull, want: syncLocalPickerNone},
		{goos: "linux", source: syncSourceLocal, dir: syncDirectionPull, want: syncLocalPickerDesktop},
		{goos: "linux", source: syncSourceLocal, dir: syncDirectionPush, want: syncLocalPickerDesktop},
	} {
		u := ui{syncDialogPurpose: syncDialogPurposeAdvanced, syncSourceMode: tt.source, syncDirection: tt.dir}
		if got := u.syncLocalPicker(tt.goos); got != tt.want {
			t.Errorf("syncLocalPicker(%s, %s, %s) = %v, want %v", tt.goos, tt.source, tt.dir, got, tt.want)
		}
	}
}

func TestAdvancedSyncLocalFileField(t *testing.T) {
	for _, tt := range []struct {
		name, goos, selected, wantLabel string
		dir                             syncDirection
		hasPicker, wantButton, wantPath bool
	}{
		{name: "Android Pull", goos: "android", dir: syncDirectionPull, hasPicker: true, selected: "crew.kdbx", wantLabel: "crew.kdbx", wantButton: true},
		{name: "Android Pull without one-shot picker", goos: "android", dir: syncDirectionPull, wantLabel: "The Android document picker is unavailable."},
		{name: "Android Push", goos: "android", dir: syncDirectionPush, hasPicker: true, selected: "crew.kdbx", wantLabel: "LOCAL VAULT PATH", wantPath: true},
		{name: "Linux Pull", goos: "linux", dir: syncDirectionPull, wantLabel: "LOCAL VAULT PATH", wantButton: true, wantPath: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUIWithState("phone", &localSyncSpy{}, statePaths{})
			u.fileExplorer = &explorer.Explorer{} // The shared picker must not enable Android sync Pull.
			if tt.hasPicker {
				u.chooseSyncLocalDocument = func(context.Context) (io.ReadCloser, error) { return nil, context.Canceled }
			}
			u.openAdvancedSyncDialog()
			u.syncSourceMode, u.syncDirection, u.syncLocalImportName = syncSourceLocal, tt.dir, tt.selected
			var router input.Router
			var ops op.Ops
			gtx := layout.Context{
				Ops: &ops, Constraints: layout.Constraints{Max: image.Pt(360, 300)},
				Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Source: router.Source(),
			}
			frame := func() {
				gtx.Reset()
				area := clip.Rect{Max: gtx.Constraints.Max}.Push(&ops)
				semantic.DescriptionOp("Bellagio Advanced Sync").Add(&ops)
				u.syncLocalFileField(gtx, tt.goos)
				area.Pop()
				router.Frame(&ops)
			}
			frame()
			var button, label, selected bool
			for _, node := range router.AppendSemantics(nil) {
				label = label || node.Desc.Label == tt.wantLabel
				selected = selected || (tt.selected != "" && node.Desc.Label == tt.selected)
				if node.Desc.Class == semantic.Button {
					for _, child := range node.Children {
						button = button || child.Desc.Label == "Choose File"
					}
				}
			}
			if !label || button != tt.wantButton || (tt.dir == syncDirectionPush && selected) {
				t.Errorf("syncLocalFileField(%s): label %q present = %t, Choose File present = %t, document displayed = %t; want label present, button = %t, no document displayed on Push", tt.name, tt.wantLabel, label, button, selected, tt.wantButton)
			}
			gtx.Execute(key.FocusCmd{Tag: &u.syncLocalPath})
			frame()
			if got := router.Source().Focused(&u.syncLocalPath); got != tt.wantPath {
				t.Errorf("syncLocalFileField(%s): path accepts keyboard focus = %t, want %t", tt.name, got, tt.wantPath)
			}
		})
	}
}

func TestAndroidAdvancedSyncDocumentPullAndCancel(t *testing.T) {
	spy := &localSyncSpy{}
	u := newUIWithState("phone", spy, statePaths{})
	u.openAdvancedSyncDialog()
	const currentPath = "/Bellagio/current.kdbx"
	const documentName = "crew.kdbx"
	const content = "Danny's backup"
	u.syncLocalPath.SetText(currentPath) // A stale raw path must not be used by Android Pull.
	if err := u.advancedSyncActionForPlatform("android"); err == nil || spy.pullPath != "" {
		t.Fatalf("Android Pull without document: error = %v, path used = %q; want error and no path used", err, spy.pullPath)
	}
	u.fileExplorer = &explorer.Explorer{}
	u.chooseSyncLocalSource("android")
	if u.loadingMessage != "" {
		t.Fatalf("Android Pull with only the shared picker: loading = %q, want no action", u.loadingMessage)
	}
	u.chooseSyncLocalDocument = func(context.Context) (io.ReadCloser, error) {
		return namedSyncDocument{ReadCloser: io.NopCloser(strings.NewReader(content)), name: "/Bellagio/" + documentName}, nil
	}
	u.chooseSyncLocalSource("android")
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	if u.syncLocalImportName != documentName || u.syncLocalPath.Text() != currentPath || spy.pullName != "" {
		t.Fatalf("pick document: selection = %q, path = %q, pull invoked with = %q; want %q, %q, no pull", u.syncLocalImportName, u.syncLocalPath.Text(), spy.pullName, documentName, currentPath)
	}
	u.chooseSyncLocalDocument = func(context.Context) (io.ReadCloser, error) { return nil, context.Canceled }
	u.chooseSyncLocalSource("android")
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	if !u.syncDialogOpen || u.cancelSyncLocalDocument != nil || u.loadingMessage != "" || u.state.StatusMessage != "" || u.state.ErrorMessage != "" || spy.pullName != "" || u.syncLocalPath.Text() != currentPath {
		t.Fatal("cancelling replacement should leave the dialog and path unchanged, with no busy state, banner, or pull")
	}
	if err := u.advancedSyncActionForPlatform("android"); err != nil {
		t.Fatalf("Android Pull after cancel = %v, want success with original document", err)
	}
	if spy.pullName != documentName || spy.pullContent != content || spy.pullPath != "" {
		t.Errorf("Android Pull after cancel routed (%q, %q, %q), want (%q, %q, no path)", spy.pullName, spy.pullContent, spy.pullPath, documentName, content)
	}
	if u.syncDialogOpen || u.syncLocalImportName != "" || u.syncLocalImportContent != nil {
		t.Error("successful Android Pull should close the dialog and release the picked document")
	}
}

func TestAndroidAdvancedSyncDismissClearsPickedDocument(t *testing.T) {
	for _, tt := range []struct {
		name string
		end  func(*ui)
	}{
		{name: "Cancel button", end: func(u *ui) {
			u.closeAdvancedSync.Click()
			u.handleDialogControlClicks(layout.Context{})
		}},
		{name: "Back", end: func(u *ui) { u.handlePhoneBack() }},
		{name: "replace dialog", end: (*ui).openAdvancedSyncDialog},
		{name: "remote setup", end: (*ui).openRemoteSyncSetupDialog},
		{name: "lock vault", end: (*ui).prepareLockedUI},
		{name: "switch vault", end: func(u *ui) { u.switchToLifecycleSelection("local") }},
		{name: "view lost", end: func(u *ui) { u.changeSyncLocalDocumentView(false) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUIWithState("phone", &localSyncSpy{}, statePaths{})
			u.openAdvancedSyncDialog()
			u.syncLocalImportName, u.syncLocalImportContent = "bellagio.kdbx", []byte("Danny's backup")
			tt.end(u)
			if u.syncLocalImportName != "" || u.syncLocalImportContent != nil {
				t.Fatalf("%s: selected document still retained; want it cleared", tt.name)
			}
		})
	}
}

func TestAndroidAdvancedSyncDropsStalePickerResult(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*ui)
	}{
		{name: "Back", change: func(u *ui) { u.handlePhoneBack() }},
		{name: "Back and reopen", change: func(u *ui) { u.handlePhoneBack(); u.openAdvancedSyncDialog() }},
		{name: "direction round trip", change: func(u *ui) {
			u.showSyncPush.Click()
			u.handleSyncChoiceClicks(layout.Context{})
			u.showSyncPull.Click()
			u.handleSyncChoiceClicks(layout.Context{})
		}},
		{name: "source round trip", change: func(u *ui) {
			u.showSyncRemote.Click()
			u.handleSyncChoiceClicks(layout.Context{})
			u.showSyncLocal.Click()
			u.handleSyncChoiceClicks(layout.Context{})
		}},
		{name: "switch vault", change: func(u *ui) { u.switchToLifecycleSelection("local") }},
		{name: "view replaced", change: func(u *ui) { u.changeSyncLocalDocumentView(true) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUIWithState("phone", &localSyncSpy{}, statePaths{})
			u.openAdvancedSyncDialog()
			u.chooseSyncLocalDocument = func(context.Context) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("Rusty's backup")), nil
			}
			u.chooseSyncLocalSource("android")
			result := waitForBackgroundResult(t, u)
			tt.change(u)
			u.applyBackgroundResult(result)
			if u.syncLocalImportName != "" || u.syncLocalImportContent != nil || u.loadingMessage != "" || u.state.StatusMessage != "" || u.state.ErrorMessage != "" {
				t.Errorf("picker result after %s changed the selection, loading state, or banner; want no effects", tt.name)
			}
		})
	}
}

func TestAndroidAdvancedSyncCancelsNativeRequest(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*ui)
	}{
		{name: "Back", change: func(u *ui) { u.handlePhoneBack() }},
		{name: "replaced dialog", change: (*ui).openAdvancedSyncDialog},
		{name: "source switch", change: func(u *ui) { u.setSyncDialogChoice(syncSourceRemote, syncDirectionPull) }},
		{name: "vault switch", change: func(u *ui) { u.switchToLifecycleSelection("local") }},
		{name: "view lost", change: func(u *ui) { u.changeSyncLocalDocumentView(false) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUIWithState("phone", &localSyncSpy{}, statePaths{})
			u.openAdvancedSyncDialog()
			u.syncLocalImportName, u.syncLocalImportContent = "bellagio.kdbx", []byte("Danny's backup")
			started := make(chan context.Context, 1)
			stopFake := make(chan struct{})
			defer close(stopFake)
			u.chooseSyncLocalDocument = func(ctx context.Context) (io.ReadCloser, error) {
				started <- ctx
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-stopFake:
					return nil, errors.New("fake picker stopped without cancellation")
				}
			}
			u.chooseSyncLocalSource("android")
			var ctx context.Context
			select {
			case ctx = <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("native picker did not receive a context")
			}
			tt.change(u)
			if !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatalf("picker context after %s = %v, want cancellation", tt.name, ctx.Err())
			}
			u.applyBackgroundResult(waitForBackgroundResult(t, u))
			if u.cancelSyncLocalDocument != nil || u.syncLocalImportName != "" || u.syncLocalImportContent != nil || u.loadingMessage != "" || u.state.ErrorMessage != "" || u.state.StatusMessage != "" {
				t.Errorf("picker after %s retained selection, busy state, or a banner; want none", tt.name)
			}
		})
	}
}

func TestReadSyncLocalDocumentSize(t *testing.T) {
	const limit = int64(5)
	for _, tt := range []struct {
		name, input string
		wantErr     error
	}{
		{name: "at limit", input: "Danny"},
		{name: "over limit", input: "Danny Ocean", wantErr: errSyncLocalDocumentTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := strings.NewReader(tt.input)
			got, err := readSyncLocalDocument(t.Context(), reader, limit)
			if !errors.Is(err, tt.wantErr) || (err == nil && string(got) != tt.input) || (err != nil && got != nil) {
				t.Errorf("readSyncLocalDocument(%s) = (%q, %v), want original bytes on success or nil with %v", tt.name, got, err, tt.wantErr)
			}
			if read := len(tt.input) - reader.Len(); int64(read) > limit+1 {
				t.Errorf("readSyncLocalDocument(%s) read %d bytes, want at most %d", tt.name, read, limit+1)
			}
		})
	}
}

func TestAdvancedSyncLocalPullOutsideAndroidUsesManualPath(t *testing.T) {
	spy := &localSyncSpy{}
	u := newUIWithState("desktop", spy, statePaths{})
	u.openAdvancedSyncDialog()
	const path = "/Bellagio/rusty.kdbx"
	u.syncLocalPath.SetText(path)
	u.syncLocalImportName, u.syncLocalImportContent = "crew.kdbx", []byte("Danny's backup")
	if err := u.advancedSyncActionForPlatform("plan9"); err != nil || spy.pullPath != path || spy.pullName != "" {
		t.Errorf("Plan 9 Pull = %v, manual source = %q, picked document = %q; want success using %q only", err, spy.pullPath, spy.pullName, path)
	}
}

func TestAndroidAdvancedSyncPushRequiresSeparateDestination(t *testing.T) {
	spy := &localSyncSpy{}
	u := newUIWithState("phone", spy, statePaths{})
	dir := t.TempDir()
	currentPath := filepath.Join(dir, "bellagio.kdbx")
	u.setSelectedVaultPath(currentPath)
	u.syncDialogOpen, u.syncSourceMode, u.syncDirection = true, syncSourceLocal, syncDirectionPush
	u.syncLocalImportName, u.syncLocalImportContent = "crew.kdbx", []byte("Rusty's backup")
	u.chooseSyncLocalDocument = func(context.Context) (io.ReadCloser, error) {
		panic("Android Push must not open the read picker")
	}
	u.chooseSyncLocalSource("android")
	if u.loadingMessage != "" {
		t.Fatalf("Android Push picker click: loading = %q, want no action", u.loadingMessage)
	}
	u.prefillSyncLocalPath("android")
	if got := u.syncLocalPath.Text(); got != "" {
		t.Fatalf("prefillSyncLocalPath(android) = %q, want empty", got)
	}
	sep := string(filepath.Separator)
	for _, path := range []string{"", "crew.kdbx", dir + sep + "." + sep + "bellagio.kdbx"} {
		u.syncLocalPath.SetText(path)
		if err := u.advancedSyncActionForPlatform("android"); err == nil || spy.pushPath != "" || spy.pullName != "" {
			t.Fatalf("Android Push(%q) = %v, pushed to %q, pulled from %q; want error and no sync", path, err, spy.pushPath, spy.pullName)
		}
	}
	destination := filepath.Join(dir, "mirage.kdbx")
	u.syncLocalPath.SetText(destination)
	if err := u.advancedSyncActionForPlatform("android"); err != nil || spy.pushPath != destination || spy.pullName != "" {
		t.Errorf("Android Push(%q) = %v, pushed to %q, pulled from %q; want only explicit destination", destination, err, spy.pushPath, spy.pullName)
	}
}
