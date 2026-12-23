package vault

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

type attachmentProtection struct {
	stream *w.BoolWrapper // KDBX 3.1
	memory byte           // KDBX 4
}

func extractAttachments(db *gokeepasslib.Database, entry gokeepasslib.Entry) (map[string][]byte, map[string]attachmentProtection, error) {
	if len(entry.Binaries) == 0 {
		return nil, nil, nil
	}
	attachments := make(map[string][]byte, len(entry.Binaries))
	var protections map[string]attachmentProtection
	for _, ref := range entry.Binaries {
		id := ref.Value.ID
		binary := db.FindBinary(id)
		if binary == nil {
			return nil, nil, fmt.Errorf("attachment references missing binary %d", id)
		}
		if _, exists := attachments[ref.Name]; exists {
			return nil, nil, fmt.Errorf("duplicate attachment name at binary %d", id)
		}
		content, err := readAttachmentContent(binary, db.Header.IsKdbx4())
		if err != nil {
			return nil, nil, fmt.Errorf("read attachment binary %d: %w", id, err)
		}
		attachments[ref.Name] = slices.Clone(content)
		if binary.Protected != nil || binary.MemoryProtection != 0 {
			if protections == nil {
				protections = make(map[string]attachmentProtection)
			}
			protections[ref.Name] = attachmentProtection{stream: binary.Protected, memory: binary.MemoryProtection}
		}
	}
	return attachments, protections, nil
}

func readAttachmentContent(binary *gokeepasslib.Binary, kdbx4 bool) ([]byte, error) {
	// Only unprotected KDBX 3.1 binaries use gzip. Keep the library's
	// decoding for KDBX 4 and for binaries already unlocked by the library.
	if kdbx4 || !binary.Compressed.Bool || (binary.Protected != nil && binary.Protected.Bool) {
		return binary.GetContentBytes()
	}
	// GetContentBytes suppresses unexpected EOF from gzip. Read through the
	// trailer and propagate any error so partial imports cannot be saved.
	compressed, err := base64.StdEncoding.DecodeString(string(binary.Content))
	if err != nil {
		return nil, fmt.Errorf("decode compressed attachment base64: %w", err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

func marshalAttachment(db *gokeepasslib.Database, name string, data []byte, metadata *entryKDBXMetadata) (gokeepasslib.BinaryReference, error) {
	var protection attachmentProtection
	if metadata != nil {
		protection = metadata.attachments[name]
	}
	var binary gokeepasslib.Binary
	var binaries *gokeepasslib.Binaries
	if db.Header.IsKdbx4() {
		gokeepasslib.WithKDBXv4Binary(&binary)
		binaries = &db.Content.InnerHeader.Binaries
		binary.MemoryProtection = protection.memory
		// An explicit 3.1-to-4 migration moves the protection flag to
		// the corresponding inner-header binary flag.
		if protection.stream != nil && protection.stream.Bool {
			binary.MemoryProtection |= 1
		}
		for _, existing := range *binaries {
			if existing.MemoryProtection == binary.MemoryProtection && bytes.Equal(existing.Content, data) {
				return existing.CreateReference(name), nil
			}
		}
	} else {
		gokeepasslib.WithKDBXv31Binary(&binary)
		binaries = &db.Content.Meta.Binaries
		binary.Protected = cloneOptional(protection.stream)
		if binary.Protected != nil && binary.Protected.Bool {
			binary.Compressed = w.NewBoolWrapper(false)
		}
	}
	binary.ID = len(*binaries)
	if err := binary.SetContent(data); err != nil {
		return gokeepasslib.BinaryReference{}, fmt.Errorf("encode attachment binary %d: %w", binary.ID, err)
	}
	*binaries = append(*binaries, binary)
	return binary.CreateReference(name), nil
}

func keepEntryMetadata(entry, previous Entry) *entryKDBXMetadata {
	metadata := entry.kdbxMetadata
	if metadata == nil {
		metadata = previous.kdbxMetadata
	}
	if metadata == nil || len(metadata.attachments) == 0 {
		return metadata
	}
	out := *metadata
	out.attachments = maps.Clone(metadata.attachments)
	maps.DeleteFunc(out.attachments, func(name string, _ attachmentProtection) bool {
		_, exists := entry.Attachments[name]
		return !exists
	})
	if len(out.attachments) == 0 {
		out.attachments = nil
	}
	return &out
}
