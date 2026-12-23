package appui

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/appui/platform"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

const (
	bellagioPlan = "bellagio-plan.txt"
	originalPlan = "Rusty's original route"
)

type attachmentImportTestSession struct {
	*uiSession
	saves  int
	remote bool
}

func (s *attachmentImportTestSession) IsRemote() bool { return s.remote }

func (s *attachmentImportTestSession) SaveReplacement(model vault.Model) error {
	s.Replace(model)
	return s.Save()
}

func TestAttachmentImportAutosaveFailureCanRetry(t *testing.T) {
	dir := t.TempDir()
	path, backup := filepath.Join(dir, "bellagio.kdbx"), filepath.Join(dir, "bellagio-before.kdbx")
	key := vault.MasterKey{Password: "Danny's Bellagio rehearsal"}
	manager := &session.Manager{}
	model := vault.Model{Entries: []vault.Entry{{
		ID: "bellagio", Title: "Bellagio", Attachments: map[string][]byte{bellagioPlan: []byte(originalPlan)},
		History: []vault.Entry{{Title: "Bellagio rehearsal"}},
	}}}
	binding, err := appstate.ConfigureRemoteBinding(&model, appstate.RemoteBindingInput{
		LocalVaultPath: path, RemoteProfileID: "mirage", BaseURL: "https://mirage.example.invalid",
		RemotePath: "mirage.kdbx", CredentialEntryID: "linus", Username: "Linus", Password: "Linus rehearsal",
		SyncMode: appstate.SyncModeAutomaticOnOpenSave,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create(model, key); err != nil {
		t.Fatal(err)
	}
	if err := manager.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	// The OS reliably rejects the final file replacement, even as root.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	u := newUIWithSession("phone", manager, statePaths{})
	u.setSelectedVaultPath(binding.LocalVaultPath)
	u.selectedVaultRemoteProfileID = binding.RemoteProfileID
	u.selectedVaultRemoteCredentialEntryID = binding.CredentialEntryID
	u.selectedVaultRemoteSyncMode = binding.SyncMode
	u.state.AutoSaveRemote = true
	u.state.SelectedEntryID = "bellagio"
	u.loadSelectedEntryIntoEditor()
	u.beginEntryEdit()
	const newPlan = "Danny's final route"
	run := func(action attachmentImportAction, filename string) {
		t.Helper()
		file := &attachmentImportTestFile{Reader: strings.NewReader(newPlan), name: filename}
		u.startAttachmentImport(action, file.choose)
		finishAttachmentImportTest(t, u)
	}
	const addedName = "mirage-plan.txt"
	run(addAttachmentFromFile, addedName)
	if u.state.ErrorMessage == "" || u.state.Dirty {
		t.Errorf("failed Add: error = %q, dirty = %t; want a save error and prior dirty state", u.state.ErrorMessage, u.state.Dirty)
	}
	u.state.Dirty = true
	u.selectEditorAttachment(bellagioPlan)
	run(replaceAttachmentFromFile, "danny-plan.txt")
	entry, _ := u.state.SelectedEntryInSection()
	if u.state.ErrorMessage == "" || !u.state.Dirty || len(entry.Attachments) != 1 ||
		string(entry.Attachments[bellagioPlan]) != originalPlan || len(entry.History) != 1 {
		t.Errorf("failed Replace: error = %q, dirty = %t, files = %v, history = %d; want original entry, prior dirty state and save error",
			u.state.ErrorMessage, u.state.Dirty, entry.Attachments, len(entry.History))
	}
	if got, err := os.ReadFile(backup); err != nil || !bytes.Equal(got, before) {
		t.Fatalf("original vault changed after failed save: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}
	run(replaceAttachmentFromFile, "danny-plan.txt")
	u.attachmentName.SetText("")
	run(addAttachmentFromFile, addedName)
	reopened := &session.Manager{}
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	model, err = reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	entry, err = model.EntryByID("bellagio")
	if err != nil || u.state.ErrorMessage != "" || u.state.Dirty ||
		string(entry.Attachments[bellagioPlan]) != newPlan || string(entry.Attachments[addedName]) != newPlan || len(entry.History) != 1 {
		t.Errorf("retry and reopen: lookup error = %v, UI error = %q, dirty = %t, files = %v, history = %d; want both attachments saved and original history",
			err, u.state.ErrorMessage, u.state.Dirty, entry.Attachments, len(entry.History))
	}
	if _, err := binding.Resolve(model); err != nil {
		t.Errorf("the local retry lost its saved remote binding: %v", err)
	}
}

func TestAttachmentImportDirectRemoteHonorsManualSavePolicy(t *testing.T) {
	u, sess := newAttachmentImportTestUI(t)
	sess.remote = true
	u.state.AutoSaveRemote = false
	file := &attachmentImportTestFile{Reader: strings.NewReader("Linus's route"), name: "linus-plan.txt"}
	u.startAttachmentImport(addAttachmentFromFile, file.choose)
	finishAttachmentImportTest(t, u)
	entry, _ := sess.model.EntryByID("bellagio")
	if got := string(entry.Attachments[file.name]); got != "Linus's route" || sess.saves != 0 || !u.state.Dirty {
		t.Errorf("direct remote manual save: attachment = %q, saves = %d, dirty = %t; want staged attachment, no upload and dirty", got, sess.saves, u.state.Dirty)
	}
}

func TestAttachmentImportDirectRemoteAutosavesAddAndReplace(t *testing.T) {
	u, remote, manager := newAttachmentImportWebDAV(t)
	u.state.Dirty = true
	const addedName = "mirage-plan.txt"
	const addedContent = "Linus's route"
	const replacedContent = "Danny's final route"

	priorImage, priorCount, priorDirty := manager.EncodedBytes(), 1, true
	remote.beforePut = func() {
		model := attachmentImportCurrent(t, manager)
		entry, err := model.EntryByID("bellagio")
		if err != nil || len(entry.Attachments) != priorCount || string(entry.Attachments[bellagioPlan]) != originalPlan ||
			u.state.Dirty != priorDirty || !bytes.Equal(manager.EncodedBytes(), priorImage) {
			t.Errorf("before PUT acknowledgement: files = %v, error = %v, dirty = %t, image unchanged = %t; want prior entry, dirty = %t and unchanged image",
				entry.Attachments, err, u.state.Dirty, bytes.Equal(manager.EncodedBytes(), priorImage), priorDirty)
		}
	}
	runAttachmentImport(t, u, addAttachmentFromFile, addedName, addedContent)
	if u.state.ErrorMessage != "" || u.state.Dirty {
		t.Errorf("remote Add: error = %q, dirty = %t; want success and clean state", u.state.ErrorMessage, u.state.Dirty)
	}
	priorImage, priorCount, priorDirty = manager.EncodedBytes(), 2, false
	u.selectEditorAttachment(bellagioPlan)
	runAttachmentImport(t, u, replaceAttachmentFromFile, "danny-plan.txt", replacedContent)
	if u.state.ErrorMessage != "" || u.state.Dirty {
		t.Errorf("remote Replace: error = %q, dirty = %t; want success and clean state", u.state.ErrorMessage, u.state.Dirty)
	}
	if want := []string{`"bellagio-0"`, `"bellagio-1"`}; !slices.Equal(remote.ifMatches, want) {
		t.Errorf("remote Add and Replace If-Match = %v, want %v", remote.ifMatches, want)
	}
	for _, model := range []vault.Model{attachmentImportCurrent(t, manager), remote.reopen(t)} {
		entry, err := model.EntryByID("bellagio")
		if err != nil || string(entry.Attachments[bellagioPlan]) != replacedContent ||
			string(entry.Attachments[addedName]) != addedContent || len(entry.Attachments) != 2 || len(entry.History) != 1 {
			t.Errorf("successful remote imports: files = %v, history = %d, error = %v; want Add, Replace and unchanged history", entry.Attachments, len(entry.History), err)
		}
	}
}

func TestAttachmentImportDirectRemoteFailureDoesNotPublish(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		commit     bool
		dirty      bool
		wantError  string
		wantRemote string
	}{
		{name: "conflict", status: http.StatusNoContent, wantError: "Save conflict", wantRemote: originalPlan},
		{name: "rejected", status: http.StatusForbidden, wantError: "unexpected status 403", wantRemote: originalPlan},
		{name: "response lost after commit", commit: true, dirty: true, wantError: "Could not confirm", wantRemote: "Danny's final route"},
		{name: "gateway timeout after commit", status: http.StatusGatewayTimeout, commit: true, dirty: true, wantError: "Could not confirm", wantRemote: "Danny's final route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, remote, manager := newAttachmentImportWebDAV(t)
			u.state.Dirty = tc.dirty
			before := manager.EncodedBytes()
			remote.putStatus, remote.commitOnError = tc.status, tc.commit
			if tc.name == "conflict" {
				remote.etag = `"bellagio-peer"`
			}
			u.selectEditorAttachment(bellagioPlan)
			runAttachmentImport(t, u, replaceAttachmentFromFile, "danny-plan.txt", "Danny's final route")
			if !strings.Contains(u.state.ErrorMessage, tc.wantError) || u.state.Dirty != tc.dirty ||
				u.state.StatusMessage != "" || !bytes.Equal(manager.EncodedBytes(), before) {
				t.Errorf("remote Replace: error = %q, dirty = %t, status = %q, image unchanged = %t; want %q, dirty = %t, no success and unchanged image",
					u.state.ErrorMessage, u.state.Dirty, u.state.StatusMessage, bytes.Equal(manager.EncodedBytes(), before), tc.wantError, tc.dirty)
			}
			if tc.commit && !strings.Contains(u.state.ErrorMessage, "check the attachment before retrying") {
				t.Errorf("unconfirmed Replace message = %q, want guidance to verify before retrying", u.state.ErrorMessage)
			}
			if want := []string{`"bellagio-0"`}; !slices.Equal(remote.ifMatches, want) {
				t.Errorf("failed Replace If-Match = %v, want %v without replay", remote.ifMatches, want)
			}
			liveModel, storedModel := attachmentImportCurrent(t, manager), remote.reopen(t)
			live, liveErr := liveModel.EntryByID("bellagio")
			stored, storedErr := storedModel.EntryByID("bellagio")
			if liveErr != nil || storedErr != nil ||
				string(live.Attachments[bellagioPlan]) != originalPlan || string(stored.Attachments[bellagioPlan]) != tc.wantRemote {
				t.Errorf("failed Replace: live = %q (%v), remote = %q (%v); want %q live and %q remote",
					live.Attachments[bellagioPlan], liveErr, stored.Attachments[bellagioPlan], storedErr, originalPlan, tc.wantRemote)
			}
		})
	}
}

func runAttachmentImport(t *testing.T, u *ui, action attachmentImportAction, name, content string) {
	t.Helper()
	file := &attachmentImportTestFile{Reader: strings.NewReader(content), name: name}
	u.startAttachmentImport(action, file.choose)
	if u.pendingAttachmentImport.results != nil {
		finishAttachmentImportTest(t, u)
	}
}

func finishAttachmentImportTest(t *testing.T, u *ui) {
	t.Helper()
	waitForAttachmentImportReady(t, u)
	if !u.processAttachmentImportResult() {
		t.Fatal("processAttachmentImportResult() = false, want a completed picker result")
	}
}

func waitForAttachmentImportReady(t *testing.T, u *ui) {
	t.Helper()
	results := u.pendingAttachmentImport.results
	if results == nil {
		t.Fatalf("attachment result queue is missing: %s", u.state.ErrorMessage)
	}
	select {
	case result := <-results:
		// Leave the result queued for the same post-input path used by a frame.
		results <- result
	case <-time.After(2 * time.Second):
		t.Fatal("attachment result did not arrive")
	}
}

// attachmentImportWebDAV uses the production WebDAV client with no sockets or credentials.
type attachmentImportWebDAV struct {
	image         []byte
	key           vault.MasterKey
	etag          string
	ifMatches     []string
	putStatus     int
	commitOnError bool
	beforePut     func()
}

func (d *attachmentImportWebDAV) RoundTrip(req *http.Request) (*http.Response, error) {
	switch req.Method {
	case http.MethodGet:
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Etag": {d.etag}}, Body: io.NopCloser(bytes.NewReader(d.image))}, nil
	case http.MethodPut:
		match := req.Header.Get("If-Match")
		d.ifMatches = append(d.ifMatches, match)
		payload, err := io.ReadAll(req.Body)
		closeErr := req.Body.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if d.beforePut != nil {
			d.beforePut()
		}
		status := d.putStatus
		if match != d.etag {
			status = http.StatusPreconditionFailed
		} else if status == http.StatusNoContent || d.commitOnError {
			d.image = payload
			d.etag = fmt.Sprintf(`"bellagio-%d"`, len(d.ifMatches))
		}
		if status == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Etag": {d.etag}}, Body: http.NoBody}, nil
	default:
		return nil, fmt.Errorf("unexpected WebDAV method %s", req.Method)
	}
}

func (d *attachmentImportWebDAV) open(t *testing.T) *session.Manager {
	t.Helper()
	manager := &session.Manager{}
	client := webdav.Client{HTTPClient: &http.Client{Transport: d}, BaseURL: "https://bellagio.example.invalid"}
	if err := manager.OpenRemote(client, "bellagio.kdbx", d.key); err != nil {
		t.Fatalf("OpenRemote(Bellagio) = %v, want success", err)
	}
	return manager
}

func (d *attachmentImportWebDAV) reopen(t *testing.T) vault.Model {
	t.Helper()
	return attachmentImportCurrent(t, d.open(t))
}

func attachmentImportCurrent(t *testing.T, manager *session.Manager) vault.Model {
	t.Helper()
	model, err := manager.Current()
	if err != nil {
		t.Fatalf("Current(Bellagio) = %v, want an unlocked model", err)
	}
	return model
}

func newAttachmentImportWebDAV(t *testing.T) (*ui, *attachmentImportWebDAV, *session.Manager) {
	t.Helper()
	key := vault.MasterKey{Password: "Danny's Bellagio rehearsal"}
	var image bytes.Buffer
	model := vault.Model{RootGroupName: "keepass", Entries: []vault.Entry{{
		ID: "bellagio", Title: "Bellagio", Attachments: map[string][]byte{bellagioPlan: []byte(originalPlan)},
		History: []vault.Entry{{ID: "bellagio", Title: "Bellagio rehearsal"}},
	}}}
	if err := vault.SaveKDBXWithKey(&image, model, key); err != nil {
		t.Fatalf("encode Bellagio fixture: %v", err)
	}
	remote := &attachmentImportWebDAV{image: image.Bytes(), key: key, etag: `"bellagio-0"`, putStatus: http.StatusNoContent}
	manager := remote.open(t)
	u := newUIWithSession("phone", manager, statePaths{})
	u.state.AutoSaveRemote = true
	u.state.SelectedEntryID = "bellagio"
	u.loadSelectedEntryIntoEditor()
	u.beginEntryEdit()
	return u, remote, manager
}

func TestAttachmentImportReplaceUsesExactRowKey(t *testing.T) {
	u, sess := newAttachmentImportTestUI(t)
	files := sess.model.Entries[0].Attachments
	spacedName, multilineName := " "+bellagioPlan+" ", "bellagio\nplan.txt"
	files[spacedName] = []byte("Rusty's rehearsal")
	files[multilineName] = []byte("Linus's rehearsal")
	files["bellagio plan.txt"] = []byte("Basher's rehearsal")
	u.selectEditorAttachment(multilineName)
	file := &attachmentImportTestFile{Reader: strings.NewReader("Danny's stale route"), name: "danny-plan.txt"}
	u.startAttachmentImport(replaceAttachmentFromFile, file.choose)
	waitForAttachmentImportReady(t, u)
	u.selectEditorAttachment("bellagio plan.txt")
	u.processAttachmentImportResult()
	if sess.saves != 0 || u.state.ErrorMessage != "" {
		t.Errorf("Replace after selecting an identically displayed row: saves = %d, error = %q; want no save or error", sess.saves, u.state.ErrorMessage)
	}
	for _, name := range []string{spacedName, multilineName} {
		u.selectEditorAttachment(name)
		file := &attachmentImportTestFile{Reader: strings.NewReader("Danny's final route"), name: "danny-plan.txt"}
		u.startAttachmentImport(replaceAttachmentFromFile, file.choose)
		finishAttachmentImportTest(t, u)
	}
	entry, _ := sess.model.EntryByID("bellagio")
	if got := entry.Attachments; string(got[bellagioPlan]) != originalPlan ||
		string(got["bellagio plan.txt"]) != "Basher's rehearsal" ||
		string(got[spacedName]) != "Danny's final route" || string(got[multilineName]) != "Danny's final route" {
		t.Errorf("Replace exact selected row: files = %v, want only the whitespace and multiline names changed", got)
	}
}

func TestAndroidSelectedAttachmentSummaryExportAndRemove(t *testing.T) {
	for _, tc := range []struct {
		name, selected, other string
	}{
		{name: "distinct names", selected: bellagioPlan, other: "mirage-plan.txt"},
		{name: "trimmed alias", selected: " " + bellagioPlan + " ", other: bellagioPlan},
		{name: "single-line alias", selected: "bellagio\nplan.txt", other: "bellagio plan.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, sess := newAttachmentImportTestUI(t)
			u.attachmentPickerEnabled = true
			const selectedContent, otherContent = "Rusty's route", "Linus's route"
			sess.model.Entries[0].Attachments = map[string][]byte{
				tc.selected: []byte(selectedContent), tc.other: []byte(otherContent),
			}
			u.filter()
			clickAttachmentEditorRow(t, u, tc.selected)
			if got, want := u.attachmentActionSummary(), fmt.Sprintf("Selected attachment %q.", tc.selected); !strings.HasPrefix(got, want) {
				t.Errorf("attachmentActionSummary() after selecting %q = %q, want prefix %q", tc.selected, got, want)
			}
			path := filepath.Join(t.TempDir(), "rusty-route.txt")
			u.exportAttachmentPath.SetText(path)
			if err := u.exportAttachmentAction(); err != nil {
				t.Errorf("exportAttachmentAction() after selecting %q = %v, want nil", tc.selected, err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != selectedContent {
				t.Errorf("exported %q = (%q, %v), want (%q, nil)", tc.selected, got, err, selectedContent)
			}
			if err := u.removeAttachmentAction(); err != nil {
				t.Errorf("removeAttachmentAction() after selecting %q = %v, want nil", tc.selected, err)
			}
			files := sess.model.Entries[0].Attachments
			if len(files) != 1 || string(files[tc.other]) != otherContent {
				t.Errorf("attachments after removing %q = %q, want only %q with %q", tc.selected, files, tc.other, otherContent)
			}
		})
	}
}

func TestAndroidSelectedAttachmentRejectsTypedAlias(t *testing.T) {
	u, sess := newAttachmentImportTestUI(t)
	u.attachmentPickerEnabled = true
	const alias = "mirage-plan.txt"
	const aliasContent = "Linus's route"
	sess.model.Entries[0].Attachments[alias] = []byte(aliasContent)
	u.filter()

	clickAttachmentEditorRow(t, u, bellagioPlan)
	u.attachmentName.SetText(alias)
	path := filepath.Join(t.TempDir(), "linus-route.txt")
	u.exportAttachmentPath.SetText(path)
	if err := u.exportAttachmentAction(); err == nil {
		t.Errorf("exportAttachmentAction() after typing %q = nil, want a selection error", alias)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("export file after typing %q: stat error = %v, want file not found", alias, err)
	}

	clickAttachmentEditorRow(t, u, bellagioPlan)
	u.attachmentName.SetText(alias)
	if err := u.removeAttachmentAction(); err == nil {
		t.Errorf("removeAttachmentAction() after typing %q = nil, want a selection error", alias)
	}
	files := sess.model.Entries[0].Attachments
	if len(files) != 2 || string(files[bellagioPlan]) != originalPlan || string(files[alias]) != aliasContent {
		t.Fatalf("attachments after typing %q = %q, want both original files", alias, files)
	}

	clickAttachmentEditorRow(t, u, bellagioPlan)
	for _, typed := range []string{alias, bellagioPlan} {
		u.attachmentName.SetText(typed)
		if got, want := u.attachmentActionSummary(), "Select an attachment above"; !strings.Contains(got, want) {
			t.Errorf("attachmentActionSummary() after typing %q = %q, want %q", typed, got, want)
		}
	}

	clickAttachmentEditorRow(t, u, alias)
	if err := u.exportAttachmentAction(); err != nil {
		t.Errorf("exportAttachmentAction() after clicking %q = %v, want nil", alias, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != aliasContent {
		t.Errorf("exported %q after clicking its row = (%q, %v), want (%q, nil)", alias, got, err, aliasContent)
	}
	if err := u.removeAttachmentAction(); err != nil {
		t.Errorf("removeAttachmentAction() after clicking %q = %v, want nil", alias, err)
	}
	files = sess.model.Entries[0].Attachments
	if len(files) != 1 || string(files[bellagioPlan]) != originalPlan {
		t.Errorf("attachments after removing %q = %q, want only %q with %q", alias, files, bellagioPlan, originalPlan)
	}
}

func clickAttachmentEditorRow(t *testing.T, u *ui, name string) {
	t.Helper()
	index := slices.Index(u.selectedAttachmentNames(), name)
	if index < 0 {
		t.Fatalf("selectedAttachmentNames() = %q, want a row for %q", u.selectedAttachmentNames(), name)
	}
	u.attachmentClicks[index].Click()
	u.attachmentList(layout.Context{
		Ops: &op.Ops{}, Constraints: layout.Exact(image.Pt(400, 300)),
	})
}

func (s *attachmentImportTestSession) Save() error {
	s.saves++
	return nil
}

type attachmentImportTestFile struct {
	*strings.Reader
	name         string
	closed       bool
	closedSignal chan struct{}
}

func (f *attachmentImportTestFile) Name() string { return f.name }

func (f *attachmentImportTestFile) Close() error {
	f.closed = true
	if f.closedSignal != nil {
		close(f.closedSignal)
	}
	return nil
}

func (f *attachmentImportTestFile) choose(context.Context) (io.ReadCloser, error) { return f, nil }

func newAttachmentImportTestUI(t *testing.T) (*ui, *attachmentImportTestSession) {
	t.Helper()
	sess := &attachmentImportTestSession{uiSession: &uiSession{model: vault.Model{
		Entries: []vault.Entry{
			{ID: "bellagio", Title: "Bellagio", Attachments: map[string][]byte{bellagioPlan: []byte(originalPlan)}, History: []vault.Entry{{Title: "Bellagio rehearsal"}}},
			{ID: "mirage", Title: "Mirage", Attachments: map[string][]byte{bellagioPlan: []byte("Linus's route")}},
		},
	}}}
	u := newUIWithSession("phone", sess, statePaths{})
	if !u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "bellagio"}) {
		t.Fatal("requestEntryTransition(Bellagio) failed")
	}
	u.beginEntryEdit()
	return u, sess
}

func TestAttachmentImportCancelIsQuiet(t *testing.T) {
	u, sess := newAttachmentImportTestUI(t)
	u.selectEditorAttachment(bellagioPlan)
	u.startAttachmentImport(replaceAttachmentFromFile, func(context.Context) (io.ReadCloser, error) {
		return nil, platform.ErrDocumentReadCancelled
	})
	finishAttachmentImportTest(t, u)
	if u.loadingMessage != "" || u.state.ErrorMessage != "" || u.state.StatusMessage != "" {
		t.Error("cancelling Replace did not quietly return to the editor")
	}
	if got := u.attachmentName.Text(); got != bellagioPlan || u.state.Dirty || sess.saves != 0 {
		t.Errorf("cancelled Replace: name = %q, dirty = %t, saves = %d; want %q, false, 0", got, u.state.Dirty, sess.saves, bellagioPlan)
	}
}

func TestAttachmentImportStreamLimit(t *testing.T) {
	for _, size := range []int{maxAttachmentBytes, maxAttachmentBytes + 9} {
		u, sess := newAttachmentImportTestUI(t)
		file := &attachmentImportTestFile{Reader: strings.NewReader(strings.Repeat("B", size)), name: "mirage-blueprint.bin"}
		u.startAttachmentImport(addAttachmentFromFile, file.choose)
		finishAttachmentImportTest(t, u)
		entry, _ := sess.model.EntryByID("bellagio")
		if !file.closed {
			t.Errorf("Add %d bytes did not close the document", size)
		}
		if size == maxAttachmentBytes {
			if got := len(entry.Attachments[file.name]); got != size || sess.saves != 1 {
				t.Errorf("Add %d bytes: stored = %d, saves = %d; want %d, 1", size, got, sess.saves, size)
			}
		} else if read := size - file.Len(); read != maxAttachmentBytes+1 || sess.saves != 0 || !strings.Contains(u.state.ErrorMessage, "too large") {
			t.Errorf("Add %d bytes: read = %d, saves = %d, error = %q; want %d, 0, size error", size, read, sess.saves, u.state.ErrorMessage, maxAttachmentBytes+1)
		}
	}
}

func TestAttachmentImportClosesLateDocumentAfterLockWithoutReading(t *testing.T) {
	u, sess := newAttachmentImportTestUI(t)
	file := &attachmentImportTestFile{Reader: strings.NewReader("Danny's route"), name: "danny-plan.txt", closedSignal: make(chan struct{})}
	opened := make(chan struct{})
	picked := make(chan struct{})
	t.Cleanup(func() { close(picked) })
	u.startAttachmentImport(addAttachmentFromFile, func(context.Context) (io.ReadCloser, error) {
		close(opened)
		<-picked
		return file, nil
	})
	select {
	case <-opened:
	case <-time.After(2 * time.Second):
		t.Fatal("Add did not open the picker")
	}
	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() while picker is open: %v", err)
	}
	if u.loadingMessage != "" {
		t.Errorf("lockAction() left the picker busy: %q", u.loadingMessage)
	}
	// The picker is still owned by Android; it can return a document even
	// after the UI's import request has been cancelled.
	select {
	case picked <- struct{}{}:
	case <-time.After(2 * time.Second):
		t.Fatal("picker did not accept the late selection")
	}
	select {
	case <-file.closedSignal:
	case <-time.After(2 * time.Second):
		t.Fatal("late picker document was not closed")
	}
	if u.processAttachmentImportResult() {
		t.Error("processAttachmentImportResult() = true after lock, want the picker retired")
	}
	if read := int(file.Size()) - file.Len(); !file.closed || read != 0 || sess.saves != 0 || u.state.ErrorMessage != "" {
		t.Errorf("picker returned after lock: closed = %t, read = %d, saves = %d, error = %q; want true, 0, 0, no error", file.closed, read, sess.saves, u.state.ErrorMessage)
	}
}

func TestAttachmentImportDoesNotOpenPickerForUnsavedDraft(t *testing.T) {
	u, _ := newAttachmentImportTestUI(t)
	u.entryTitle.SetText("Bellagio rehearsal")
	u.startAttachmentImport(addAttachmentFromFile, func(context.Context) (io.ReadCloser, error) {
		t.Error("Add opened the picker for a dirty draft")
		return nil, errAttachmentImportAbandoned
	})
	if u.pendingAttachmentImport.results != nil {
		finishAttachmentImportTest(t, u)
	}
	if got := u.state.ErrorMessage; !strings.Contains(got, "save or cancel the entry draft") {
		t.Errorf("Add with dirty draft: error = %q, want save-or-cancel guidance", got)
	}
}

func TestAttachmentImportRejectsStaleReplacement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*ui)
	}{
		{name: "wrong vault with the same entry ID", change: func(u *ui) {
			u.state.Session = &uiSession{model: vault.Model{Entries: []vault.Entry{{
				ID: "bellagio", Title: "Bellagio", Attachments: map[string][]byte{bellagioPlan: []byte(originalPlan)},
			}}}}
		}},
		{name: "wrong entry", change: func(u *ui) { u.state.SelectedEntryID = "mirage" }},
		{name: "cancel and reopen same entry", change: func(u *ui) {
			u.editingEntry = false
			u.loadSelectedEntryIntoEditor()
			u.beginEntryEdit()
			u.selectEditorAttachment(bellagioPlan)
		}},
		{name: "view mode", change: func(u *ui) { u.editingEntry = false }},
		{name: "locked", change: func(u *ui) { u.state.Session.(*attachmentImportTestSession).locked = true }},
		{name: "new draft change", change: func(u *ui) { u.entryTitle.SetText("Bellagio rehearsal") }},
		{name: "different attachment", change: func(u *ui) { u.attachmentName.SetText("mirage-blueprint.txt") }},
		{name: "same name with new contents", change: func(u *ui) {
			u.state.Session.(*attachmentImportTestSession).model.Entries[0].Attachments[bellagioPlan] = []byte("Basher's updated route")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, sess := newAttachmentImportTestUI(t)
			u.selectEditorAttachment(bellagioPlan)
			file := &attachmentImportTestFile{Reader: strings.NewReader("Danny's picked route"), name: "danny-plan.txt"}
			u.startAttachmentImport(replaceAttachmentFromFile, file.choose)
			waitForAttachmentImportReady(t, u)
			tc.change(u)
			u.processAttachmentImportResult()
			if !file.closed || sess.saves != 0 || u.state.Dirty || u.state.ErrorMessage != "" || u.state.StatusMessage != "" {
				t.Errorf("stale Replace: closed = %t, saves = %d, dirty = %t, error = %q, status = %q; want true, 0, false, and no messages", file.closed, sess.saves, u.state.Dirty, u.state.ErrorMessage, u.state.StatusMessage)
			}
			for _, entry := range sess.model.Entries {
				if string(entry.Attachments[bellagioPlan]) == "Danny's picked route" {
					t.Errorf("stale Replace modified %q", entry.ID)
				}
			}
			if entry, ok := u.state.SelectedEntryInSection(); ok && string(entry.Attachments[bellagioPlan]) == "Danny's picked route" {
				t.Errorf("stale Replace modified current selection %q", entry.ID)
			}
		})
	}
}

