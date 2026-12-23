package appui

import (
	"fmt"
	"strings"

	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/vault"
)

type entryHistoryView struct {
	section   appstate.Section
	owner     *vault.Entry
	history   []vault.Entry
	versions  []widget.Clickable
	selection *historySelection
}

type historySelection struct {
	index   int
	restore widget.Clickable
	prompt  *historyRestorePrompt
}

type historyRestorePrompt struct {
	confirm widget.Clickable
	cancel  widget.Clickable
}

// historyOwner resolves only in the current vault and section, not the cached visible list
// (which can lag a same-frame transition). The session's model storage is
// read-only here; its identity retires controls on replacement, even if the
// replacement vault has the same entry ID and number of versions.
func (u *ui) historyOwner() *vault.Entry {
	if u.state.SelectedEntryID == "" || u.state.Session == nil {
		return nil
	}
	model, err := u.state.Session.Current()
	if err != nil {
		return nil
	}
	var entries []vault.Entry
	switch u.state.Section {
	case appstate.SectionEntries:
		entries = model.Entries
	case appstate.SectionTemplates:
		entries = model.Templates
	case appstate.SectionRecycleBin:
		entries = model.RecycleBin
	}
	for i := range entries {
		if entries[i].ID == u.state.SelectedEntryID {
			return &entries[i]
		}
	}
	return nil
}

func (u *ui) syncHistoryView(owner *vault.Entry) *entryHistoryView {
	if owner == nil || len(owner.History) == 0 || u.historyHidden || u.editingEntry || u.loadingMessage != "" {
		u.historyView = nil
		return nil
	}
	view := u.historyView
	if view == nil || view.owner != owner || view.section != u.state.Section ||
		len(view.history) != len(owner.History) || &view.history[0] != &owner.History[0] {
		view = &entryHistoryView{
			section:  u.state.Section,
			owner:    owner,
			history:  owner.History,
			versions: make([]widget.Clickable, len(owner.History)),
		}
		u.historyView = view
	}
	return view
}

func (u *ui) canRestoreHistory() bool {
	// RestoreEntryVersion only writes to Model.Entries. Template and
	// recycle-bin history remain browsable but cannot be restored here.
	_, mutable := u.state.Session.(appstate.MutableSession)
	return mutable && u.state.Section == appstate.SectionEntries && !u.editingEntry
}

// handleHistoryClicks runs after list navigation and before rendering history.
// Retired widget tags cannot deliver a queued click for another entry/version.
func (u *ui) handleHistoryClicks(gtx layout.Context) bool {
	view := u.syncHistoryView(u.historyOwner())
	if view == nil {
		return false
	}
	for i := range view.versions {
		for view.versions[i].Clicked(gtx) {
			if view.selection == nil || view.selection.index != i {
				view.selection = &historySelection{index: i}
			}
		}
	}
	selection := view.selection
	if selection == nil || !u.canRestoreHistory() {
		return false
	}
	if prompt := selection.prompt; prompt != nil {
		if prompt.cancel.Clicked(gtx) {
			view.selection = &historySelection{index: selection.index}
		} else if prompt.confirm.Clicked(gtx) {
			view.selection = &historySelection{index: selection.index}
			u.runAction("restore history", func() error {
				err := u.state.RestoreSelectedEntryVersion(selection.index)
				// Autosave can fail after the current model changes.
				u.filter()
				u.loadSelectedEntryIntoEditor()
				return err
			})
			// The entry list was already laid out using the old version.
			gtx.Execute(op.InvalidateCmd{})
			return true
		}
		return false
	}
	if selection.restore.Clicked(gtx) {
		view.selection = &historySelection{index: selection.index, prompt: new(historyRestorePrompt)}
	}
	return false
}

func historyVersionLabel(index int) string {
	return fmt.Sprintf("Version %d", index)
}

func (u *ui) historyRows() []layout.Widget {
	owner := u.historyOwner()
	if owner == nil {
		return nil
	}
	rows := []layout.Widget{u.historyHeader}
	switch {
	case u.historyHidden:
		return append(rows, u.historyText(fmt.Sprintf("%d saved version(s).", len(owner.History))))
	case len(owner.History) == 0:
		return append(rows, u.historyText("No history for this entry yet."))
	}
	view := u.syncHistoryView(owner)
	if view == nil {
		return rows
	}
	for i, version := range view.history {
		selection := view.selection
		selected := selection != nil && selection.index == i
		rows = append(rows, func(gtx layout.Context) layout.Dimensions {
			return u.historyVersionRow(gtx, &view.versions[i], i, version, selected)
		})
		if selected {
			if u.canRestoreHistory() {
				rows = append(rows, u.historyRestoreRow(owner.Title, selection))
			}
			rows = append(rows, detailLine(u.theme, "Path", strings.Join(version.Path, " / ")), u.historyText(version.Notes))
		}
		rows = append(rows, layout.Spacer{Height: unit.Dp(6)}.Layout)
	}
	return rows
}

func (u *ui) historyHeader(gtx layout.Context) layout.Dimensions {
	return u.toggleHistory.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		semantic.Button.Add(gtx.Ops)
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				icon := u.expandLessIcon
				if u.historyHidden {
					icon = u.expandMoreIcon
				}
				if icon != nil {
					return icon.Layout(gtx, accentColor)
				}
				return layout.Dimensions{}
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(4)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				lbl := material.Label(u.theme, unit.Sp(14), "History")
				lbl.Color = accentColor
				return lbl.Layout(gtx)
			}),
		)
	})
}

func (u *ui) historyText(text string) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		if text == "" {
			return layout.Dimensions{}
		}
		lbl := material.Body2(u.theme, text)
		lbl.Color = mutedColor
		return lbl.Layout(gtx)
	}
}

func (u *ui) historyVersionRow(gtx layout.Context, click *widget.Clickable, index int, version vault.Entry, selected bool) layout.Dimensions {
	return click.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		semantic.Button.Add(gtx.Ops)
		semantic.SelectedOp(selected).Add(gtx.Ops)
		bg := panelColor
		if selected {
			bg = selectedColor
		}
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Background{}.Layout(gtx, fill(bg), func(gtx layout.Context) layout.Dimensions {
			return layout.UniformInset(unit.Dp(10)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						lbl := material.Label(u.theme, unit.Sp(13), historyVersionLabel(index))
						lbl.Color = accentColor
						return lbl.Layout(gtx)
					}),
					layout.Rigid(u.historyText(version.Username)),
					layout.Rigid(u.historyText(version.URL)),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if selected || version.Notes == "" {
							return layout.Dimensions{}
						}
						lbl := material.Body2(u.theme, version.Notes)
						lbl.Color = mutedColor
						lbl.MaxLines = 2
						return lbl.Layout(gtx)
					}),
				)
			})
		})
	})
}

func (u *ui) historyRestoreRow(title string, selection *historySelection) layout.Widget {
	version := historyVersionLabel(selection.index)
	if selection.prompt == nil {
		return func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &selection.restore, "Restore "+version)
		}
	}
	prompt := selection.prompt
	if strings.TrimSpace(title) == "" {
		title = "Untitled entry"
	}
	return func(gtx layout.Context) layout.Dimensions {
		return compactCard(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(u.historyText(fmt.Sprintf("Restore %s of %q? This replaces the current entry with the saved version.", version, title))),
				layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return tonedButton(gtx, u.theme, &prompt.cancel, "Cancel")
				}),
				layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return tonedButton(gtx, u.theme, &prompt.confirm, "Confirm Restore")
				}),
			)
		})
	}
}
