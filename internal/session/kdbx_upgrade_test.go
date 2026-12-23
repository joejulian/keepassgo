package session

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestInvalidLegacyAttachmentPreventsLocalAndRemoteRewrite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		history   bool
		badBase64 bool
	}{
		{name: "truncated gzip live"},
		{name: "truncated gzip history", history: true},
		{name: "invalid XML base64 live", badBase64: true},
		{name: "invalid XML base64 history", badBase64: true, history: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := vault.MasterKey{Password: "bellagio-rehearsal"}
			encoded := invalidLegacyAttachmentVault(t, key, tc.history, tc.badBase64)
			wantError := func(err error) bool {
				if tc.badBase64 {
					var invalid base64.CorruptInputError
					return errors.As(err, &invalid)
				}
				return errors.Is(err, io.ErrUnexpectedEOF)
			}
			path := filepath.Join(t.TempDir(), "legacy-bellagio.kdbx")
			if err := os.WriteFile(path, encoded, 0o600); err != nil {
				t.Fatalf("write synthetic legacy vault: %v", err)
			}
			var local Manager
			if err := local.Open(path, key); !wantError(err) || local.HasVault() {
				t.Errorf("Open(invalid attachment) error = %v, has vault = %t; want format error and no open vault", err, local.HasVault())
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, encoded) {
				t.Errorf("ReadFile(after failed local open) error = %v; want original vault bytes", err)
			}

			var gets, puts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					gets.Add(1)
					w.Header().Set("ETag", `"legacy-v1"`)
					_, _ = w.Write(encoded)
				case http.MethodPut:
					puts.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(server.Close)
			var remote Manager
			if err := remote.OpenRemote(webdav.Client{BaseURL: server.URL}, "bellagio.kdbx", key); !wantError(err) || remote.HasVault() {
				t.Errorf("OpenRemote(invalid attachment) error = %v, has vault = %t; want format error and no open vault", err, remote.HasVault())
			}
			if got := gets.Load(); got != 1 {
				t.Errorf("OpenRemote GETs = %d, want 1", got)
			}
			if got := puts.Load(); got != 0 {
				t.Errorf("OpenRemote PUTs = %d, want 0", got)
			}
		})
	}
}

func invalidLegacyAttachmentVault(t *testing.T, key vault.MasterKey, history, badBase64 bool) []byte {
	t.Helper()
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	root, templates := gokeepasslib.NewGroup(), gokeepasslib.NewGroup()
	root.Name, templates.Name = "keepass", "Templates"
	entry := gokeepasslib.NewEntry()
	binary := db.AddBinary([]byte("Bellagio loading dock blueprint"))
	if badBase64 {
		binary.Compressed = w.NewBoolWrapper(false)
		binary.Content = []byte("Bellagio blueprint?")
	} else {
		gzipBytes, err := base64.StdEncoding.DecodeString(string(binary.Content))
		if err != nil || len(gzipBytes) <= 8 {
			t.Fatalf("fixture gzip payload length = %d, decode error = %v", len(gzipBytes), err)
		}
		// Simulate an interrupted attachment write that omitted the gzip trailer.
		binary.Content = []byte(base64.StdEncoding.EncodeToString(gzipBytes[:len(gzipBytes)-8]))
	}
	refs := []gokeepasslib.BinaryReference{binary.CreateReference("blueprint.txt")}
	if history {
		snapshot := gokeepasslib.NewEntry()
		snapshot.UUID = entry.UUID
		snapshot.Binaries = refs
		entry.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{snapshot}}}
	} else {
		entry.Binaries = refs
	}
	root.Entries = []gokeepasslib.Entry{entry}
	db.Content.Root.Groups = []gokeepasslib.Group{root, templates}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("encode synthetic legacy vault: %v", err)
	}
	return encoded.Bytes()
}

func TestOpenIncompleteLegacyKDBXDoesNotRewriteSource(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	root, templates := gokeepasslib.NewGroup(), gokeepasslib.NewGroup()
	root.Name, templates.Name = "keepass", "Templates"
	entry := gokeepasslib.NewEntry()
	entry.Binaries = []gokeepasslib.BinaryReference{gokeepasslib.NewBinaryReference("blueprint.txt", 13)}
	templates.Entries = []gokeepasslib.Entry{entry}
	db.Content.Root.Groups = []gokeepasslib.Group{root, templates}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(incomplete legacy Bellagio) error = %v", err)
	}
	path := filepath.Join(t.TempDir(), "legacy-bellagio.kdbx")
	if err := os.WriteFile(path, encoded.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile(incomplete legacy Bellagio) error = %v", err)
	}
	var manager Manager
	if err := manager.Open(path, key); err == nil || manager.HasVault() {
		t.Fatalf("Open(incomplete legacy Bellagio) error = %v, has vault = %t; want open to fail", err, manager.HasVault())
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, encoded.Bytes()) {
		t.Fatalf("ReadFile(incomplete legacy Bellagio) error = %v; want source bytes unchanged", err)
	}
}

