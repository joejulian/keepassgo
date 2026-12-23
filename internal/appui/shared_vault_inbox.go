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
	source                         sharedFileIdentity
	legacy                         bool
	later                          bool
	message                        string
	completing                     bool
	result                         <-chan sharedVaultResult
	accept, discard, deferOrReview widget.Clickable
}

type sharedVaultResult struct {
	completion *sharedVaultCompletion
	accepted   bool
	failure    string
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
	var entries []os.DirEntry
	if inbox.dir != "" {
		// Absent is normal before the first Android share.
		entries, _ = os.ReadDir(inbox.dir)
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".item"+sharedCompletionSuffix) {
				path := filepath.Join(inbox.dir, strings.TrimSuffix(entry.Name(), sharedCompletionSuffix))
				return &sharedVaultOffer{path: path, name: defaultSharedName, completing: true}
			}
		}
	}
	if inbox.legacy != "" {
		if _, err := os.Lstat(inbox.legacy + sharedCompletionSuffix); !errors.Is(err, os.ErrNotExist) {
			return &sharedVaultOffer{path: inbox.legacy, name: defaultSharedName, legacy: true, completing: true}
		}
	}
	if inbox.dir != "" {
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".item") {
				continue
			}
			path := filepath.Join(inbox.dir, entry.Name())
			offer := &sharedVaultOffer{path: path, name: defaultSharedName}
			if info, err := entry.Info(); err == nil {
				offer.source, _ = sharedIdentity(info)
			}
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
			id, _ := sharedIdentity(info)
			return &sharedVaultOffer{path: inbox.legacy, name: defaultSharedName, legacy: true, source: id}
		}
	}
	return nil
}

func finishSharedVaultOffer(path string, source sharedFileIdentity, legacy bool, legacyName, destinationDir string, accept, recovering bool) sharedVaultResult {
	c, err := loadShareCompletion(path, destinationDir)
	if errors.Is(err, os.ErrNotExist) && !recovering {
		if err := verifyShareFile(path, source); err != nil {
			return sharedVaultResult{failure: "The shared inbox item changed. It was not imported or discarded."}
		}
		if !accept {
			if err := removeVerifiedShareFile(path, source); err != nil {
				return sharedVaultResult{failure: "Could not discard this inbox item."}
			}
			return sharedVaultResult{}
		}
		c, err = reserveShareCompletion(path, source, legacy, destinationDir, legacyName)
		if err != nil {
			_, statErr := os.Lstat(path + sharedCompletionSuffix)
			return sharedVaultResult{
				accepted: !errors.Is(statErr, os.ErrNotExist),
				failure:  "Could not prepare the vault copy.",
			}
		}
	}
	if err != nil || !accept {
		return sharedVaultResult{accepted: true, failure: "Could not verify the saved import. The inbox item was not discarded."}
	}
	if err := c.publish(path); err != nil {
		return sharedVaultResult{accepted: true, failure: "Could not verify or publish the reserved copy. The inbox item was retained."}
	}
	return sharedVaultResult{accepted: true, completion: &c}
}

func (u *ui) startSharedVaultDecision(offer *sharedVaultOffer, accept bool) {
	if offer != u.sharedVaultInbox.current || offer.result != nil || (!accept && offer.completing) {
		return
	}
	path, legacy := offer.path, offer.legacy
	source := offer.source
	legacyName := u.sharedVaultInbox.offerLegacyName(offer)
	recovering := offer.completing
	destinationDir := filepath.Dir(u.defaultSaveAsPath)
	result := make(chan sharedVaultResult, 1) // Finishes even if Gio stops reading frames.
	offer.result = result
	offer.message = ""
	invalidate := u.invalidate
	go func() {
		result <- finishSharedVaultOffer(path, source, legacy, legacyName, destinationDir, accept, recovering)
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
			offer.completing = offer.completing || result.accepted
			if result.failure != "" {
				offer.message = result.failure
				return
			}
			if c := result.completion; c != nil {
				if err := u.completeSharedVaultOffer(offer.path, inbox.offerLegacyName(offer), *c); err != nil {
					offer.message = "Could not finish saving the import. Retry completion."
					return
				}
				u.showStatusMessage("Vault copy imported. Choose it from Recent Vaults when you’re ready to open another vault.")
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
		if offer := inbox.current; offer != nil && offer.completing {
			u.startSharedVaultDecision(offer, true)
		}
	}
}

func (inbox *sharedVaultInbox) offerLegacyName(offer *sharedVaultOffer) string {
	if offer.legacy {
		return inbox.legacyName
	}
	return ""
}

func (u *ui) completeSharedVaultOffer(path, legacyName string, c sharedVaultCompletion) error {
	if err := verifyShareFile(c.Target, c.Output); err != nil {
		return err
	}
	if err := u.recordSavedShare(c.Target); err != nil {
		return err
	}
	if !c.Recorded {
		c.Recorded = true
		if err := c.save(path, os.Rename); err != nil {
			return err
		}
	}
	return c.cleanup(path, legacyName)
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
	accept := "Import copy"
	if offer.completing {
		accept = "Retry completion"
	} else if offer.message != "" {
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
						return compactTonedButton(gtx, u.theme, &offer.accept, accept)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if offer.completing {
							return layout.Dimensions{}
						}
						return compactTonedButton(gtx, u.theme, &offer.discard, "Discard")
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return compactTonedButton(gtx, u.theme, &offer.deferOrReview, "Later")
					}),
				)
			}),
		)
	})
}
