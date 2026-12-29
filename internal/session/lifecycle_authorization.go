package session

import (
	"encoding/hex"
	"os"
	"slices"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultview"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

// LockedAuthorization contains only token verifiers, lifecycle policy, and
// status metadata. It contains no vault entries or decoded vault keys.
type LockedAuthorization struct {
	Tokens     []apitokens.Token
	Root       string
	EntryCount int
	Malformed  bool
}

func projectLockedAuthorization(model vault.Model) LockedAuthorization {
	p := LockedAuthorization{Root: vaultview.HiddenRoot(model), EntryCount: len(model.Entries)}
	tokens, err := apitokens.Entries(model)
	if err != nil {
		p.Malformed = true
		return p
	}
	for _, token := range tokens {
		if len(token.SecretHash) != 64 {
			continue
		}
		if _, err := hex.DecodeString(token.SecretHash); err != nil {
			continue
		}
		token.Policies = slices.DeleteFunc(token.Policies, func(rule apitokens.PolicyRule) bool {
			return rule.Operation != apitokens.OperationManageVault
		})
		p.Tokens = append(p.Tokens, token)
	}
	return p
}

func (p LockedAuthorization) clone() LockedAuthorization {
	p.Tokens = slices.Clone(p.Tokens)
	for i := range p.Tokens {
		token := &p.Tokens[i]
		if token.ExpiresAt != nil {
			expires := *token.ExpiresAt
			token.ExpiresAt = &expires
		}
		if token.RevokedAt != nil {
			revoked := *token.RevokedAt
			token.RevokedAt = &revoked
		}
		token.Policies = slices.Clone(token.Policies)
		for j := range token.Policies {
			resource := &token.Policies[j].Resource
			resource.Path = slices.Clone(resource.Path)
		}
	}
	return p
}

// LifecycleSnapshot is an atomic view of the authorization state and its revision.
type LifecycleSnapshot struct {
	Model      vault.Model
	Projection LockedAuthorization
	Revision   MutationRevision
	Locked     bool
	Initial    bool
}

// LifecycleSnapshot never exposes the decoded model while locked.
func (m *Manager) LifecycleSnapshot() LifecycleSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := LifecycleSnapshot{Revision: m.mutationRevision(), Locked: m.locked}
	if m.locked {
		s.Projection = m.lockedAuthorization.clone()
	} else {
		s.Model = cloneModel(m.model)
		s.Initial = m.vaultGeneration == 0 && m.syncRevision == 0
	}
	return s
}

// OpenAtRevision reads the candidate before checking and installing it under lock.
func (m *Manager) OpenAtRevision(revision MutationRevision, path string, key vault.MasterKey) error {
	if !m.revisionMatches(revision) {
		return ErrVaultSelectionChanged
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	prepared, err := decodeLocalOpen(path, content, key)
	if err != nil {
		return err
	}
	defer clear(prepared.Key.KeyFileData)
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.mutationRevision() {
		return ErrVaultSelectionChanged
	}
	if err := checkVaultFileRevision(path, content); err != nil {
		return err
	}
	repairPreparedLocalOpen(&prepared)
	prepared.Model = normalizeUnderRoot(prepared.Model, prepared.VaultRoot)
	m.applyPreparedLocalOpen(prepared)
	return nil
}

// OpenRemoteAtRevision opens a remote only on behalf of the specified revision.
func (m *Manager) OpenRemoteAtRevision(revision MutationRevision, client webdav.Client, path string, key vault.MasterKey) error {
	return m.openRemote(&revision, client, path, key)
}

// SaveAtRevision saves only the specified revision.
func (m *Manager) SaveAtRevision(revision MutationRevision) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.mutationRevision() {
		return ErrVaultSelectionChanged
	}
	return m.save()
}

// LockAtRevision locks only the specified revision.
func (m *Manager) LockAtRevision(revision MutationRevision) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.mutationRevision() {
		return ErrVaultSelectionChanged
	}
	return m.lock()
}

// UnlockAtRevision decodes off-lock and installs only on the specified revision.
func (m *Manager) UnlockAtRevision(revision MutationRevision, key vault.MasterKey) error {
	m.mu.Lock()
	if revision != m.mutationRevision() {
		m.mu.Unlock()
		return ErrVaultSelectionChanged
	}
	encoded := slices.Clone(m.encoded)
	m.mu.Unlock()

	prepared, err := PrepareUnlock(encoded, key)
	if err != nil {
		return err
	}
	defer clear(prepared.Key.KeyFileData)
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.mutationRevision() {
		return ErrVaultSelectionChanged
	}
	m.applyPreparedUnlock(prepared)
	return nil
}

func (m *Manager) revisionMatches(revision MutationRevision) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return revision == m.mutationRevision()
}
