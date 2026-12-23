package appui

import (
	"maps"
	"slices"
	"strings"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultview"
)

type templateClickBindings struct {
	session      appstate.CurrentSession
	collection   *entry
	revision     uint64
	query        string
	path         []string
	selectedID   string
	rows         []templateRowClick
	renderedRows []int
	detail       *templateDetailBinding
}

type templateDetailBinding struct {
	owner *templateClickBindings
	item  entry
	seen  bool
	use   templateDetailClick
	copy  map[templateCopyKey]*templateDetailClick
}

type templateDetailClick struct {
	widget.Clickable
	rendered   bool
	notes      *widget.Editor
	start, end int
}

type templateCopyKey struct {
	target clipboard.Target
	custom string
	notes  bool
	reveal bool
}

type templateRowClick struct {
	id    string
	click widget.Clickable
}

// Hosted RPCs can access the template model outside the UI frame's ownership.
func (u *ui) templatesAvailable() bool { return u.apiHost == nil }

func (b *templateClickBindings) matches(u *ui, collection *entry) bool {
	if b == nil || b.session != u.state.Session || b.collection != collection || b.revision != u.entrySelectionRevision ||
		b.selectedID != u.state.SelectedEntryID || b.query != u.search.Text() ||
		!slices.Equal(b.path, u.state.CurrentPath) || len(b.rows) != len(u.visible) {
		return false
	}
	for i := range b.rows {
		if b.rows[i].id != u.visible[i].ID {
			return false
		}
	}
	return true
}

func (u *ui) refreshTemplateClickBindings() {
	if !u.templatesAvailable() || u.state.Section != appstate.SectionTemplates ||
		u.state.Session == nil || u.editingEntry || u.loadingActionLabel != "" {
		u.templateClicks = nil
		return
	}
	model, err := u.state.Session.Current()
	if err != nil || len(model.Templates) == 0 {
		u.templateClicks = nil
		return
	}
	// A model replacement can keep the same session pointer.
	collection := &model.Templates[0]
	if u.templateClicks.matches(u, collection) {
		return
	}
	// Gio routes queued events to the old widget tag. Never reuse it for a new binding.
	b := &templateClickBindings{
		session: u.state.Session, collection: collection, revision: u.entrySelectionRevision,
		query: u.search.Text(), path: slices.Clone(u.state.CurrentPath),
		selectedID: u.state.SelectedEntryID, rows: make([]templateRowClick, len(u.visible)),
	}
	for i, item := range u.visible {
		b.rows[i].id = item.ID
	}
	u.templateClicks = b
}

func (u *ui) handleTemplateClicks(gtx layout.Context) {
	b := u.templateClicks
	u.refreshTemplateClickBindings()
	if b == nil || b != u.templateClicks {
		return
	}
	// Apply row changes first. A queued Use click belongs to the old selection.
	if u.handleTemplateRowClick(gtx, b) {
		u.refreshTemplateClickBindings()
		return
	}
	d := b.detail
	item, ok := u.templateActionItem(d)
	if !ok {
		b.detail = nil
		return
	}
	for field, click := range d.copy {
		if click.rendered && click.Clicked(gtx) {
			if field.reveal {
				if field.target == clipboard.TargetPassword {
					u.toggleDetailPasswordReveal()
				} else {
					u.toggleExtraStringReveal(field.custom)
				}
				u.refreshTemplateClickBindings()
				return
			}
			u.runAction("copy template field", func() error { return u.copyBoundTemplateField(d, field, click) })
		}
	}
	if target := u.templateCopyShortcut; target != "" {
		field := templateCopyKey{target: target}
		if click := d.copy[field]; click != nil && click.rendered {
			u.runAction("copy template field", func() error { return u.copyBoundTemplateField(d, field, click) })
		}
	}
	if d.use.rendered && d.use.Clicked(gtx) {
		u.startTemplateDraft(item)
		u.refreshTemplateClickBindings()
	}
}

func (u *ui) handleTemplateRowClick(gtx layout.Context, b *templateClickBindings) bool {
	rows := b.renderedRows
	b.renderedRows = b.renderedRows[:0]
	for _, i := range rows {
		row := &b.rows[i]
		if !row.click.Clicked(gtx) {
			continue
		}
		if _, ok := u.templateForClick(b, row.id); !ok {
			continue
		}
		transition := entryTransition{kind: entryTransitionSelect, entryID: row.id}
		if row.id == b.selectedID {
			transition = entryTransition{kind: entryTransitionDeselect}
		}
		u.requestEntryTransition(transition)
		return true
	}
	return false
}

func (u *ui) bindTemplateDetail(item entry) {
	b := u.templateClicks
	if !u.templatesAvailable() || b == nil || b.selectedID != item.ID {
		return
	}
	if b.detail == nil || !sameEntryEditorContent(b.detail.item, item) {
		// Keep one snapshot of the rendered values, without attachments or history.
		b.detail = &templateDetailBinding{owner: b, item: entry{
			ID: item.ID, Title: item.Title, Username: item.Username, Password: item.Password,
			URL: item.URL, Notes: item.Notes, Tags: slices.Clone(item.Tags),
			Path: slices.Clone(item.Path), Fields: maps.Clone(item.Fields),
		}, copy: make(map[templateCopyKey]*templateDetailClick)}
	}
	b.detail.seen = true
}

