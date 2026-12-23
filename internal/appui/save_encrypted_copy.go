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

	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget/material"
	"gioui.org/x/explorer"
	"git.julianfamily.org/keepassgo/internal/session"
)

var errNoCopyPicker = errors.New("no desktop save picker available")

func (u *ui) canSaveEncryptedCopy(goos string) bool {
	return (goos == "linux" || goos == "windows") && u.hasOpenVault() && !u.isVaultLocked()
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
	if !u.canSaveEncryptedCopy(goos) || u.loadingMessage != "" {
		return
	}
	u.mainMenuOpen = false
	u.runAction("save encrypted copy", func() error {
		if err := u.checkEncryptedCopySource(); err != nil {
			return err
		}
		path, err := pick(goos)
		if errors.Is(err, errNoCopyPicker) {
			u.copyDestination.SingleLine = true
			u.copyDestination.SetText("")
			u.copyDestinationOpen = true
			// Opening the manual destination form is not a successful save.
			return explorer.ErrUserDecline
		}
		if err != nil {
			return err
		}
		return u.saveEncryptedCopyTo(path)
	})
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

func (u *ui) saveEncryptedCopyTo(path string) error {
	if err := u.checkEncryptedCopySource(); err != nil {
		return err
	}
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".kdbx") {
		return errors.New("choose an absolute destination path ending in .kdbx")
	}
	volume := filepath.VolumeName(path)
	if runtime.GOOS == "windows" && (len(volume) != 2 || strings.Contains(path[len(volume):], ":")) {
		return errors.New("choose a local Windows drive and a .kdbx filename")
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open destination folder: %w", err)
	}
	if !dir.IsDir() {
		return errors.New("the destination folder is not a directory")
	}
	// A missing file can still have a device-local association. Don't
	// publish a copy where it could inherit a previous vault's binding.
	for _, record := range u.recentRemotes {
		if sameCopyTarget(path, dir, record.LocalVaultPath) {
			return errors.New("choose a destination without an existing remote sync association")
		}
	}
	if sameCopyTarget(path, dir, u.vaultPath.Text()) {
		return errors.New("choose a destination other than the active vault")
	}
	err = u.state.SaveEncryptedCopy(path)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("destination already exists; choose a new filename: %w", err)
	}
	return err
}

func sameCopyTarget(path string, dir os.FileInfo, boundPath string) bool {
	boundPath = strings.TrimSpace(boundPath)
	if boundPath == "" || !strings.EqualFold(filepath.Base(boundPath), filepath.Base(path)) {
		return false
	}
	boundDir, err := os.Stat(filepath.Dir(boundPath))
	return err == nil && os.SameFile(dir, boundDir)
}

func (u *ui) handleEncryptedCopyDialog(gtx layout.Context) {
	if !u.copyDestinationOpen {
		return
	}
	if u.isVaultLocked() || u.cancelEncryptedCopy.Clicked(gtx) {
		u.closeEncryptedCopyDialog()
		return
	}
	if u.confirmEncryptedCopy.Clicked(gtx) {
		u.runAction("save encrypted copy", func() error {
			if err := u.saveEncryptedCopyTo(u.copyDestination.Text()); err != nil {
				return err
			}
			u.closeEncryptedCopyDialog()
			return nil
		})
	}
}

func (u *ui) closeEncryptedCopyDialog() {
	u.copyDestinationOpen = false
	u.copyDestination.SetText("")
}

func (u *ui) encryptedCopyDialog(gtx layout.Context) layout.Dimensions {
	if !u.copyDestinationOpen {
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
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(material.H6(u.theme, "Save Encrypted Copy").Layout),
		layout.Rigid(material.Body1(u.theme, "Enter a full path to a new .kdbx file. The copy includes saved remote profiles, but is not linked to automatic sync.").Layout),
		layout.Rigid(material.Editor(u.theme, &u.copyDestination, "Destination path").Layout),
		layout.Rigid(material.Body2(u.theme, u.state.ErrorMessage).Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{}.Layout(gtx,
				layout.Rigid(material.Button(u.theme, &u.cancelEncryptedCopy, "Cancel").Layout),
				layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
				layout.Rigid(material.Button(u.theme, &u.confirmEncryptedCopy, "Save Copy").Layout),
			)
		}),
	)
}
