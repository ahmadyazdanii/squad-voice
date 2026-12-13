package server

import (
	"squadvoice/internal/invite"
)

// ResumeState is the part of a running host that must survive a restart for
// an update: who was admitted for this run ("allow once"), the active invites
// with their secrets, the lock, server-mutes, bans and the sharing and music
// policies. It holds secrets (invites); it may only be stored encrypted.
type ResumeState struct {
	Locked         bool           `json:"locked"`
	Admitted       [][32]byte     `json:"admitted"`
	Banned         [][32]byte     `json:"banned"`
	Revoked        [][32]byte     `json:"revoked"`
	Muted          [][32]byte     `json:"muted"`
	SharePolicy    SharePolicy    `json:"sharePolicy"`
	MusicPolicy    MusicPolicy    `json:"musicPolicy"`
	ShareLimitKbps int            `json:"shareLimitKbps"`
	Invites        []invite.State `json:"invites"`
}

// Bounds applied when loading, so a damaged file cannot make the server huge.
const maxResumeKeys = 4096

func keysOf(m map[[32]byte]struct{}, skip func([32]byte) bool) [][32]byte {
	out := make([][32]byte, 0, len(m))
	for k := range m {
		if skip == nil || !skip(k) {
			out = append(out, k)
		}
	}
	return out
}

// ExportResume captures the state to carry over a restart. The hosting user's
// own key is left out: the new process makes a new one.
func (s *Server) ExportResume() ResumeState {
	s.mu.RLock()
	st := ResumeState{
		Locked:   s.locked,
		Admitted: keysOf(s.admittedRun, s.isHostKey),
		Banned:   keysOf(s.banned, nil),
		Revoked:  keysOf(s.revoked, nil),
		Muted:    keysOf(s.mutedKeys, nil),
	}
	s.mu.RUnlock()
	st.SharePolicy, st.MusicPolicy = s.SharePolicy(), s.MusicPolicy()
	st.ShareLimitKbps = s.ShareUploadLimit()
	st.Invites = s.invites.Export()
	return st
}

// restore is called from Start, before any goroutine runs.
func (s *Server) restore(r *ResumeState) {
	add := func(dst map[[32]byte]struct{}, keys [][32]byte) {
		for i, k := range keys {
			if i >= maxResumeKeys {
				return
			}
			if k != ([32]byte{}) {
				dst[k] = struct{}{}
			}
		}
	}
	s.locked = r.Locked
	add(s.admittedRun, r.Admitted)
	add(s.banned, r.Banned)
	add(s.revoked, r.Revoked)
	add(s.mutedKeys, r.Muted)
	// A banned or revoked key is never admitted, whatever else the file says.
	for k := range s.banned {
		delete(s.admittedRun, k)
	}
	for k := range s.revoked {
		delete(s.admittedRun, k)
	}
	if r.SharePolicy <= SharePolicyNobody {
		s.sh.policy = r.SharePolicy
	}
	if r.MusicPolicy <= SharePolicyNobody {
		s.mh.policy = r.MusicPolicy
	}
	s.sh.limit = max(r.ShareLimitKbps, 0)
	s.vp.limitBps.Store(int64(s.sh.limit) * 125)
	s.invites.Restore(s.cfg.Identity.Public, r.Invites)
}

// IsAdmittedOnce reports whether key is admitted for this run (allow once or
// remembered) and has not left since.
func (s *Server) IsAdmittedOnce(key [32]byte) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.admittedRun[key]
	return ok
}