func (u *ui) templateActionItem(d *templateDetailBinding) (entry, bool) {
	if d == nil || !u.templatesAvailable() || u.state.Section != appstate.SectionTemplates ||
		u.editingEntry || u.templateClicks != d.owner || d.owner.detail != d ||
		d.item.ID != u.state.SelectedEntryID || !d.owner.matches(u, d.owner.collection) {
		return entry{}, false
	}
	item, ok := u.templateForClick(d.owner, d.item.ID)
	return item, ok && sameEntryEditorContent(d.item, item)
}

func (u *ui) templateDetailBinding() *templateDetailBinding {
	if u.templateClicks == nil {
		return nil
	}
	return u.templateClicks.detail
}

func (u *ui) resetTemplateDetailRenderFlags() {
	if d := u.templateDetailBinding(); d != nil {
		d.seen, d.use.rendered = false, false
		for _, click := range d.copy {
			click.rendered = false
		}
	}
}

func (u *ui) templateCopyButton(key templateCopyKey) *widget.Clickable {
	d := u.templateDetailBinding()
	if d == nil || !d.seen {
		return nil
	}
	click := d.copy[key]
	if key.notes {
		start, end := u.detailNotes.Selection()
		if click == nil || click.notes != &u.detailNotes || click.start != start || click.end != end {
			click = &templateDetailClick{notes: &u.detailNotes, start: start, end: end}
			d.copy[key] = click
		}
	} else if click == nil {
		click = new(templateDetailClick)
		d.copy[key] = click
	}
	click.rendered = true
	return &click.Clickable
}

func (u *ui) copyBoundTemplateField(d *templateDetailBinding, key templateCopyKey, click *templateDetailClick) error {
	item, ok := u.templateActionItem(d)
	if !ok || click == nil || !click.rendered || d.copy[key] != click {
		return vault.ErrEntryNotFound
	}
	service := clipboard.Service{Writer: u.clipboardWriter}
	switch {
	case key.notes:
		start, end := u.detailNotes.Selection()
		if click.notes != &u.detailNotes || click.start != start || click.end != end || u.detailNotes.Text() != item.Notes {
			return vault.ErrEntryNotFound
		}
		return u.writeNotesSelection()
	case key.target != "":
		return service.CopyEntryField(item, key.target)
	default:
		return service.CopyEntryCustomField(item, key.custom)
	}
}

func (u *ui) templateRow(gtx layout.Context, idx int, item entry) layout.Dimensions {
	if !u.templatesAvailable() {
		return layout.Dimensions{}
	}
	var click *widget.Clickable
	if b := u.templateClicks; b != nil && idx < len(b.rows) && b.rows[idx].id == item.ID {
		b.renderedRows = append(b.renderedRows, idx)
		click = &b.rows[idx].click
	}
	return u.layoutEntryRow(gtx, click, idx, item)
}

func (u *ui) selectedTemplate() (entry, bool) {
	return u.templateByID(u.state.SelectedEntryID)
}

func (u *ui) templateByID(id string) (entry, bool) {
	if !u.templatesAvailable() || u.state.Section != appstate.SectionTemplates || u.state.Session == nil {
		return entry{}, false
	}
	model, err := u.state.Session.Current()
	if err != nil {
		return entry{}, false
	}
	return templateInModel(model, id)
}

func (u *ui) templateForClick(b *templateClickBindings, id string) (entry, bool) {
	if !u.templatesAvailable() || u.state.Section != appstate.SectionTemplates || u.state.Session == nil || b == nil {
		return entry{}, false
	}
	model, err := u.state.Session.Current()
	if err != nil || len(model.Templates) == 0 || &model.Templates[0] != b.collection {
		return entry{}, false
	}
	return templateInModel(model, id)
}

func templateInModel(model vault.Model, id string) (entry, bool) {
	item := uniqueEntryByID(model.Templates, id)
	if item == nil {
		return entry{}, false
	}
	selected := *item
	if len(selected.Path) == 0 || selected.Path[0] != vaultview.TemplatesRoot {
		selected.Path = append([]string{vaultview.TemplatesRoot}, selected.Path...)
	}
	return selected, true
}

func (u *ui) startTemplateDraft(item entry) {
	// Start the normal new-entry editor in the last Entries group. Never
	// submit the template's ID or storage path as a new entry's identity.
	u.applySectionTransition(appstate.SectionEntries)
	u.applyEntryTransition(entryTransition{kind: entryTransitionNew})
	u.entryTitle.SetText(item.Title)
	u.entryUsername.SetText(item.Username)
	u.entryPassword.SetText(item.Password)
	u.entryURL.SetText(item.URL)
	u.entryNotes.SetText(item.Notes)
	u.entryTags.SetText(strings.Join(item.Tags, ", "))
	u.setCustomFieldRows(item.Fields)
}

func (u *ui) templateUseAction(id string) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		d := u.templateDetailBinding()
		if !u.templatesAvailable() || d == nil || d.item.ID != id || !d.seen {
			return layout.Dimensions{}
		}
		d.use.rendered = true
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return tonedButton(gtx, u.theme, &d.use.Clickable, "Use Template")
			}),
			layout.Rigid(material.Label(u.theme, unit.Sp(12), "Fills a new entry draft with this template's fields, without attachments or history.").Layout),
		)
	}
}
