package session

import "git.julianfamily.org/keepassgo/internal/vault"

type profileRevision struct {
	profile vault.RemoteProfile
	present bool
}

func profileRevisions(profiles []vault.RemoteProfile) (map[string]profileRevision, error) {
	revisions := make(map[string]profileRevision, len(profiles))
	for _, profile := range profiles {
		if _, ok := revisions[profile.ID]; ok {
			return nil, ErrRemoteProfileConflict
		}
		revisions[profile.ID] = profileRevision{profile: profile, present: true}
	}
	return revisions, nil
}

// mergeRemoteProfiles reconciles profiles separately from entry and group
// placement. Absence counts as deletion only with a shared baseline.
func mergeRemoteProfiles(base, local, peer []vault.RemoteProfile, sharedBaseline bool) ([]vault.RemoteProfile, error) {
	var ancestor map[string]profileRevision
	var err error
	if sharedBaseline {
		ancestor, err = profileRevisions(base)
		if err != nil {
			return nil, err
		}
	}
	ours, err := profileRevisions(local)
	if err != nil {
		return nil, err
	}
	theirs, err := profileRevisions(peer)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(ours)+len(theirs))
	var result []vault.RemoteProfile
	for _, revisions := range [][]vault.RemoteProfile{peer, local} {
		for _, profile := range revisions {
			if seen[profile.ID] {
				continue
			}
			seen[profile.ID] = true
			selected, err := chooseProfileRevision(ancestor[profile.ID], ours[profile.ID], theirs[profile.ID], sharedBaseline)
			if err != nil {
				return nil, err
			}
			if selected.present {
				result = append(result, selected.profile)
			}
		}
	}
	return result, nil
}

func chooseProfileRevision(base, local, peer profileRevision, sharedBaseline bool) (profileRevision, error) {
	switch {
	case local == peer:
		return local, nil
	case sharedBaseline && local == base:
		return peer, nil
	case sharedBaseline && peer == base:
		return local, nil
	case !sharedBaseline && !local.present:
		return peer, nil
	case !sharedBaseline && !peer.present:
		return local, nil
	default:
		return profileRevision{}, ErrRemoteProfileConflict
	}
}
