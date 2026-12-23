package appui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gioui.org/layout"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/appui/platform"
)

const (
	saveAttachmentDocumentLabel   = "Save a new document"
	saveAttachmentDocumentNotice  = "This saves an unencrypted copy outside the vault."
	attachmentExportPartialNotice = "Attachment export was not confirmed. A new document may exist and may be empty, partial, or complete. Check it in the destination app."
	attachmentExportAckTimeout    = 30 * time.Second
)

type attachmentExportDocument interface {
	Write(context.Context, []byte) error
	Cancel()
}

type attachmentExportPicker func(context.Context, string) (attachmentExportDocument, error)

func chooseAttachmentDocument(ctx context.Context, name string) (attachmentExportDocument, error) {
	document, err := platform.ChooseNewDocument(ctx, name)
	if err != nil {
		return nil, err
	}
	return document, nil
}

// The single-line editor is presentation, not the Android attachment key.
// In particular it can make two distinct names look the same.
type attachmentRowSelection struct {
	name, displayed, entryID string
	section                  appstate.Section
}

func (u *ui) selectAttachmentRow(gtx layout.Context, name string) {
	if u.chooseAttachmentExport == nil {
		u.attachmentName.SetText(name)
		return
	}
	if key, ok := u.selectedAttachmentRowKey(); !ok || key != name {
		u.cancelAttachmentExport()
	}
	u.attachmentName.SetText(name)
	// A row click runs after queued editor input has been handled. Consume
	// the change from SetText before recording the row, so any later edit
	// invalidates it even if Gio reports the same final text.
	for {
		event, ok := u.attachmentName.Update(gtx)
		if _, changed := event.(widget.ChangeEvent); !ok || changed {
			break
		}
	}
	u.attachmentSelection = attachmentRowSelection{
		name: name, displayed: u.attachmentName.Text(),
		entryID: u.state.SelectedEntryID, section: u.state.Section,
	}
	if u.invalidate != nil {
		u.invalidate()
	}
}

func (u *ui) selectedAttachmentRowKey() (string, bool) {
	row := u.attachmentSelection
	if row.entryID == "" || row.entryID != u.state.SelectedEntryID ||
		row.section != u.state.Section || row.displayed != u.attachmentName.Text() {
		u.attachmentSelection = attachmentRowSelection{}
		return "", false
	}
	return row.name, true
}

func (u *ui) attachmentRowSelected(name string) bool {
	if u.chooseAttachmentExport != nil {
		key, ok := u.selectedAttachmentRowKey()
		return ok && key == name
	}
	return strings.TrimSpace(u.attachmentName.Text()) == name
}

func (u *ui) attachmentRowLabel(name string) string {
	if u.chooseAttachmentExport != nil {
		return fmt.Sprintf("%q", name)
	}
	return name
}

func (u *ui) attachmentRowClick(index int, name string) *widget.Clickable {
	if u.chooseAttachmentExport == nil {
		return &u.attachmentClicks[index]
	}
	// Key the input tag by the exact row, not its position in a newly sorted list.
	if u.attachmentRowClicks == nil {
		u.attachmentRowClicks = make(map[string]*widget.Clickable)
	}
	if u.attachmentRowClicks[name] == nil {
		u.attachmentRowClicks[name] = new(widget.Clickable)
	}
	return u.attachmentRowClicks[name]
}

type attachmentExportTarget struct {
	session       appstate.CurrentSession
	editors       *entryEditors // UI generation, including reopening the same vault/entry.
	section       appstate.Section
	entryID, name string
	digest        [sha256.Size]byte
}

// Each attempt has private mailboxes. Only the UI owns the target and can
// publish an approval; the picker worker never reads the vault or UI state.
type attachmentExportAttempt struct {
	target   attachmentExportTarget
	cancel   context.CancelFunc
	approved bool
	ready    chan struct{}
	payload  chan []byte
	result   chan error
}

func (u *ui) startAttachmentExport() {
	if u.chooseAttachmentExport == nil || u.attachmentExport != nil || u.loadingMessage != "" {
		return
	}
	u.state.ErrorMessage = ""
	u.state.StatusMessage = ""
	u.statusExpiresAt = time.Time{}
	name, ok := u.selectedAttachmentRowKey()
	if !ok {
		u.state.ErrorMessage = "Select an attachment row first."
		return
	}
	target := attachmentExportTarget{
		session: u.state.Session, editors: u.entryEditors, section: u.state.Section,
		entryID: u.state.SelectedEntryID, name: name,
	}
	content, ok := u.liveAttachmentExportBytes(target)
	if !ok {
		u.state.ErrorMessage = "The selected attachment is no longer available in the unlocked vault."
		return
	}
	if len(content) > platform.MaxDocumentExportBytes {
		u.state.ErrorMessage = "The selected attachment exceeds the 10 MiB export limit."
		return
	}
	target.digest = sha256.Sum256(content)
	ctx, cancel := context.WithCancel(context.Background())
	attempt := &attachmentExportAttempt{
		target: target, cancel: cancel, ready: make(chan struct{}),
		payload: make(chan []byte, 1), result: make(chan error, 1),
	}
	u.attachmentExport = attempt
	pick, invalidate := u.chooseAttachmentExport, u.invalidate
	go func() {
		defer cancel()
		attempt.result <- runAttachmentExport(ctx, pick, attachmentDocumentName(name), attempt.ready, attempt.payload, invalidate)
		if invalidate != nil {
			invalidate()
		}
	}()
}

