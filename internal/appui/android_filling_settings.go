package appui

import (
	"errors"
	"fmt"

	"gioui.org/layout"
	"gioui.org/unit"
)

type fillingSettingsOpener interface {
	Open() error
}

func (u *ui) openAndroidFillingSettingsAction() error {
	if u.fillingSettings == nil {
		return errors.New("android filling setup is unavailable")
	}
	if err := u.fillingSettings.Open(); err != nil {
		return fmt.Errorf("open Android filling setup: %w", err)
	}
	return nil
}

func (u *ui) androidFillingSettingsCard(gtx layout.Context) layout.Dimensions {
	if u.fillingSettings == nil {
		return layout.Dimensions{}
	}
	return u.settingsPreferenceCard(
		gtx,
		"Android Filling",
		"Select KeePassGO Autofill and find the Accessibility Fill and Fill Keyboard fallbacks for apps that do not expose usable autofill fields.",
		func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &u.openAndroidFillingSettings, "Open Android Filling Setup")
		},
	)
}

func (u *ui) lifecycleAndroidFillingSettings(gtx layout.Context) layout.Dimensions {
	if u.fillingSettings == nil {
		return layout.Dimensions{}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
		layout.Rigid(u.androidFillingSettingsCard),
	)
}
