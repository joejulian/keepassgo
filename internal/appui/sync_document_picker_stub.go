//go:build !android

package appui

// Desktop uses its own path picker.
func androidSyncDocumentPicker() syncDocumentPicker { return nil }
