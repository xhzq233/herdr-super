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

func activeSuperStatusSource(cfg Config) (superSessionSnapshot, string) {
	sess := readSuperSessionSnapshot(cfg.SuperHome)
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
