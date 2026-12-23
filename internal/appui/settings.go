package appui

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	editormodel "git.julianfamily.org/keepassgo/internal/appui/editor"
	headerlayout "git.julianfamily.org/keepassgo/internal/appui/header/layout"
	"git.julianfamily.org/keepassgo/internal/appui/platform"
	settingsmodel "git.julianfamily.org/keepassgo/internal/appui/settings"
	"git.julianfamily.org/keepassgo/internal/vault"
)

const (
	displayDensityDense       = settingsmodel.DisplayDensityDense
	displayDensityComfortable = settingsmodel.DisplayDensityComfortable

	contrastStandard = settingsmodel.ContrastStandard
	contrastHigh     = settingsmodel.ContrastHigh

	keyboardFocusStandard  = settingsmodel.KeyboardFocusStandard
	keyboardFocusProminent = settingsmodel.KeyboardFocusProminent
)

type accessibilityPreferences = settingsmodel.AccessibilityPreferences

type settingsFile struct {
	Sync   syncSettings   `json:"sync,omitempty"`
	Mobile mobileSettings `json:"mobile,omitempty"`
	Debug  debugSettings  `json:"debug,omitempty"`
}

type mobileSettings struct {
	SuffixQuickUnlock bool `json:"suffixQuickUnlock,omitempty"`
}

type syncSettings struct {
	SourceDefault    string `json:"sourceDefault,omitempty"`
	DirectionDefault string `json:"directionDefault,omitempty"`
	AutoSaveRemote   bool   `json:"autoSaveRemote,omitempty"`
}

type debugSettings struct {
	LogHeaderBounds bool `json:"logHeaderBounds,omitempty"`
}

type legacySyncPreferences struct {
	SyncSourceDefault    string `json:"syncSourceDefault,omitempty"`
	SyncDirectionDefault string `json:"syncDirectionDefault,omitempty"`
}

type choiceSpec struct {
	Click  *widget.Clickable
	Label  string
	Active bool
}

type focusAppearance struct {
	BorderColor  color.NRGBA
	OutlineColor color.NRGBA
	OutlineWidth int
	MinHeight    int
}

func defaultAccessibilityPreferences() accessibilityPreferences {
	return settingsmodel.DefaultAccessibilityPreferences()
}

func displayDensityForDenseLayout(dense bool) string {
	return settingsmodel.DisplayDensityForDenseLayout(dense)
}

func normalizeAccessibilityPreferences(prefs accessibilityPreferences) accessibilityPreferences {
	return settingsmodel.NormalizeAccessibilityPreferences(prefs)
}

func (u *ui) applyAccessibilityPreferences(prefs accessibilityPreferences) {
	normalized := normalizeAccessibilityPreferences(prefs)
	u.denseLayout = normalized.DisplayDensity == displayDensityDense
	u.accessibilityPrefs = normalized
}

func fieldFocusAppearance(metric unit.Metric, prefs accessibilityPreferences, focused bool) focusAppearance {
	prefs = normalizeAccessibilityPreferences(prefs)
	appearance := focusAppearance{
		BorderColor:  color.NRGBA{R: 202, G: 194, B: 180, A: 255},
		OutlineColor: color.NRGBA{A: 0},
		OutlineWidth: max(1, metric.Dp(unit.Dp(1))),
		MinHeight:    metric.Dp(unit.Dp(44)),
	}
	if prefs.DisplayDensity == displayDensityComfortable {
		appearance.MinHeight = metric.Dp(unit.Dp(52))
	}
	if prefs.Contrast == contrastHigh {
		appearance.BorderColor = color.NRGBA{R: 108, G: 101, B: 90, A: 255}
	}
	if focused {
		appearance.BorderColor = accentColor
		appearance.OutlineColor = color.NRGBA{R: 28, G: 83, B: 63, A: 72}
		appearance.OutlineWidth = max(2, metric.Dp(unit.Dp(2)))
		if prefs.Contrast == contrastHigh {
			appearance.BorderColor = color.NRGBA{R: 16, G: 60, B: 44, A: 255}
			appearance.OutlineColor = color.NRGBA{R: 20, G: 74, B: 55, A: 124}
		}
		if prefs.KeyboardFocus == keyboardFocusProminent {
			appearance.OutlineWidth = max(3, metric.Dp(unit.Dp(3)))
			appearance.OutlineColor = color.NRGBA{R: 20, G: 74, B: 55, A: 148}
		}
	}
	return appearance
}

