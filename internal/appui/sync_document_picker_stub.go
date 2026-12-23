//go:build !keepassgo_one_shot_document

package appui

// Enable keepassgo_one_shot_document when building on the one-shot transport.
// Never fall back to the shared explorer, which can retain document grants.
func androidSyncDocumentPicker() syncDocumentPicker { return nil }