func runAttachmentExport(ctx context.Context, pick attachmentExportPicker, name string, ready chan<- struct{}, payload <-chan []byte, invalidate func()) error {
	document, err := pick(ctx, name)
	if err != nil {
		return err
	}
	defer document.Cancel()
	close(ready)
	if invalidate != nil {
		invalidate()
	}
	timer := time.NewTimer(attachmentExportAckTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return platform.ErrDocumentExportPartial
	case <-timer.C:
		return platform.ErrDocumentExportPartial
	case content := <-payload:
		// This goroutine owns the copy once it receives it. Write borrows it
		// until it returns, including when the provider has been cancelled.
		defer clear(content)
		if ctx.Err() != nil {
			return platform.ErrDocumentExportPartial
		}
		if err := document.Write(ctx, content); err != nil {
			return platform.ErrDocumentExportPartial
		}
		return nil
	}
}

func (u *ui) matchesAttachmentExport(target attachmentExportTarget) bool {
	name, ok := u.selectedAttachmentRowKey()
	return ok && name == target.name && target.session != nil && u.state.Session == target.session &&
		u.entryEditors == target.editors && u.state.Section == target.section &&
		u.state.SelectedEntryID == target.entryID && u.loadingMessage == ""
}

// liveAttachmentExportBytes borrows only the selected bytes from the live
// model. The view cache can be stale, and EntryByID would clone every
// attachment (including oversize ones) and historical version.
func (u *ui) liveAttachmentExportBytes(target attachmentExportTarget) ([]byte, bool) {
	if target.session == nil {
		return nil, false
	}
	if status, ok := target.session.(sessionStatus); ok && (!status.HasVault() || status.IsLocked()) {
		return nil, false
	}
	model, err := target.session.Current()
	if err != nil {
		return nil, false
	}
	entries := model.Entries
	switch target.section {
	case appstate.SectionEntries:
	case appstate.SectionTemplates:
		entries = model.Templates
	case appstate.SectionRecycleBin:
		entries = model.RecycleBin
	default:
		return nil, false
	}
	for _, entry := range entries {
		if entry.ID == target.entryID {
			content, ok := entry.Attachments[target.name]
			return content, ok
		}
	}
	return nil, false
}

// processAttachmentExport runs last in the frame, after lock/navigation
// commands, editor input, and row clicks handled during layout.
func (u *ui) processAttachmentExport() {
	attempt := u.attachmentExport
	if attempt == nil {
		return
	}
	if attempt.cancel != nil && (!u.matchesAttachmentExport(attempt.target) || u.isVaultLocked()) {
		u.cancelAttachmentExport()
	}
	select {
	case err := <-attempt.result:
		cancelled := attempt.cancel == nil
		u.cancelAttachmentExport()
		u.attachmentExport = nil
		u.finishAttachmentExport(err, cancelled)
		if u.invalidate != nil {
			u.invalidate()
		}
		return
	default:
	}
	if attempt.cancel == nil || attempt.approved {
		return
	}
	select {
	case <-attempt.ready:
		content, ok := u.liveAttachmentExportBytes(attempt.target)
		if !ok || len(content) > platform.MaxDocumentExportBytes {
			u.cancelAttachmentExport()
			return
		}
		payload := bytes.Clone(content)
		if sha256.Sum256(payload) != attempt.target.digest {
			clear(payload)
			u.cancelAttachmentExport()
			return
		}
		attempt.approved = true
		attempt.payload <- payload
	default:
	}
}

func (u *ui) cancelAttachmentExport() {
	attempt := u.attachmentExport
	if attempt == nil || attempt.cancel == nil {
		return
	}
	attempt.cancel()
	attempt.cancel = nil
	attempt.target = attachmentExportTarget{}
	// If the worker hasn't taken ownership, wipe the queued copy here.
	select {
	case content := <-attempt.payload:
		clear(content)
	default:
	}
}

func (u *ui) finishAttachmentExport(err error, cancelled bool) {
	switch {
	case errors.Is(err, platform.ErrDocumentExportPartial):
		u.state.ErrorMessage = attachmentExportPartialNotice
	case cancelled, errors.Is(err, platform.ErrDocumentExportCancelled), errors.Is(err, context.Canceled):
		// Back before creation, or cancellation before the picker could launch.
	case err == nil:
		u.showStatusMessage("Attachment saved as a new document.")
	default:
		u.state.ErrorMessage = "Could not open the new document picker."
	}
}

// Android's suggested title is not the exact storage key. Use a neutral
// suggestion for legacy names that aren't safe document titles; never retry.
func attachmentDocumentName(name string) string {
	if len(name) > 255 || !utf8.ValidString(name) || strings.TrimSpace(name) == "" ||
		name == "." || name == ".." || strings.ContainsAny(name, "/\\") ||
		strings.ContainsFunc(name, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) {
		return "Attachment"
	}
	return name
}
