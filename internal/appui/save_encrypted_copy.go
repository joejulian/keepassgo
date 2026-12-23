package appui

import (
	"errors"
	"fmt"
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"
	"git.julianfamily.org/keepassgo/internal/session"
)

var errNoCopyPicker = errors.New("no desktop save picker available")

// Only the central vault owner (#134) may wire this adapter. Begin captures
// source identity, not vault contents; finish must revalidate it and publish
// under that same owner. Neither operation may hold ownership across the picker.
type beginEncryptedCopy func() (finishEncryptedCopy, error)

// The validated directory is borrowed for this synchronous call only.
type finishEncryptedCopy func(parent *os.Root, name string) error

type encryptedCopyForm struct {
	destination widget.Editor
	confirm     widget.Clickable
	cancel      widget.Clickable
	finish      finishEncryptedCopy
}

func (u *ui) canSaveEncryptedCopy(goos string) bool {
	// Windows needs a separately reviewed private staging and ACL design.
	return goos == "linux" && u.beginEncryptedCopy != nil && u.hasOpenVault() && !u.isVaultLocked()
}

func pickEncryptedCopyDestination(goos string) (string, error) {
	return pickEncryptedCopyDestinationWith(goos, func(name string, args ...string) (string, error) {
		return runPathPicker(parseCopyPickerPath, name, args...)
	})
}

func pickEncryptedCopyDestinationWith(goos string, run func(string, ...string) (string, error)) (string, error) {
	// The existing path-only adapter is Linux-only. Explorer's CreateFile
	// returns a writer, which cannot participate in atomic no-replace publish.
	if goos != "linux" {
		return "", errNoCopyPicker
	}
	path, first := run("kdialog", "--getsavefilename", "vault-copy.kdbx", "*.kdbx", "--title", "Save Encrypted Copy")
	if first == nil || errors.Is(first, explorer.ErrUserDecline) {
		return path, first
	}
	path, second := run("zenity", "--file-selection", "--save", "--filename=vault-copy.kdbx", "--title=Save Encrypted Copy")
	if second == nil || errors.Is(second, explorer.ErrUserDecline) {
		return path, second
	}
	if errors.Is(first, exec.ErrNotFound) && errors.Is(second, exec.ErrNotFound) {
		return "", errNoCopyPicker
	}
	return "", fmt.Errorf("could not open the save picker: %w", errors.Join(first, second))
}

func parseCopyPickerPath(output []byte) (string, error) {
	path := strings.TrimSuffix(string(output), "\n")
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\r\n\x00") {
		return "", errors.New("save picker did not return one absolute file path")
	}
	return path, nil
}

func (u *ui) startSaveEncryptedCopy(goos string, pick func(string) (string, error)) {
	if !u.canSaveEncryptedCopy(goos) || u.loadingMessage != "" || u.copyDialog != nil {
		return
	}
	u.mainMenuOpen = false
	u.state.ErrorMessage = ""
	if err := u.checkEncryptedCopySource(); err != nil {
		u.reportEncryptedCopy(err)
		return
	}
	finish, err := u.beginEncryptedCopy()
	if err != nil {
		u.reportEncryptedCopy(err)
		return
	}
	if finish == nil {
		u.reportEncryptedCopy(errors.New("encrypted copy owner did not authorize a source"))
		return
	}
	path, err := pick(goos)
	if errors.Is(err, errNoCopyPicker) {
		u.copyDialog = &encryptedCopyForm{finish: finish}
		u.copyDialog.destination.SingleLine = true
		return
	}
	if err == nil {
		err = u.saveEncryptedCopyTo(path, finish)
	}
	u.reportEncryptedCopy(err)
}

func (u *ui) reportEncryptedCopy(err error) {
	switch {
	case err == nil:
		u.state.ErrorMessage = ""
		u.showStatusMessage("save encrypted copy complete")
	case !errors.Is(err, explorer.ErrUserDecline):
		u.state.ErrorMessage = err.Error()
	}
}

func (u *ui) checkEncryptedCopySource() error {
	if u.isVaultLocked() {
		return session.ErrLocked
	}
	if !u.hasOpenVault() {
		return errors.New("open a vault before saving an encrypted copy")
	}
	if u.hasUnsavedEntryChanges() {
		return errors.New("save or cancel the entry draft before saving an encrypted copy")
	}
	return nil
}

