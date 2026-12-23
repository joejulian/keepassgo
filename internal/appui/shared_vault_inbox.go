package appui

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"git.julianfamily.org/keepassgo/internal/session"
)

const (
	maxSharedVaultBytes = 64 << 20
	maxSharedVaultName  = 240
	defaultSharedName   = "shared-vault.kdbx"
)

type sharedVaultInbox struct {
	dir, legacy, legacyName string
	scanned                 bool
	revision                uint64
	current                 *sharedVaultOffer
}

// Each offer owns its click targets. Events registered for one item cannot
// authorize an operation on a different item in a later frame.
type sharedVaultOffer struct {
	path, name                     string
	legacy                         bool
	later                          bool
	message                        string
	saved                          bool
	result                         <-chan sharedVaultResult
	accept, discard, deferOrReview widget.Clickable
}

type sharedVaultResult struct {
	target  string
	failure string
}

func sharedVaultName(raw string) string {
	name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	if len(name) > maxSharedVaultName || !strings.HasSuffix(strings.ToLower(name), ".kdbx") ||
		strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return defaultSharedName
	}
	return name
}

// The envelope is published by Android with a single rename after the
// provider stream has closed. Legacy shares have no trustworthy paired name.
func readSharedVaultName(r io.Reader) (string, error) {
	var header [1]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return "", err
	}
	if header[0] == 0 || header[0] > maxSharedVaultName {
		return "", errors.New("invalid shared vault name length")
	}
	raw := make([]byte, int(header[0]))
	if _, err := io.ReadFull(r, raw); err != nil {
		return "", err
	}
	return sharedVaultName(string(raw)), nil
}

func (inbox *sharedVaultInbox) next() *sharedVaultOffer {
	if inbox.dir != "" {
		// Absent is normal before the first Android share.
		entries, _ := os.ReadDir(inbox.dir)
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".item") {
				continue
			}
			path := filepath.Join(inbox.dir, entry.Name())
			offer := &sharedVaultOffer{path: path, name: defaultSharedName}
			if file, err := os.Open(path); err == nil {
				name, err := readSharedVaultName(file)
				_ = file.Close() // Read-only metadata.
				if err == nil {
					offer.name = name
				}
			}
			return offer
		}
	}
	if inbox.legacy != "" {
		if info, err := os.Lstat(inbox.legacy); err == nil && info.Mode().IsRegular() {
			return &sharedVaultOffer{path: inbox.legacy, name: defaultSharedName, legacy: true}
		}
	}
	return nil
}

func storeSharedVaultOffer(path string, legacy bool, destinationDir string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	name := defaultSharedName
	if !legacy {
		name, err = readSharedVaultName(file)
		if err != nil {
			return "", err
		}
	}
	content, err := io.ReadAll(io.LimitReader(file, maxSharedVaultBytes+1))
	if err != nil {
		return "", err
	}
	if len(content) == 0 || len(content) > maxSharedVaultBytes {
		return "", errors.New("invalid shared vault size")
	}
	return session.StoreImportedVault(filepath.Join(destinationDir, name), content)
}

func removeSharedVaultOffer(path, legacyName string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if legacyName != "" {
		// Old metadata is not consulted. An orphan sidecar cannot yield an offer.
		_ = os.Remove(legacyName)
	}
	return nil
}

func finishSharedVaultOffer(path string, legacy bool, legacyName, destinationDir string, accept bool) sharedVaultResult {
	var result sharedVaultResult
	if accept {
		target, err := storeSharedVaultOffer(path, legacy, destinationDir)
		if err != nil {
			return sharedVaultResult{failure: "Could not import the copy. Retry or discard this share."}
		}
		result.target = target
	}
	if err := removeSharedVaultOffer(path, legacyName); err != nil {
		result.failure = "Could not remove this inbox item. Retry removal."
	}
	return result
}

func (u *ui) startSharedVaultDecision(offer *sharedVaultOffer, accept bool) {
	if offer != u.sharedVaultInbox.current || offer.result != nil || (accept && offer.saved) {
		return
	}
	path, legacy := offer.path, offer.legacy
	legacyName := ""
	if legacy {
		legacyName = u.sharedVaultInbox.legacyName
	}
	destinationDir := filepath.Dir(u.defaultSaveAsPath)
	result := make(chan sharedVaultResult, 1) // Finishes even if Gio stops reading frames.
	offer.result = result
	offer.message = ""
	invalidate := u.invalidate
	go func() {
		result <- finishSharedVaultOffer(path, legacy, legacyName, destinationDir, accept)
		if invalidate != nil {
			invalidate()
		}
	}()
}

func (u *ui) processSharedVaultInbox(revision uint64) {
	inbox := &u.sharedVaultInbox
	if offer := inbox.current; offer != nil {
		select {
		case result := <-offer.result:
			offer.result = nil
			if result.target != "" {
				offer.saved = true
				u.noteRecentVaultAt(result.target, nil)
				// A recent-vault click from before the asynchronous reorder
				// must not select the item now at the old button's index.
				u.recentVaultClicks = make([]widget.Clickable, len(u.recentVaults))
				u.showStatusMessage("Vault copy imported. Choose it from Recent Vaults when you’re ready to open another vault.")
			}
			if result.failure != "" {
				offer.message = result.failure
				return
			}
			inbox.current = nil
			inbox.scanned = false
		default:
			return // Keep the same item and controls through later arrivals.
		}
	}
	if !inbox.scanned || inbox.revision != revision {
		inbox.current = inbox.next()
		inbox.scanned, inbox.revision = true, revision
	}
}

func (u *ui) sharedVaultInboxRow(gtx layout.Context) layout.Dimensions {
	offer := u.sharedVaultInbox.current
	if offer == nil {
		return layout.Dimensions{}
	}
	if offer.deferOrReview.Clicked(gtx) {
		offer.later = !offer.later
	}
	if offer.later {
		return compactTonedButton(gtx, u.theme, &offer.deferOrReview, "Review shared vault")
	}
	if offer.accept.Clicked(gtx) {
		u.startSharedVaultDecision(offer, true)
	}
	if offer.discard.Clicked(gtx) {
		u.startSharedVaultDecision(offer, false)
	}
	title := material.Body1(u.theme, "Shared vault: "+offer.name)
	title.MaxLines = 1
	title.Truncator = "…"
	if offer.result != nil {
		return material.Body1(u.theme, "Processing shared vault…").Layout(gtx)
	}
	discard := "Discard"
	if offer.saved {
		discard = "Retry removal"
	}
	accept := "Import copy"
	if offer.message != "" && !offer.saved {
		accept = "Retry import"
	}
	return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(title.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				message := offer.message
				if message == "" {
					message = "Importing won’t switch vaults."
				}
				return material.Body2(u.theme, message).Layout(gtx)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if offer.saved {
							return layout.Dimensions{}
						}
						return compactTonedButton(gtx, u.theme, &offer.accept, accept)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return compactTonedButton(gtx, u.theme, &offer.discard, discard)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return compactTonedButton(gtx, u.theme, &offer.deferOrReview, "Later")
					}),
				)
			}),
		)
	})
}