func TestKDBXUpgradeExternalReaderRoundTrip(t *testing.T) {
	keepass := os.Getenv("KEEPASSGO_KEEPASS2_CHECK")
	kp2a := os.Getenv("KEEPASSGO_KP2A_CHECK")
	if keepass == "" && kp2a == "" {
		t.Skip("KeePass source interoperability readers are not configured")
	}
	mono := os.Getenv("KEEPASSGO_MONO")
	if mono == "" {
		mono = "mono"
	}
	tests := []struct {
		name, command, mode string
		format41            bool
	}{
		{name: "KeePass2/KDBX4.0", command: keepass, mode: "keepass2-roundtrip"},
		{name: "KeePass2Android/KDBX4.0", command: kp2a, mode: "kp2a-roundtrip"},
		{name: "KeePass2/KDBX4.1", command: keepass, mode: "keepass2-roundtrip", format41: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.command == "" {
				t.Skip("reader not configured")
			}
			path := filepath.Join(t.TempDir(), "bellagio.kdbx")
			key := vault.MasterKey{Password: "bellagio-rehearsal"}
			stamp := time.Date(2001, 12, 7, 12, 0, 0, 0, time.UTC)
			writeInteropDatabase(t, path, key, tc.format41, stamp)
			roundTrip := func() {
				t.Helper()
				output, err := exec.Command(mono, tc.command, tc.mode, path, key.Password).CombinedOutput()
				if err != nil {
					t.Fatalf("external Bellagio read/save error = %v\n%s", err, output)
				}
			}
			roundTrip()
			if tc.format41 {
				initial, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read KeePass-written Bellagio fixture: %v", err)
				}
				imported := decodeSessionKDBX(t, initial, key.Password)
				group := imported.Content.Root.Groups[0]
				verifyInteropPreferences(t, "KeePass-written fixture", imported.Content.Meta, group, group.Entries[0], stamp.AddDate(30, 0, 0))
			}
			var manager Manager
			if err := manager.Open(path, key); err != nil {
				t.Fatalf("Open(externally saved Bellagio) error = %v", err)
			}
			model, err := manager.Current()
			if err != nil || len(model.Entries) != 1 {
				t.Fatalf("Current(Bellagio) = %d entries, error %v; want one entry", len(model.Entries), err)
			}
			entry := model.Entries[0]
			entry.Notes = "Meet Rusty at the loading dock"
			model.UpsertEntry(entry)
			manager.Replace(model)
			if err := manager.Save(); err != nil {
				t.Fatalf("Save(edited Bellagio) error = %v", err)
			}
			roundTrip()
			verifyInteropDatabase(t, path, key, tc.format41, stamp)
		})
	}
}

func writeInteropDatabase(t *testing.T, path string, key vault.MasterKey, format41 bool, stamp time.Time) {
	t.Helper()
	version := gokeepasslib.WithDatabaseKDBXVersion40()
	if format41 {
		version = gokeepasslib.WithDatabaseKDBXVersion41()
	}
	db := gokeepasslib.NewDatabase(version)
	security, err := vault.NewSecurityConfig(vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES})
	if err != nil {
		t.Fatalf("NewSecurityConfig(Bellagio AES) error = %v", err)
	}
	db.Header.FileHeaders = security.Header.FileHeaders
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	group := gokeepasslib.NewGroup()
	group.Name = "Bellagio"
	entry := gokeepasslib.NewEntry()
	entry.Values = []gokeepasslib.ValueData{
		{Key: "Title", Value: gokeepasslib.V{Content: "Ocean's blueprint"}},
		{Key: "Password", Value: gokeepasslib.V{Content: "Rusty's vault route", Protected: w.NewBoolWrapper(true)}},
	}
	binary := db.AddBinary([]byte("QUJDRA=="))
	entry.Binaries = []gokeepasslib.BinaryReference{binary.CreateReference("blueprint.txt")}
	if format41 {
		group.Tags = "rehearsal"
		group.Notes = "Watch the Bellagio loading dock"
		db.Content.Meta.DatabaseName = "Bellagio Rehearsal Vault"
		db.Content.Meta.DatabaseDescription = "Ocean's crew plans"
		db.Content.Meta.HistoryMaxItems = 12
		db.Content.Meta.CustomData = []gokeepasslib.CustomData{{
			Key: "crew.blueprint", Value: "Bellagio",
			LastModificationTime: &w.TimeWrapper{Time: stamp},
		}}
		entry.QualityCheck = new(w.NewBoolWrapper(false))
		entry.Times.Expires = w.NewBoolWrapper(true)
		entry.Times.ExpiryTime = &w.TimeWrapper{Time: stamp.AddDate(30, 0, 0)}
		entry.AutoType = gokeepasslib.AutoTypeData{
			Enabled: w.NewBoolWrapper(true),
			Associations: []gokeepasslib.AutoTypeAssociation{
				{Window: "Bellagio Rehearsal Console", KeystrokeSequence: "{USERNAME}{TAB}{PASSWORD}"},
			},
		}
	}
	group.Entries = []gokeepasslib.Entry{entry}
	db.Content.Root.Groups = []gokeepasslib.Group{group}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(Bellagio) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(Bellagio) error = %v", err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile(Bellagio) error = %v", err)
	}
}