func buttonFocusColors(prefs accessibilityPreferences, focused bool) (background color.NRGBA, text color.NRGBA) {
	prefs = normalizeAccessibilityPreferences(prefs)
	background = color.NRGBA{R: 231, G: 239, B: 235, A: 255}
	text = accentColor
	if prefs.Contrast == contrastHigh {
		background = color.NRGBA{R: 225, G: 235, B: 230, A: 255}
		text = color.NRGBA{R: 19, G: 57, B: 43, A: 255}
	}
	if focused {
		background = color.NRGBA{R: 214, G: 229, B: 221, A: 255}
		if prefs.Contrast == contrastHigh || prefs.KeyboardFocus == keyboardFocusProminent {
			background = color.NRGBA{R: 202, G: 222, B: 212, A: 255}
		}
	}
	return background, text
}

func (u *ui) accessibilityLabel(id focusID) string {
	switch {
	case id == focusSearch:
		return "Search vault"
	case id == focusKeepEditingEntry:
		return "Keep editing the current entry"
	case id == focusDiscardEntryChanges:
		return "Discard changes and continue"
	case id == focusSaveEntryChanges:
		return "Save changes and continue"
	case strings.HasPrefix(string(id), "breadcrumb:"):
		index := focusIndex(id)
		crumbs := u.breadcrumbLabels()
		if index >= 0 && index < len(crumbs) {
			return fmt.Sprintf("Navigate to %s", crumbs[index])
		}
	case strings.HasPrefix(string(id), "list:"):
		index := focusIndex(id)
		if index >= 0 && index < len(u.visible) {
			return fmt.Sprintf("Select entry %s", u.visible[index].Title)
		}
	case strings.HasPrefix(string(id), "detail:"):
		name := strings.TrimPrefix(string(id), "detail:")
		return fmt.Sprintf("Edit %s", detailFieldLabel(detailField(name)))
	}
	return ""
}

func drawFocusOutline(gtx layout.Context, appearance focusAppearance, size image.Point) layout.Dimensions {
	if appearance.OutlineColor.A == 0 || appearance.OutlineWidth <= 0 {
		return layout.Dimensions{Size: size}
	}

	width := appearance.OutlineWidth
	paint.FillShape(gtx.Ops, appearance.OutlineColor, clip.Rect{Max: image.Pt(size.X, width)}.Op())
	paint.FillShape(gtx.Ops, appearance.OutlineColor, clip.Rect{Min: image.Pt(0, size.Y-width), Max: image.Pt(size.X, size.Y)}.Op())
	paint.FillShape(gtx.Ops, appearance.OutlineColor, clip.Rect{Max: image.Pt(width, size.Y)}.Op())
	paint.FillShape(gtx.Ops, appearance.OutlineColor, clip.Rect{Min: image.Pt(size.X-width, 0), Max: image.Pt(size.X, size.Y)}.Op())
	return layout.Dimensions{Size: size}
}

func (u *ui) isFocused(id focusID) bool {
	return u.keyboardFocus == id
}

func detailFieldLabel(field detailField) string {
	return editormodel.Label(field)
}

func (u *ui) resetSettingsSecurityEditors(settings vault.SecuritySettings) {
	// SetText alone records an undo entry; use new editor identities as well.
	u.settingsCipher = &widget.Editor{SingleLine: true}
	u.settingsKDF = &widget.Editor{SingleLine: true}
	u.settingsCipher.SetText(settings.Cipher)
	u.settingsKDF.SetText(settings.KDF)
}

func (u *ui) loadSettingsDraft() {
	u.settingsDraftGeneration = u.vaultSelectionGeneration
	u.clearSettingsSaveError()
	settings, _ := u.state.SecuritySettings() // Empty fields if the session does not expose settings.
	u.resetSettingsSecurityEditors(settings)
	u.resetSettingsCheckboxes()
}

func (u *ui) resetSettingsCheckboxes() {
	u.loadSettingsFormFromPreferences()
	u.settingsDebugHeaderBounds.Value = u.debugLogHeaderBounds
	u.settingsAutoSaveRemote.Value = u.autoSaveRemote
	u.settingsMobileSuffixQuickUnlock.Value = u.mobileSuffixQuickUnlock
}

var errSettingsVaultChanged = errors.New("vault selection changed; reopen Settings to start a new draft")

