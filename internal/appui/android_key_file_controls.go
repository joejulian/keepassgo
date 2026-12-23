package appui

import (
	"context"
	"errors"
	"strings"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func (u *ui) refreshAndroidKeyFileTarget() {
	f := u.androidKeyFiles
	if f == nil {
		return
	}
	target := keyFileTarget{
		path: strings.TrimSpace(u.vaultPath.Text()),
	}
	switch {
	case u.isVaultLocked():
		target.kind = keyFileUnlock
	case !u.shouldShowLifecycleSetup():
		target = keyFileTarget{}
	case u.lifecycleMode == "remote":
		target.kind = keyFileOpenRemote
		target.baseURL = strings.TrimSpace(u.remoteBaseURL.Text())
		target.remotePath = strings.TrimSpace(u.remotePath.Text())
		target.username = strings.TrimSpace(u.remoteUsername.Text())
		if binding, ok := u.selectedVaultRemoteBinding(); ok {
			target.path = binding.LocalVaultPath
			target.profileID = binding.RemoteProfileID
			target.credentialEntryID = binding.CredentialEntryID
		}
	case target.path == "":
		target = keyFileTarget{kind: keyFileCreate, path: u.saveAsTargetPath()}
	default:
		target.kind = keyFileOpenLocal
	}
	f.setTarget(target)
}

func (u *ui) updateAndroidKeyFileTargetInputs(gtx layout.Context) {
	if u.androidKeyFiles == nil {
		return
	}
	for _, editor := range []*widget.Editor{&u.vaultPath, &u.saveAsPath, &u.remoteBaseURL, &u.remotePath, &u.remoteUsername} {
		for {
			if _, ok := editor.Update(gtx); !ok {
				break
			}
			u.refreshAndroidKeyFileTarget()
		}
	}
	u.refreshAndroidKeyFileTarget()
}

func (u *ui) startAndroidKeyFilePicker() {
	f := u.androidKeyFiles
	if f.choose == nil || u.loadingMessage != "" {
		return
	}
	u.refreshAndroidKeyFileTarget()
	ctx, request := f.beginPick()
	if request == nil {
		return
	}
	u.state.ErrorMessage = ""
	invalidate := u.invalidate
	context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			f.expirePick(request)
			if invalidate != nil {
				invalidate()
			}
		}
	})
	go func() {
		f.publishPick(request, readPickedKeyFile(ctx, f.choose))
		if invalidate != nil {
			invalidate()
		}
	}()
}

func (u *ui) applyAndroidKeyFilePick() {
	if f := u.androidKeyFiles; f != nil {
		u.refreshAndroidKeyFileTarget()
		if err := f.applyPick(); err != nil {
			u.state.ErrorMessage = u.describeActionError("choose key file", err)
		}
	}
}

func (u *ui) androidKeyFilePickerPending() bool {
	if f := u.androidKeyFiles; f != nil {
		_, pending, _ := f.presentation()
		return pending
	}
	return false
}

func (u *ui) androidKeyFileActionBlocked() bool {
	if f := u.androidKeyFiles; f != nil {
		_, pending, ready := f.presentation()
		return pending || !ready || u.loadingMessage != ""
	}
	return false
}

func (u *ui) androidKeyFileControl(gtx layout.Context) layout.Dimensions {
	f := u.androidKeyFiles
	name, pending, ready := f.presentation()
	enabled := ready && u.loadingMessage == ""
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			lbl := material.Label(u.theme, unit.Sp(12), "Key File (Optional)")
			lbl.Color = mutedColor
			return lbl.Layout(gtx)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			if name == "" {
				return layout.Dimensions{}
			}
			lbl := material.Body1(u.theme, "Selected: "+name)
			lbl.MaxLines = 2
			return lbl.Layout(gtx)
		}),
		layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if pending {
						return passiveTonedButton(gtx, u.theme, "Choosing Key File…")
					}
					if !enabled {
						return passiveTonedButton(gtx, u.theme, "Choose Key File")
					}
					return tonedButton(gtx, u.theme, &u.pickKeyFile, "Choose Key File")
				}),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					if !f.canRemove() || !enabled {
						return layout.Dimensions{}
					}
					return layout.Inset{Left: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
						return tonedButton(gtx, u.theme, &u.removeKeyFile, "Remove Key File")
					})
				}),
			)
		}),
	)
}

func (u *ui) lifecycleMasterKey(action keyFileAction) (vault.MasterKey, *keyFileUse, error) {
	if u.androidKeyFiles == nil {
		key, err := u.currentMasterKey()
		return key, nil, err
	}
	u.refreshAndroidKeyFileTarget()
	data, use, err := u.androidKeyFiles.keyFor(action)
	if err != nil {
		return vault.MasterKey{}, nil, err
	}
	password := u.masterPassword.Text()
	if password == "" && len(data) == 0 {
		return vault.MasterKey{}, nil, errors.New("master password or key file is required")
	}
	return vault.MasterKey{Password: password, KeyFileData: data}, use, nil
}

func (u *ui) synchronousLifecycleKey(action keyFileAction) (vault.MasterKey, func(), error) {
	key, use, err := u.lifecycleMasterKey(action)
	if use == nil {
		return key, func() {}, err
	}
	release := func() { clear(key.KeyFileData) }
	if _, ok := u.androidKeyFiles.claimUse(use); !ok {
		release()
		return vault.MasterKey{}, func() {}, errKeyFileExpired
	}
	return key, release, nil
}

// trackPrepared registers the session's temporary clone and returns the
// function to wipe it once ApplyPrepared has made the live manager's copy.
type trackPrepared func([]byte) func()

func (u *ui) runBackgroundKeyAction(label string, key vault.MasterKey, use *keyFileUse, prepare func(trackPrepared) (func() error, error)) {
	f := u.androidKeyFiles
	u.runBackgroundAction(label, func() (func() error, error) {
		if use == nil {
			return prepare(func([]byte) func() { return func() {} })
		}
		defer clear(key.KeyFileData) // Only the worker owns the input clone.
		apply, err := prepare(func(data []byte) func() {
			f.holdPrepared(use, data)
			return func() { clear(data) }
		})
		if err != nil {
			prepared, _ := f.claimUse(use)
			clear(prepared)
			return nil, err
		}
		return func() error {
			u.refreshAndroidKeyFileTarget()
			prepared, ok := f.claimUse(use)
			if !ok {
				return errKeyFileExpired
			}
			defer clear(prepared)
			f.clear()
			return apply()
		}, nil
	})
}
