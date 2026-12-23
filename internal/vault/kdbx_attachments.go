package vault

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

type attachmentProtection struct {
	stream *w.BoolWrapper // KDBX 3.1
	memory byte           // KDBX 4
}

const attachmentProtectedFlag byte = 1

func (p attachmentProtection) memoryFlags() byte {
	if p.stream != nil && p.stream.Bool {
		return p.memory | attachmentProtectedFlag
	}
	return p.memory
}

func (p attachmentProtection) streamProtection() *w.BoolWrapper {
	// Only the protection bit maps to the KDBX 3.1 Protected attribute.
	if p.memory&attachmentProtectedFlag != 0 {
		return new(w.NewBoolWrapper(true))
	}
	return cloneOptional(p.stream)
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
	// KDBX 4 holds raw bytes. The library already validates and unlocks
	// stream-protected 3.1 binaries; their decoded data is not XML input.
	if kdbx4 || (binary.Protected != nil && binary.Protected.Bool) {
		return binary.GetContentBytes()
	}
	// Plain KDBX 3.1 XML attachments must be base64, not arbitrary fallback
	// bytes. XML permits these four whitespace characters in base64 text.
	encoded := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r':
			return -1
		default:
			return r
		}
	}, string(binary.Content))
	content, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode attachment base64: %w", err)
	}
	if !binary.Compressed.Bool {
		return content, nil
	}
	// GetContentBytes suppresses unexpected EOF from gzip. Read through the
	// trailer and propagate any error so partial imports cannot be saved.
	reader, err := gzip.NewReader(bytes.NewReader(content))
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
		// An explicit 3.1-to-4 migration moves the protection flag to
		// the corresponding inner-header binary flag.
		binary.MemoryProtection = protection.memoryFlags()
		for _, existing := range *binaries {
			if existing.MemoryProtection == binary.MemoryProtection && bytes.Equal(existing.Content, data) {
				return existing.CreateReference(name), nil
			}
		}
	} else {
		gokeepasslib.WithKDBXv31Binary(&binary)
		binaries = &db.Content.Meta.Binaries
		binary.Protected = protection.streamProtection()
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
