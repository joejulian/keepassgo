package appui

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/appui/platform"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

type attachmentImportAction string

// attachmentDocumentPicker returns an already-open one-shot stream, never a
// URI. Launch and stream reads must unblock on cancellation. The caller closes
// every non-nil stream returned; the transport owns anything not transferred.
type attachmentDocumentPicker func(context.Context) (io.ReadCloser, error)

var (
	errAttachmentImportAbandoned = errors.New("attachment import abandoned")
	errSelectAttachmentRow       = errors.New("select an attachment row above")
)

const (
	addAttachmentFromFile     attachmentImportAction = "add attachment from file"
	replaceAttachmentFromFile attachmentImportAction = "replace attachment from file"
)

type pendingAttachmentImport struct {
	cancel  context.CancelFunc
	action  attachmentImportAction
	target  attachmentImportTarget
	results chan attachmentImportResult
}

type attachmentImportResult struct {
	doc pickedAttachment
	err error
}

// attachmentImportTarget binds a result to the draft generation that opened
// the picker. Use the editor owner as the generation, not the entry ID alone.
type attachmentImportTarget struct {
	session  appstate.CurrentSession
	editors  *entryEditors
	entryID  string
	name     string
	original [sha256.Size]byte
}

// attachmentImportSelection preserves the exact row key for selected actions.
// The single-line editor can display two distinct keys as the same text.
type attachmentImportSelection struct {
	key, displayed string
	valid          bool
}

func (u *ui) selectEditorAttachment(name string) {
	u.attachmentName.SetText(name)
	u.attachmentImportSelection = attachmentImportSelection{key: name, displayed: u.attachmentName.Text(), valid: true}
}

func (u *ui) selectAttachmentRow(name string) {
	if !u.attachmentPickerEnabled {
		u.attachmentName.SetText(name)
		return
	}
	u.selectEditorAttachment(name)
	if u.invalidate != nil {
		u.invalidate()
	}
}

func (u *ui) selectedAttachmentRowKey() (string, bool) {
	row := u.attachmentImportSelection
	if !row.valid {
		return "", false
	}
	if row.displayed != u.attachmentName.Text() {
		// An edit supplies a name for Add, not a selection for Replace,
		// Export, or Remove. Only picking a row can reestablish it.
		u.attachmentImportSelection = attachmentImportSelection{}
		return "", false
	}
	return row.key, true
}

func (u *ui) attachmentActionKey() (string, bool) {
	if u.attachmentPickerEnabled {
		return u.selectedAttachmentRowKey()
	}
	return strings.TrimSpace(u.attachmentName.Text()), true
}

func (u *ui) attachmentRowLabel(name string) string {
	if u.attachmentPickerEnabled {
		return fmt.Sprintf("%q", name)
	}
	return name
}

func (u *ui) attachmentImportName(action attachmentImportAction) (string, bool) {
	if action == replaceAttachmentFromFile {
		return u.selectedAttachmentRowKey()
	}
	return strings.TrimSpace(u.attachmentName.Text()), true
}

func usesAttachmentDocumentPicker() bool {
	return runtime.GOOS == "android"
}

func (u *ui) startAttachmentAction(action attachmentImportAction) {
	if u.attachmentPickerEnabled {
		// Do not fall back to the vault explorer or a raw path. Neither is a
		// one-shot Android attachment transport.
		u.startAttachmentImport(action, func(ctx context.Context) (io.ReadCloser, error) {
			return platform.ChooseReadDocument(ctx, platform.DocumentReadOptions{})
		})
		return
	}
	if action == replaceAttachmentFromFile {
		u.runAction("replace attachment", u.replaceAttachmentAction)
		return
	}
	u.runAction("add attachment", u.addAttachmentAction)
}