func verifyInteropDatabase(t *testing.T, path string, key vault.MasterKey, format41 bool, stamp time.Time) {
	t.Helper()
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(Bellagio round trip) error = %v", err)
	}
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	if err := gokeepasslib.NewDecoder(bytes.NewReader(encoded)).Decode(db); err != nil {
		t.Fatalf("Decode(Bellagio round trip) error = %v", err)
	}
	if err := db.UnlockProtectedEntries(); err != nil {
		t.Fatalf("UnlockProtectedEntries(Bellagio round trip) error = %v", err)
	}
	if len(db.Content.Root.Groups) != 1 {
		t.Fatalf("Bellagio root groups = %d, want 1", len(db.Content.Root.Groups))
	}
	group := db.Content.Root.Groups[0]
	if len(group.Entries) != 1 {
		t.Fatalf("Bellagio entries = %d, want 1", len(group.Entries))
	}
	entry := group.Entries[0]
	if entry.GetPassword() != "Rusty's vault route" || entry.GetContent("Notes") != "Meet Rusty at the loading dock" {
		t.Error("Bellagio round trip did not preserve the protected value and edit")
	}
	if len(entry.Histories) != 1 || len(entry.Histories[0].Entries) != 1 {
		t.Error("Bellagio round trip did not preserve the edit history")
	}
	if len(entry.Binaries) != 1 {
		t.Fatalf("Bellagio attachment references = %d, want 1", len(entry.Binaries))
	}
	binary := db.FindBinary(entry.Binaries[0].Value.ID)
	if binary == nil {
		t.Fatal("Bellagio attachment reference does not resolve")
	}
	if data, err := binary.GetContentBytes(); err != nil || string(data) != "QUJDRA==" {
		t.Errorf("GetContentBytes(blueprint.txt) = %q, %v; want QUJDRA==, nil", data, err)
	}
	if format41 {
		verifyInteropPreferences(t, "round-tripped vault", db.Content.Meta, group, entry, stamp.AddDate(30, 0, 0))
		if !db.Header.IsKdbx41() || group.Tags != "rehearsal" || entry.QualityCheck == nil || entry.QualityCheck.Bool {
			t.Error("Bellagio round trip lost KDBX 4.1 format, group tags or entry quality flag")
		}
		for _, item := range db.Content.Meta.CustomData {
			if item.Key == "crew.blueprint" && item.Value == "Bellagio" &&
				item.LastModificationTime != nil && item.LastModificationTime.Time.Equal(stamp) {
				return
			}
		}
		t.Error("Bellagio round trip lost the database custom data timestamp")
	}
}

func verifyInteropPreferences(t *testing.T, stage string, meta *gokeepasslib.MetaData, group gokeepasslib.Group, entry gokeepasslib.Entry, expiry time.Time) {
	t.Helper()
	if meta.DatabaseName != "Bellagio Rehearsal Vault" || meta.DatabaseDescription != "Ocean's crew plans" {
		t.Errorf("%s: database name/description differ from the fixture", stage)
	}
	// KeePass can normalize memory-protection preferences when it writes.
	// The synthetic vault test checks exact preservation by KeePassGO.
	if meta.HistoryMaxItems != 12 {
		t.Errorf("%s: HistoryMaxItems = %d, want 12", stage, meta.HistoryMaxItems)
	}
	if group.Notes != "Watch the Bellagio loading dock" {
		t.Errorf("%s: group notes differ from the fixture", stage)
	}
	check := func(item gokeepasslib.Entry, label string) {
		t.Helper()
		if !item.Times.Expires.Bool || item.Times.ExpiryTime == nil || !item.Times.ExpiryTime.Time.Equal(expiry) {
			t.Errorf("%s: %s lost the KeePass expiration preference", stage, label)
		}
		if !item.AutoType.Enabled.Bool || len(item.AutoType.Associations) != 1 ||
			item.AutoType.Associations[0] != (gokeepasslib.AutoTypeAssociation{
				Window: "Bellagio Rehearsal Console", KeystrokeSequence: "{USERNAME}{TAB}{PASSWORD}",
			}) {
			t.Errorf("%s: %s lost the KeePass auto-type preference", stage, label)
		}
	}
	check(entry, "live entry")
	if len(entry.Histories) == 1 && len(entry.Histories[0].Entries) == 1 {
		check(entry.Histories[0].Entries[0], "history snapshot")
	}
}
