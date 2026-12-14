package web

import (
	"encoding/json"
	"path/filepath"
	"regexp"
)

// Only normalized metadata is returned to the browser. In particular, the
// session ID and the path to the transcript remain local to the server.
type activeSuperStatus struct {
	superStatusline
	Kind      string `json:"kind"`
	Source    string `json:"source,omitempty"`
	CtxWindow string `json:"ctx_window,omitempty"`
}

type superHookStatus struct {
	SessionID string `json:"session_id"`
	superStatusline
}

var (
	superHookStatusCache superSidecarCache[superHookStatus]
	statusSessionID      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func superStatusSourceFor(cfg Config, superName, primary string) (superSessionSnapshot, string) {
	sess := readSuperSessionSnapshotFor(cfg.SuperHome, superName, primary)
	if !statusSessionID.MatchString(sess.SessionID) {
		return sess, ""
	}
	switch sess.Kind {
	case "agy", "claude":
		return sess, filepath.Join(cfg.SuperHome, "state", "super-status", sess.Kind+"-"+sess.SessionID+".json")
	default:
		return sess, ""
	}
}

func activeSuperStatusSourceNamed(cfg Config) (string, string, superSessionSnapshot, string) {
	state := readSuperRoutingState(cfg)
	sess, source := superStatusSourceFor(cfg, state.DefaultSuper, state.Primary)
	return state.DefaultSuper, state.Primary, sess, source
}

func activeSuperStatusSource(cfg Config) (superSessionSnapshot, string) {
	_, _, sess, source := activeSuperStatusSourceNamed(cfg)
	return sess, source
}

func allSuperStatusSourceKeys(cfg Config) []string {
	state := readSuperRoutingState(cfg)
	out := make([]string, 0, len(state.Profiles))
	for _, prof := range state.Profiles {
		_, source := superStatusSourceFor(cfg, prof.Name, state.Primary)
		if source != "" {
			out = append(out, prof.Name+"="+statFileKeyString(source))
		}
	}
	return out
}

func readActiveSuperStatus(sess superSessionSnapshot, source string) *activeSuperStatus {
	if source == "" {
		return nil
	}
	snap := superHookStatusCache.get(source, superStatuslineMaxBytes, func(raw []byte) *superHookStatus {
		var in superHookStatus
		if json.Unmarshal(raw, &in) != nil {
			return nil
		}
		clean := cleanSuperStatusline(in.superStatusline)
		if clean == nil || clean.UpdatedAt == "" {
			return nil
		}
		in.superStatusline = *clean
		return &in
	})
	if snap == nil || snap.SessionID != sess.SessionID {
		return nil
	}
	return &activeSuperStatus{superStatusline: snap.superStatusline, Kind: sess.Kind}
}