// Call at selection/attachment time, before downstream work that can fail.
func (u *ui) settingsVaultSelectionChanged() {
	u.vaultSelectionGeneration++
	if u.securityDialogOpen {
		u.resetSettingsSecurityEditors(vault.SecuritySettings{})
		u.resetSettingsCheckboxes()
		u.clearSettingsSaveError()
		u.settingsSaveError = errSettingsVaultChanged.Error()
	}
}

func (u *ui) dismissSettingsDraft() {
	u.securityDialogOpen = false
	u.clearSettingsSaveError()
	u.resetSettingsSecurityEditors(vault.SecuritySettings{})
	u.resetSettingsCheckboxes()
}

func (u *ui) clearSettingsSaveError() {
	if u.state.ErrorMessage == u.settingsSaveError {
		u.state.ErrorMessage = ""
	}
	u.settingsSaveError = ""
}

func (u *ui) saveSecuritySettingsAction() error {
	if u.settingsDraftGeneration != u.vaultSelectionGeneration {
		return errSettingsVaultChanged
	}
	if err := u.applyVaultSecuritySettings(); err != nil {
		return err
	}
	u.loadSecuritySettingsFromSession()

	// Commit each independent store in order. Do not apply its draft to
	// runtime state before the write succeeds, or a later live save could
	// unintentionally persist changes the user thought were discarded.
	settings := u.currentSettings()
	settings.Sync.AutoSaveRemote = u.settingsAutoSaveRemote.Value
	settings.Mobile.SuffixQuickUnlock = u.settingsMobileSuffixQuickUnlock.Value
	settings.Debug.LogHeaderBounds = u.settingsDebugHeaderBounds.Value
	if err := u.saveSettings(settings); err != nil {
		return fmt.Errorf("any vault security changes were applied; sync, mobile, debug, and UI preferences are not saved: %w", err)
	}
	u.autoSaveRemote = settings.Sync.AutoSaveRemote
	u.mobileSuffixQuickUnlock = settings.Mobile.SuffixQuickUnlock
	u.state.AutoSaveRemote = u.autoSaveRemote
	u.debugLogHeaderBounds = settings.Debug.LogHeaderBounds
	if !u.debugLogHeaderBounds {
		u.lastHeaderBoundsLog = ""
	}
	prefs := u.currentUIPreferences()
	prefs.GroupControlsHidden = u.settingsGroupControls.Value
	prefs.LifecycleAdvancedHidden = u.settingsLifecycleAdvanced.Value
	prefs.HistoryHidden = u.settingsHistory.Value
	prefs.DenseLayout = u.settingsDenseLayout.Value
	prefs.DisplayDensity = displayDensityForDenseLayout(prefs.DenseLayout)
	if err := u.persistUIPreferences(prefs); err != nil {
		return fmt.Errorf("any vault security changes were applied and sync, mobile, and debug preferences were saved; UI preferences are not saved: %w", err)
	}
	u.groupControlsHidden = prefs.GroupControlsHidden
	u.lifecycleAdvancedHidden = prefs.LifecycleAdvancedHidden
	u.historyHidden = prefs.HistoryHidden
	accessibility := u.accessibilityPrefs
	accessibility.DisplayDensity = prefs.DisplayDensity
	u.applyAccessibilityPreferences(accessibility)
	u.dismissSettingsDraft()
	return nil
}

func (u *ui) applyVaultSecuritySettings() error {
	settings := vault.SecuritySettings{
		Cipher: strings.TrimSpace(u.settingsCipher.Text()),
		KDF:    strings.TrimSpace(u.settingsKDF.Text()),
	}
	current, err := u.state.SecuritySettings()
	if err != nil {
		return err
	}
	if settings.Cipher == "" {
		settings.Cipher = current.Cipher
	}
	if settings.KDF == "" {
		settings.KDF = current.KDF
	}
	if settings != current {
		return u.state.ConfigureSecurity(settings)
	}
	return nil
}

