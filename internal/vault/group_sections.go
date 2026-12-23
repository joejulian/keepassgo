package vault

// NormalizeEntryPath resolves the legacy Root alias used by internal writers
// to the ordinary storage root, before the path is validated or stored.
// A literal child called Root can still be addressed as keepass/Root.
func (m Model) NormalizeEntryPath(path []string) []string {
	if !m.HasGroupRoot() {
		return clonePath(path)
	}
	if len(path) > 0 && (path[0] == "Root" || path[0] == m.RootGroupName) {
		return append([]string{keepassRoot}, path[1:]...)
	}
	return regularPersistencePath(path, keepassRoot)
}

// ValidateEntryPath rejects an ordinary entry destination that KDBX would
// reopen as a template or a recycled entry. Perform it before applying edits
// received from the UI or API, including those that implicitly create groups.
func (m Model) ValidateEntryPath(path []string) error {
	return m.validateGroupSection(regularPersistencePath(path, persistenceRootName(m)), groupCollectionEntries)
}

func (m Model) validateGroupSource(path []string) error {
	// Check the section the caller addressed before groupEditPath can
	// translate an ordinary path into a hidden group's synthetic alias.
	if m.isGroupAnchor(path) {
		return ErrGroupAnchor
	}
	return m.validateGroupEditPath(path, m.groupEditSection(path))
}

func (m Model) validateGroupEditPath(path []string, section groupCollection) error {
	m.RootGroupName = persistenceRootName(m)
	return m.validateGroupSection(m.persistedGroupPath(path), section)
}

func (m Model) validateGroupSection(path []string, section groupCollection) error {
	for i, anchor := range [][]string{m.TemplatesPath, m.RecycleBinPath} {
		if len(anchor) == 0 {
			continue
		}
		anchorSection := groupCollectionTemplates + groupCollection(i)
		physical := specialPersistencePath(anchor, persistenceRootName(m), anchor[len(anchor)-1])
		if section != anchorSection && hasPathPrefix(path, physical) {
			return ErrReservedGroupPath
		}
	}
	return nil
}

// validateKDBXGroupSections also protects callers that assemble a Model
// directly, without applying edits through the UI or API.
func (m Model) validateKDBXGroupSections(root string) error {
	if len(m.TemplatesPath) == 0 && len(m.RecycleBinPath) == 0 {
		return nil
	}
	m.RootGroupName = root
	for _, section := range []groupCollection{groupCollectionTemplates, groupCollectionRecycleBin} {
		path := m.TemplatesPath
		if section == groupCollectionRecycleBin {
			path = m.RecycleBinPath
		}
		if len(path) != 0 {
			physical := specialPersistencePath(path, root, path[len(path)-1])
			if err := m.validateGroupSection(physical, section); err != nil {
				return err
			}
		}
	}
	for _, group := range m.Groups {
		if err := m.validateGroupSection(m.persistedGroupPath(group), m.groupEditSection(group)); err != nil {
			return err
		}
	}
	for section, entries := range [...][]Entry{m.Entries, m.Templates, m.RecycleBin} {
		for _, entry := range entries {
			collection := groupCollection(section)
			if err := m.validateGroupSection(m.entryGroupPath(entry.Path, collection), collection); err != nil {
				return err
			}
		}
	}
	return nil
}