func (u *ui) saveEncryptedCopyTo(path string, finish finishEncryptedCopy) error {
	if err := u.checkEncryptedCopySource(); err != nil {
		return err
	}
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".kdbx") {
		return errors.New("choose an absolute destination path ending in .kdbx")
	}
	// Split without cleaning: symlink/.. must resolve the way the OS sees it.
	// Hold that directory open so validation and publication cannot be split
	// by replacing or retargeting a component of the path.
	parentPath, name := filepath.Split(path)
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return fmt.Errorf("open destination folder: %w", err)
	}
	defer parent.Close()
	dir, err := parent.Stat(".")
	if err != nil {
		return fmt.Errorf("open destination folder: %w", err)
	}
	// A missing file can still have a device-local association. Don't
	// publish a copy where it could inherit a previous vault's binding.
	for _, record := range u.recentRemotes {
		if sameCopyTarget(name, dir, record.LocalVaultPath) {
			return errors.New("choose a destination without an existing remote sync association")
		}
	}
	if sameCopyTarget(name, dir, u.vaultPath.Text()) {
		return errors.New("choose a destination other than the active vault")
	}
	err = finish(parent, name)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("destination already exists; choose a new filename: %w", err)
	}
	return err
}

func sameCopyTarget(name string, dir os.FileInfo, boundPath string) bool {
	boundParent, boundName := filepath.Split(strings.TrimSpace(boundPath))
	if !strings.EqualFold(boundName, name) {
		return false
	}
	if boundParent == "" {
		boundParent = "."
	}
	boundDir, err := os.Stat(boundParent)
	return err == nil && os.SameFile(dir, boundDir)
}

// Evaluate before background input. A dialog present at frame start owns the
// entire frame, even when it closes; the next frame restores background input.
func (u *ui) updateEncryptedCopyFrame(gtx layout.Context) bool {
	if u.copyDialog != nil {
		u.handleEncryptedCopyDialog(gtx)
		if u.copyDialog == nil {
			gtx.Execute(key.FocusCmd{})
			gtx.Execute(op.InvalidateCmd{})
		}
		return true
	}
	return false
}

func (u *ui) maybeOpenEncryptedCopy(gtx layout.Context) bool {
	if u.loadingMessage == "" && u.saveEncryptedCopy.Clicked(gtx) {
		u.startSaveEncryptedCopy(runtime.GOOS, pickEncryptedCopyDestination)
		if u.copyDialog != nil {
			gtx.Execute(key.FocusCmd{Tag: &u.copyDialog.destination})
			gtx.Execute(op.InvalidateCmd{})
			return true
		}
	}
	return false
}

func (u *ui) handleEncryptedCopyDialog(gtx layout.Context) {
	form := u.copyDialog
	if u.isVaultLocked() || !u.hasOpenVault() || form.cancel.Clicked(gtx) {
		u.copyDialog = nil
		return
	}
	if form.confirm.Clicked(gtx) && u.loadingMessage == "" {
		err := u.saveEncryptedCopyTo(form.destination.Text(), form.finish)
		u.reportEncryptedCopy(err)
		if err == nil || errors.Is(err, session.ErrStaleEncryptedCopySource) ||
			errors.Is(err, session.ErrLocked) || errors.Is(err, explorer.ErrUserDecline) {
			u.copyDialog = nil
		}
	}
}

func (u *ui) encryptedCopyDialog(gtx layout.Context) layout.Dimensions {
	if u.copyDialog == nil {
		return layout.Dimensions{}
	}
	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			paint.FillShape(gtx.Ops, color.NRGBA{A: 90}, clip.Rect{Max: gtx.Constraints.Max}.Op())
			return layout.Dimensions{Size: gtx.Constraints.Max}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(520)))
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return card(gtx, u.encryptedCopyDialogContent)
			})
		}),
	)
}

func (u *ui) encryptedCopyDialogContent(gtx layout.Context) layout.Dimensions {
	form := u.copyDialog
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(material.H6(u.theme, "Save Encrypted Copy").Layout),
		layout.Rigid(material.Body1(u.theme, "Enter a full path to a new .kdbx file. The copy includes saved remote profiles, but is not linked to automatic sync.").Layout),
		layout.Rigid(material.Editor(u.theme, &form.destination, "Destination path").Layout),
		layout.Rigid(material.Body2(u.theme, u.state.ErrorMessage).Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{}.Layout(gtx,
				layout.Rigid(material.Button(u.theme, &form.cancel, "Cancel").Layout),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
				layout.Rigid(material.Button(u.theme, &form.confirm, "Save Copy").Layout),
			)
		}),
	)
}