func (u *ui) loadSettings() {
	u.syncDefaultSourceMode = syncSourceLocal
	u.syncDefaultDirection = syncDirectionPull
	u.autoSaveRemote = false
	u.mobileSuffixQuickUnlock = false
	u.legacySyncDefaults = legacySyncPreferences{}
	u.loadLegacySyncDefaultsFromUIPreferences()

	if strings.TrimSpace(u.settingsPath) != "" {
		content, err := os.ReadFile(u.settingsPath)
		if err == nil {
			var settings settingsFile
			if json.Unmarshal(content, &settings) == nil {
				if settings.Sync.SourceDefault != "" {
					u.syncDefaultSourceMode = sanitizeSyncSourceMode(syncSourceMode(settings.Sync.SourceDefault))
				}
				if settings.Sync.DirectionDefault != "" {
					u.syncDefaultDirection = sanitizeSyncDirection(syncDirection(settings.Sync.DirectionDefault))
				}
				if settings.Sync.SourceDefault != "" && settings.Sync.DirectionDefault != "" {
					u.legacySyncDefaults = legacySyncPreferences{}
				}
				u.autoSaveRemote = settings.Sync.AutoSaveRemote
				u.mobileSuffixQuickUnlock = settings.Mobile.SuffixQuickUnlock
				u.state.AutoSaveRemote = u.autoSaveRemote
				u.debugLogHeaderBounds = settings.Debug.LogHeaderBounds
				return
			}
		}
	}

	u.state.AutoSaveRemote = u.autoSaveRemote
}

func (u *ui) loadLegacySyncDefaultsFromUIPreferences() {
	if strings.TrimSpace(u.uiPreferencesPath) == "" {
		return
	}
	content, err := os.ReadFile(u.uiPreferencesPath)
	if err != nil {
		return
	}
	var prefs legacySyncPreferences
	if err := json.Unmarshal(content, &prefs); err != nil {
		return
	}
	u.legacySyncDefaults = prefs
	u.syncDefaultSourceMode = sanitizeSyncSourceMode(syncSourceMode(prefs.SyncSourceDefault))
	u.syncDefaultDirection = sanitizeSyncDirection(syncDirection(prefs.SyncDirectionDefault))
}

func (u *ui) saveSettings(settings settingsFile) error {
	if strings.TrimSpace(u.settingsPath) == "" {
		return nil // No persistence path configured; keep any legacy fallback.
	}
	if err := writePreferencesFile(u.settingsPath, settings); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	u.legacySyncDefaults = legacySyncPreferences{}
	return nil
}

func (u *ui) currentSettings() settingsFile {
	return settingsFile{
		Sync: syncSettings{
			SourceDefault:    string(u.syncDefaultSourceMode),
			DirectionDefault: string(u.syncDefaultDirection),
			AutoSaveRemote:   u.autoSaveRemote,
		},
		Mobile: mobileSettings{
			SuffixQuickUnlock: u.mobileSuffixQuickUnlock,
		},
		Debug: debugSettings{
			LogHeaderBounds: u.debugLogHeaderBounds,
		},
	}
}

// Replace only one file at a time. A failed write must not truncate the
// previous preferences, especially a UI file still carrying legacy defaults.
func writePreferencesFile(path string, prefs any) error {
	content, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// As with the previous in-place write, follow symlinks and honor the
	// destination file's write permissions, not only those of its directory.
	if _, err := os.Lstat(path); err == nil {
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		current, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if err := current.Close(); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".keepassgo-preferences-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func (u *ui) maybeLogHeaderBounds(bounds headerButtonBounds) {
	if !u.debugLogHeaderBounds {
		return
	}
	line := bounds.logLine(u.mode)
	if line == u.lastHeaderBoundsLog {
		return
	}
	platform.LogInfo("KeePassGO", line)
	u.lastHeaderBoundsLog = line
}

func (u *ui) maybeLogHeaderMenuToggle(menu string, open bool) {
	if !u.debugLogHeaderBounds {
		return
	}
	platform.LogInfo("KeePassGO", fmt.Sprintf("keepassgo header-menu-toggle menu=%s open=%t", menu, open))
}

func (u *ui) maybeLogHeaderMenuPlacement(menu string, surface headerlayout.DropdownSurface, placement headerlayout.DropdownPlacement) {
	if !u.debugLogHeaderBounds {
		return
	}
	platform.LogInfo("KeePassGO", fmt.Sprintf(
		"keepassgo header-menu-placement menu=%s anchor=%d,%d origin=%d,%d size=%dx%d container=%d inset=%d,%d",
		menu,
		placement.Anchor.TriggerRightX,
		placement.Anchor.TriggerBottomY,
		placement.Origin.X,
		placement.Origin.Y,
		placement.Size.X,
		placement.Size.Y,
		surface.ContainerWidth,
		surface.LeftInset,
		surface.TopInset,
	))
}

func (u *ui) showStatusMessage(message string) {
	u.state.StatusMessage = message
	if u.accessibilityPrefs.ReducedMotion {
		u.statusExpiresAt = time.Time{}
		return
	}
	u.statusExpiresAt = u.now().Add(u.statusBannerTTL)
}

func (u *ui) settingsPreferenceCard(gtx layout.Context, title, detail string, body layout.Widget) layout.Dimensions {
	return sectionCard(gtx, u.theme, title, detail, body)
}

func settingsSummaryCard(gtx layout.Context, th *material.Theme, title, body string) layout.Dimensions {
	return compactCard(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				lbl := material.Label(th, unit.Sp(12), title)
				lbl.Color = mutedColor
				return lbl.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				lbl := material.Label(th, unit.Sp(13), body)
				lbl.Color = th.Fg
				return lbl.Layout(gtx)
			}),
		)
	})
}

