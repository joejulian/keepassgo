package session

import "git.julianfamily.org/keepassgo/internal/vault"

type profileRevision struct {
	profile vault.RemoteProfile
	present bool
}

func profileRevisions(profiles []vault.RemoteProfile) (map[string]profileRevision, error) {
	revisions := make(map[string]profileRevision, len(profiles))
	for _, profile := range profiles {
		if existing, ok := revisions[profile.ID]; ok && existing.profile != profile {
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
			b, l, r := ancestor[profile.ID], ours[profile.ID], theirs[profile.ID]
			var selected profileRevision
			switch {
			case l == r:
				selected = l
			case sharedBaseline && l == b:
				selected = r
			case sharedBaseline && r == b:
				selected = l
			case !sharedBaseline && !l.present:
				selected = r
			case !sharedBaseline && !r.present:
				selected = l
			default:
				return nil, ErrRemoteProfileConflict
			}
			if selected.present {
				result = append(result, selected.profile)
			}
		}
	}
	return result, nil
}