func (u *ui) startAttachmentImport(action attachmentImportAction, choose attachmentDocumentPicker) {
	if u.loadingMessage != "" {
		return
	}
	target, err := u.captureAttachmentImportTarget(action)
	if err != nil {
		u.runAction(string(action), func() error { return err })
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	results := make(chan attachmentImportResult, 1)
	u.pendingAttachmentImport = pendingAttachmentImport{cancel: cancel, action: action, target: target, results: results}
	u.loadingMessage = actionLoadingLabel(string(action))
	u.loadingActionLabel = string(action)
	u.state.ErrorMessage = ""
	u.state.StatusMessage = ""
	u.statusExpiresAt = time.Time{}

	// The worker holds neither the editor nor the vault session.
	invalidate := u.invalidate
	go func() {
		doc, err := readPickedAttachment(ctx, choose)
		results <- attachmentImportResult{doc: doc, err: err}
		// Cancellation drains an already queued result. If it ran before
		// the send, the worker drains instead. Only the receiver owns the bytes.
		if ctx.Err() != nil {
			discardAttachmentImportResult(results)
			return
		}
		if invalidate != nil {
			invalidate()
		}
	}()
}

func discardAttachmentImportResult(results <-chan attachmentImportResult) {
	select {
	case result := <-results:
		clear(result.doc.content[:cap(result.doc.content)])
	default:
	}
}

func (u *ui) cancelAttachmentImport() {
	pending := u.pendingAttachmentImport
	if pending.cancel == nil {
		return
	}
	u.pendingAttachmentImport = pendingAttachmentImport{}
	pending.cancel()
	discardAttachmentImportResult(pending.results)
	u.loadingMessage = ""
	u.loadingActionLabel = ""
}

func (u *ui) processAttachmentImportResult() bool {
	pending := u.pendingAttachmentImport
	select {
	case result := <-pending.results:
		u.cancelAttachmentImport()
		defer clear(result.doc.content[:cap(result.doc.content)])
		err := u.applyPickedAttachment(pending.action, pending.target, result.doc, result.err)
		switch {
		case err == nil:
			u.state.ErrorMessage = ""
			u.syncAutofillCache()
		case errors.Is(err, errAttachmentImportAbandoned):
			// Cancellation, retirement, or a no-op replacement.
		default:
			u.state.StatusMessage = ""
			u.statusExpiresAt = time.Time{}
			if errors.Is(err, webdav.ErrWriteUnconfirmed) {
				u.state.ErrorMessage = "Could not confirm the remote attachment save. The open vault was not updated. Reopen the remote vault and check the attachment before retrying."
			} else {
				u.state.ErrorMessage = u.describeActionError(string(pending.action), err)
			}
		}
		return true
	default:
		return false
	}
}

func (u *ui) captureAttachmentImportTarget(action attachmentImportAction) (attachmentImportTarget, error) {
	if err := u.checkAttachmentImportDraft(action); err != nil {
		return attachmentImportTarget{}, err
	}
	if err := u.state.CheckAttachmentImportStorage(); err != nil {
		return attachmentImportTarget{}, err
	}
	entry, ok := u.state.SelectedEntryInSection()
	if !ok {
		return attachmentImportTarget{}, vault.ErrEntryNotFound
	}
	name, ok := u.attachmentImportName(action)
	if !ok {
		return attachmentImportTarget{}, errSelectAttachmentRow
	}
	target := attachmentImportTarget{
		session: u.state.Session, editors: u.entryEditors, entryID: entry.ID,
		name: name,
	}
	content, exists := entry.Attachments[target.name]
	switch {
	case action == replaceAttachmentFromFile:
		if !exists {
			return attachmentImportTarget{}, appstate.ErrAttachmentNotFound
		}
		target.original = sha256.Sum256(content)
	case exists:
		return attachmentImportTarget{}, appstate.ErrAttachmentAlreadyExists
	}
	return target, nil
}

func (u *ui) checkAttachmentImportDraft(action attachmentImportAction) error {
	if !u.editingEntry || u.state.Section != appstate.SectionEntries || u.isVaultLocked() {
		return errors.New("edit a saved entry before importing an attachment")
	}
	if u.hasUnsavedEntryChanges() || u.pendingEntryTransition.pending() {
		if action == replaceAttachmentFromFile {
			return errors.New("save or cancel the entry draft before replacing an attachment")
		}
		return errors.New("save or cancel the entry draft before adding an attachment")
	}
	return nil
}

func (u *ui) applyPickedAttachment(action attachmentImportAction, target attachmentImportTarget, doc pickedAttachment, pickErr error) error {
	if !u.currentAttachmentImportEntry(action, target) {
		return errAttachmentImportAbandoned
	}
	if pickErr != nil {
		return pickErr
	}
	replace := action == replaceAttachmentFromFile
	name := target.name
	if !replace && name == "" {
		name = doc.name
		if name == "" {
			return errors.New("the selected file has no usable filename; enter an attachment name and choose it again")
		}
	}
	changed, err := u.state.ImportAttachment(name, doc.content, replace)
	if err != nil {
		return err
	}
	if !changed {
		u.showStatusMessage("Selected attachment is unchanged.")
		return errAttachmentImportAbandoned // No success handling or cache write.
	}
	u.loadSelectedEntryIntoEditor()
	u.selectEditorAttachment(name)
	u.filter()
	if replace {
		u.showAttachmentImportStatus("Attachment replaced", doc.name)
	} else {
		u.showAttachmentImportStatus("Attachment added", doc.name)
	}
	return nil
}

func (u *ui) currentAttachmentImportEntry(action attachmentImportAction, target attachmentImportTarget) bool {
	name, selected := u.attachmentImportName(action)
	if u.state.Session != target.session || u.entryEditors != target.editors ||
		u.state.SelectedEntryID != target.entryID || !selected || name != target.name ||
		u.checkAttachmentImportDraft(action) != nil {
		return false
	}
	entry, ok := u.state.SelectedEntryInSection()
	if !ok {
		return false
	}
	if action == replaceAttachmentFromFile {
		original, exists := entry.Attachments[target.name]
		return exists && sha256.Sum256(original) == target.original
	}
	return true
}

func (u *ui) showAttachmentImportStatus(message, filename string) {
	if filename != "" {
		message += fmt.Sprintf(" from %q", filename)
	}
	u.showStatusMessage(message + ".")
}

type pickedAttachment struct {
	name    string
	content []byte
}

// choose must honor cancellation, and transfers sole ownership of any
// returned stream, even if launch cancellation raced with its completion.
func readPickedAttachment(ctx context.Context, choose attachmentDocumentPicker) (doc pickedAttachment, err error) {
	if ctx.Err() != nil {
		return pickedAttachment{}, errAttachmentImportAbandoned
	}
	file, err := choose(ctx)
	if file != nil {
		defer func() {
			if closeErr := file.Close(); closeErr != nil && err == nil {
				clear(doc.content[:cap(doc.content)])
				doc = pickedAttachment{}
				err = errors.New("could not close the selected attachment")
			}
		}()
	}
	if ctx.Err() != nil || errors.Is(err, errAttachmentImportAbandoned) ||
		errors.Is(err, platform.ErrDocumentReadCancelled) || errors.Is(err, context.Canceled) {
		return pickedAttachment{}, errAttachmentImportAbandoned
	}
	if err != nil || file == nil {
		return pickedAttachment{}, errors.New("could not open the selected attachment")
	}

	// No growing buffers or scratch copies. The returned slice owns the
	// entire allocation until it is applied or discarded.
	buffer := make([]byte, maxAttachmentBytes+1)
	n, err := readAttachmentBuffer(ctx, file, buffer)
	if err != nil {
		clear(buffer)
		return pickedAttachment{}, err
	}
	return pickedAttachment{name: attachmentDisplayName(file), content: buffer[:n]}, nil
}

func readAttachmentBuffer(ctx context.Context, file io.Reader, buffer []byte) (int, error) {
	var total int
	for total < len(buffer) {
		if ctx.Err() != nil {
			return 0, errAttachmentImportAbandoned
		}
		n, err := file.Read(buffer[total:])
		total += n
		if ctx.Err() != nil {
			return 0, errAttachmentImportAbandoned
		}
		if total == len(buffer) {
			break
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil || n == 0 {
			return 0, errors.New("could not read the selected attachment")
		}
	}
	return 0, fmt.Errorf("attachment too large: exceeds %d byte limit", maxAttachmentBytes)
}

func attachmentDisplayName(file io.ReadCloser) string {
	named, ok := file.(interface{ Name() string })
	if !ok {
		return ""
	}
	name := named.Name()
	if !utf8.ValidString(name) || strings.ContainsAny(name, `/\:`) ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return ""
	}
	name = strings.TrimSpace(name)
	if name == "." || name == ".." || len(name) > 255 {
		return ""
	}
	return name
}