func (u *ui) settingsChoiceRow(gtx layout.Context, choices ...choiceSpec) layout.Dimensions {
	children := make([]layout.FlexChild, 0, len(choices)*2)
	for i, choice := range choices {
		if i > 0 {
			children = append(children, layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout))
		}
		current := choice
		children = append(children, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return syncChoiceButton(gtx, u.theme, current.Click, current.Label, current.Active)
		}))
	}
	return layout.Flex{Spacing: layout.SpaceStart}.Layout(gtx, children...)
}

type listRowColors struct {
	Title     color.NRGBA
	Meta      color.NRGBA
	Secondary color.NRGBA
	Divider   color.NRGBA
	Fill      color.NRGBA
	Edge      color.NRGBA
}

func (u *ui) listRowColors(selected, focused, recycleBin bool) listRowColors {
	colors := listRowColors{
		Title:     accentColor,
		Meta:      color.NRGBA{R: 61, G: 60, B: 56, A: 255},
		Secondary: mutedColor,
		Divider:   color.NRGBA{R: 225, G: 219, B: 210, A: 255},
		Fill:      color.NRGBA{R: 231, G: 239, B: 235, A: 255},
		Edge:      color.NRGBA{R: 69, G: 118, B: 97, A: 255},
	}
	if selected {
		colors.Title = color.NRGBA{R: 19, G: 57, B: 43, A: 255}
		colors.Meta = color.NRGBA{R: 31, G: 53, B: 44, A: 255}
		colors.Secondary = color.NRGBA{R: 72, G: 88, B: 80, A: 255}
		colors.Divider = color.NRGBA{R: 173, G: 196, B: 184, A: 255}
		colors.Fill = color.NRGBA{R: 212, G: 228, B: 220, A: 255}
		colors.Edge = color.NRGBA{R: 46, G: 106, B: 82, A: 255}
	}
	if recycleBin {
		colors.Fill = color.NRGBA{R: 244, G: 229, B: 219, A: 255}
		colors.Edge = color.NRGBA{R: 133, G: 65, B: 41, A: 255}
	}
	if focused && !selected {
		colors.Meta = color.NRGBA{R: 49, G: 74, B: 63, A: 255}
		colors.Secondary = color.NRGBA{R: 86, G: 102, B: 95, A: 255}
		colors.Divider = color.NRGBA{R: 190, G: 208, B: 199, A: 255}
	}
	if u.accessibilityPrefs.Contrast == contrastHigh {
		colors.Meta = color.NRGBA{R: 39, G: 39, B: 36, A: 255}
		colors.Secondary = color.NRGBA{R: 58, G: 57, B: 52, A: 255}
		if focused || selected {
			colors.Fill = color.NRGBA{R: 211, G: 228, B: 219, A: 255}
			colors.Edge = color.NRGBA{R: 16, G: 60, B: 44, A: 255}
		}
	}
	if u.accessibilityPrefs.KeyboardFocus == keyboardFocusProminent && focused && !selected {
		colors.Fill = color.NRGBA{R: 220, G: 234, B: 226, A: 255}
		colors.Edge = color.NRGBA{R: 20, G: 74, B: 55, A: 255}
	}
	if recycleBin && (focused || selected) && u.accessibilityPrefs.Contrast == contrastHigh {
		colors.Fill = color.NRGBA{R: 242, G: 223, B: 209, A: 255}
		colors.Edge = color.NRGBA{R: 116, G: 43, B: 19, A: 255}
	}
	return colors
}
