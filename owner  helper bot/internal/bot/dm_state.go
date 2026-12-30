package bot

import (
	"sync"
	"time"
)

const dmStateTTL = 5 * time.Minute

// DM action constants.
const (
	ActionAddAdmin         = "add_admin"
	ActionRemoveAdmin      = "remove_admin"
	ActionSetBanLimit      = "set_ban_limit"
	ActionSetRevokeHours   = "set_revoke_hours"
	ActionSetBurstTrig     = "set_burst_trig"
	ActionSetBurstMax      = "set_burst_max"
	ActionSetSchedStart    = "set_sched_start"
	ActionSetSchedEnd      = "set_sched_end"
	ActionDefaultBanLimit  = "def_ban_limit"
	ActionDefaultRevokeHrs = "def_revoke_hours"
	ActionSetLogChannel    = "set_log_channel"
	ActionAddAutoApprove   = "add_auto_approve"
	ActionGlobalBanner     = "global_banner"
	ActionGlobalAddBtn     = "global_add_btn"
)

// DMPendingState holds an active conversational input prompt in a user's DM.
type DMPendingState struct {
	Action    string
	ChatID    int64
	Filter    string
	Page      int
	ExpiresAt time.Time
}

// DMStateStore tracks pending conversational prompts per user in memory.
type DMStateStore struct {
	mu     sync.Mutex
	states map[int64]DMPendingState
}

// NewDMStateStore creates a new DMStateStore.
func NewDMStateStore() *DMStateStore {
	return &DMStateStore{
		states: make(map[int64]DMPendingState),
	}
}

// Set stores a pending prompt for userID.
func (s *DMStateStore) Set(userID int64, st DMPendingState) {
	st.ExpiresAt = time.Now().Add(dmStateTTL)
	s.mu.Lock()
	s.states[userID] = st
	s.mu.Unlock()
}

// Take retrieves and clears a non-expired pending prompt for userID.
func (s *DMStateStore) Take(userID int64) (DMPendingState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[userID]
	if !ok {
		return DMPendingState{}, false
	}
	delete(s.states, userID)
	if time.Now().After(st.ExpiresAt) {
		return DMPendingState{}, false
	}
	return st, true
}

// Clear removes any pending prompt for userID.
func (s *DMStateStore) Clear(userID int64) {
	s.mu.Lock()
	delete(s.states, userID)
	s.mu.Unlock()
}