func TestAttachmentImportNamingAndReplacement(t *testing.T) {
	u, sess := newAttachmentImportTestUI(t)
	file := &attachmentImportTestFile{Reader: strings.NewReader("Danny's revised route"), name: "danny-plan.txt"}
	u.attachmentName.SetText("crew-route.txt")
	u.startAttachmentImport(addAttachmentFromFile, file.choose)
	finishAttachmentImportTest(t, u)
	entry, _ := sess.model.EntryByID("bellagio")
	if got := string(entry.Attachments["crew-route.txt"]); got != "Danny's revised route" || sess.saves != 1 {
		t.Errorf("Add with explicit name: crew-route.txt = %q, saves = %d; want picked contents and one save", got, sess.saves)
	}

	u.selectEditorAttachment(bellagioPlan)
	for i, wantSaves := range []int{1, 2, 2} {
		content := "Danny's revised route"
		if i == 0 {
			content = originalPlan
		}
		file := &attachmentImportTestFile{Reader: strings.NewReader(content), name: "mirage-blueprint.txt"}
		u.startAttachmentImport(replaceAttachmentFromFile, file.choose)
		finishAttachmentImportTest(t, u)
		entry, _ = sess.model.EntryByID("bellagio")
		if got := string(entry.Attachments[bellagioPlan]); got != content || sess.saves != wantSaves || len(entry.Attachments) != 2 || len(entry.History) != 1 {
			t.Errorf("Replace %q: stored = %q, saves = %d, attachment count = %d, history count = %d; want %q, %d, 2, 1", content, got, sess.saves, len(entry.Attachments), len(entry.History), content, wantSaves)
		}
	}
}

func TestAttachmentImportRequiresNameWhenPickerNameIsUnsafe(t *testing.T) {
	for _, name := range []string{"", "content://bellagio/danny-plan.txt", "/mirage/danny-plan.txt", `mirage\danny-plan.txt`, "danny\nplan.txt", ".."} {
		u, sess := newAttachmentImportTestUI(t)
		file := &attachmentImportTestFile{Reader: strings.NewReader("Danny's route"), name: name}
		u.startAttachmentImport(addAttachmentFromFile, file.choose)
		finishAttachmentImportTest(t, u)
		if !file.closed || sess.saves != 0 || u.attachmentName.Text() != "" || !strings.Contains(u.state.ErrorMessage, "attachment name") {
			t.Errorf("Add with display name %q: closed = %t, saves = %d, name = %q, error = %q; want true, 0, empty name and missing-name error", name, file.closed, sess.saves, u.attachmentName.Text(), u.state.ErrorMessage)
		}
	}
}
