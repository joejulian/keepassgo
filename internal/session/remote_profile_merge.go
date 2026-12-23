package session

import "git.julianfamily.org/keepassgo/internal/vault"

type profileRevision struct {
	profile vault.RemoteProfile
	present bool
}

func profileRevisions(profiles []vault.RemoteProfile) map[string]profileRevision {
	revisions := make(map[string]profileRevision, len(profiles))
	for _, profile := range profiles {
		revisions[profile.ID] = profileRevision{profile: profile, present: true}
	}
	return revisions
}

// mergeRemoteProfiles reconciles profiles separately from entry and group
// placement. Absence counts as deletion only with a shared baseline.
func mergeRemoteProfiles(base, local, peer []vault.RemoteProfile, sharedBaseline bool) ([]vault.RemoteProfile, error) {
	ancestor, ours, theirs := profileRevisions(base), profileRevisions(local), profileRevisions(peer)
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
