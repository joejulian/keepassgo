package vaultview

import "git.julianfamily.org/keepassgo/internal/vault"

// HiddenRoot returns the single KDBX root group that should be treated as the
// vault container rather than as a user-visible child group.
func HiddenRoot(model vault.Model) string {
	if hasGroup(model.Groups, []string{KeepassRoot}) {
		return KeepassRoot
	}
	if usesTopLevelRoot(model, KeepassRoot) {
		return KeepassRoot
	}
	if model.RootGroupName != "" {
		return model.RootGroupName
	}
	return ""
}

func hasGroup(groups [][]string, path []string) bool {
	for _, group := range groups {
		if len(group) != len(path) {
			continue
		}
		match := true
		for i := range group {
			if group[i] != path[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
