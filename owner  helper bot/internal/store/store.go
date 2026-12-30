package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// AdminRightsConfig stores toggleable Telegram admin permissions cleanly in JSON.
type AdminRightsConfig struct {
	ChangeInfo     bool `json:"change_info"`
	PostMessages   bool `json:"post_messages"`
	EditMessages   bool `json:"edit_messages"`
	DeleteMessages bool `json:"delete_messages"`
	BanUsers       bool `json:"ban_users"`
	InviteUsers    bool `json:"invite_users"`
	PinMessages    bool `json:"pin_messages"`
	ManageCall     bool `json:"manage_call"`
	ManageTopics   bool `json:"manage_topics"`
	AddAdmins      bool `json:"add_admins"`
	Anonymous      bool `json:"anonymous"`
}

// DefaultGroupRights returns the safe default rights for newly promoted group admins.
func DefaultGroupRights() AdminRightsConfig {
	return AdminRightsConfig{
		DeleteMessages: true,
		BanUsers:       true,
		InviteUsers:    true,
		PinMessages:    true,
		ManageCall:     true,
	}
}

// DefaultChannelRights returns the safe default rights for newly promoted channel admins.
func DefaultChannelRights() AdminRightsConfig {
	return AdminRightsConfig{
		PostMessages:   true,
		EditMessages:   true,
		DeleteMessages: true,
		InviteUsers:    true,
	}
}

// AdminRecord tracks an admin promoted or managed by this bot.
type AdminRecord struct {
	UserID          int64             `json:"user_id"`
	Name            string            `json:"name,omitempty"`
	Username        string            `json:"username,omitempty"`
	Rank            string            `json:"rank,omitempty"`
	Rights          AdminRightsConfig `json:"rights"`
	PromotedByBot   bool              `json:"promoted_by_bot"`
	PromotedBy      int64             `json:"promoted_by,omitempty"`
	BanRevokedUntil time.Time         `json:"ban_revoked_until,omitempty"`
	RestoreBanRight bool              `json:"restore_ban_right,omitempty"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

// GroupLogConfig controls which events are posted to a group's own log channel.
type GroupLogConfig struct {
	Initialized  bool `json:"initialized,omitempty"`
	Joins        bool `json:"joins"`
	Left         bool `json:"left"`
	JoinRequests bool `json:"join_requests"`
	BotAdded     bool `json:"bot_added"`
	Punishments  bool `json:"punishments"`
	Media        bool `json:"media"`
	BanMute      bool `json:"ban_mute"`
	Warns        bool `json:"warns"`
	Admin        bool `json:"admin"`
	Settings     bool `json:"settings"`
	Roles        bool `json:"roles"`
	TagEdited    bool `json:"tag_edited"`
}

// DefaultGroupLogConfig returns all log toggles enabled.
func DefaultGroupLogConfig() GroupLogConfig {
	return GroupLogConfig{
		Initialized:  true,
		Joins:        true,
		Left:         true,
		JoinRequests: true,
		BotAdded:     true,
		Punishments:  true,
		Media:        true,
		BanMute:      true,
		Warns:        true,
		Admin:        true,
		Settings:     true,
		Roles:        true,
		TagEdited:    true,
	}
}

// ForceJoinButton is one required channel/group button for per-group Auto-Approve (max 2).
type ForceJoinButton struct {
	Title        string `json:"title"`
	URL          string `json:"url"`
	TargetChatID int64  `json:"target_chat_id,omitempty"` // For verifying join or pending join request
}

// AutoApproveConfig configures per-group/channel join request auto-approval with verification.
type AutoApproveConfig struct {
	Enabled bool              `json:"enabled"`
	Buttons []ForceJoinButton `json:"buttons,omitempty"`
}

// ContentFilterConfig defines which content types are auto-deleted in a group.
type ContentFilterConfig struct {
	Stickers  bool `json:"stickers"`
	Videos    bool `json:"videos"`
	GIFs      bool `json:"gifs"`
	Photos    bool `json:"photos"`
	Posts     bool `json:"posts"` // forwarded messages / channel posts
	Documents bool `json:"documents"`
	Audio     bool `json:"audio"` // voice notes & audio files
}

// HasAny reports whether at least one content type filter is enabled.
func (c ContentFilterConfig) HasAny() bool {
	return c.Stickers || c.Videos || c.GIFs || c.Photos || c.Posts || c.Documents || c.Audio
}

// ScheduleConfig defines a daily time window during which selected content types are auto-deleted.
type ScheduleConfig struct {
	Enabled       bool                `json:"enabled"`
	StartHHMM     string              `json:"start_hhmm,omitempty"` // e.g. "23:00"
	EndHHMM       string              `json:"end_hhmm,omitempty"`   // e.g. "07:00"
	ApplyToAdmins bool                `json:"apply_to_admins"`
	Restricted    ContentFilterConfig `json:"restricted"`
}

// AntiNukeConfig controls suspicious admin ban monitoring per group.
type AntiNukeConfig struct {
	Enabled         bool `json:"enabled"` // Default OFF as requested
	DailyBanLimit   int  `json:"daily_ban_limit,omitempty"`
	RevokeHours     int  `json:"revoke_hours,omitempty"`
	BurstWindowSec  int  `json:"burst_window_sec,omitempty"`
	BurstDemoteMax  int  `json:"burst_demote_max,omitempty"`  // Under this count in burst window -> demote; over -> permanent ban
	BurstDemoteTrig int  `json:"burst_demote_trig,omitempty"` // Rapid bans in window to trigger burst protection
}

// ChatRecord represents a Telegram group, supergroup, or channel stored locally on disk.
type ChatRecord struct {
	ID              int64                 `json:"id"`
	Title           string                `json:"title"`
	Username        string                `json:"username,omitempty"`
	Type            string                `json:"type"` // "group", "supergroup", or "channel"
	OwnerID         int64                 `json:"owner_id,omitempty"`
	BotIsAdmin      bool                  `json:"bot_is_admin"`
	BotStatus       string                `json:"bot_status,omitempty"`
	MissingPerms    []string              `json:"missing_perms,omitempty"`
	MemberCount     int                   `json:"member_count,omitempty"`
	HasDefaultRight bool                  `json:"has_default_right,omitempty"`
	DefaultRights   AdminRightsConfig     `json:"default_rights"`
	ManagedAdmins   map[int64]AdminRecord `json:"managed_admins,omitempty"`
	ContentFilter   ContentFilterConfig   `json:"content_filter"`
	Schedule        ScheduleConfig        `json:"schedule"`
	AntiNuke        AntiNukeConfig        `json:"anti_nuke"`
	LogChannelID    int64                 `json:"log_channel_id,omitempty"`
	LogChannelTitle string                `json:"log_channel_title,omitempty"`
	LogConfig       GroupLogConfig        `json:"log_config"`
	AutoApprove     AutoApproveConfig     `json:"auto_approve"`
	GuardianOff     bool                  `json:"guardian_off,omitempty"`
	UpdatedAt       time.Time             `json:"updated_at"`
	LastVerifiedAt  time.Time             `json:"last_verified_at,omitempty"`
}

// IsGroup reports whether the chat is a group or supergroup.
func (c ChatRecord) IsGroup() bool {
	return c.Type == "group" || c.Type == "supergroup"
}

// IsChannel reports whether the chat is a channel.
func (c ChatRecord) IsChannel() bool {
	return c.Type == "channel"
}

// EffectiveDefaultRights returns custom default rights if set, else safe defaults for chat type.
func (c ChatRecord) EffectiveDefaultRights() AdminRightsConfig {
	if c.HasDefaultRight {
		return c.DefaultRights
	}
	if c.IsChannel() {
		return DefaultChannelRights()
	}
	return DefaultGroupRights()
}

// EffectiveLogConfig returns the group's log config (defaulting to all ON if never initialized).
func (c ChatRecord) EffectiveLogConfig() GroupLogConfig {
	if !c.LogConfig.Initialized {
		return DefaultGroupLogConfig()
	}
	return c.LogConfig
}

// Clone deep-copies mutable fields of ChatRecord.
func (c ChatRecord) Clone() ChatRecord {
	if c.MissingPerms != nil {
		c.MissingPerms = append([]string(nil), c.MissingPerms...)
	}
	if c.AutoApprove.Buttons != nil {
		btns := make([]ForceJoinButton, len(c.AutoApprove.Buttons))
		copy(btns, c.AutoApprove.Buttons)
		c.AutoApprove.Buttons = btns
	}
	if c.ManagedAdmins != nil {
		m := make(map[int64]AdminRecord, len(c.ManagedAdmins))
		for k, v := range c.ManagedAdmins {
			m[k] = v
		}
		c.ManagedAdmins = m
	}
	return c
}

// Store is a thread-safe local JSON file store for tracked chats.
type Store struct {
	path  string
	mu    sync.RWMutex
	chats map[int64]ChatRecord
}

// Open loads an existing local JSON store or initializes a new empty one.
func Open(path string) (*Store, error) {
	s := &Store{
		path:  path,
		chats: make(map[int64]ChatRecord),
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read store %s: %w", path, err)
	}
	if len(data) == 0 {
		return s, nil
	}

	var list []ChatRecord
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("decode store %s: %w", path, err)
	}
	for _, rec := range list {
		s.chats[rec.ID] = rec.Clone()
	}
	return s, nil
}

// Get returns a copy of a tracked chat record.
func (s *Store) Get(chatID int64) (ChatRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.chats[chatID]
	if !ok {
		return ChatRecord{}, false
	}
	return rec.Clone(), true
}

// List returns copies of all tracked chat records.
func (s *Store) List() []ChatRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ChatRecord, 0, len(s.chats))
	for _, rec := range s.chats {
		out = append(out, rec.Clone())
	}
	return out
}

// Upsert inserts or updates a chat record and persists the store atomically.
func (s *Store) Upsert(rec ChatRecord) error {
	rec.UpdatedAt = time.Now().UTC()
	cloned := rec.Clone()
	s.mu.Lock()
	s.chats[cloned.ID] = cloned
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// Update atomically modifies an existing (or new) chat record under the store write lock.
func (s *Store) Update(chatID int64, fn func(rec *ChatRecord)) (ChatRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.chats[chatID]
	if !ok {
		rec = ChatRecord{ID: chatID}
	} else {
		rec = rec.Clone()
	}
	fn(&rec)
	rec.UpdatedAt = time.Now().UTC()
	s.chats[chatID] = rec.Clone()
	if err := s.saveLocked(); err != nil {
		return ChatRecord{}, err
	}
	return rec, nil
}

// Delete removes a chat record by ID and persists the store atomically.
func (s *Store) Delete(chatID int64) error {
	s.mu.Lock()
	if _, exists := s.chats[chatID]; !exists {
		s.mu.Unlock()
		return nil
	}
	delete(s.chats, chatID)
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

func (s *Store) saveLocked() error {
	list := make([]ChatRecord, 0, len(s.chats))
	for _, rec := range s.chats {
		list = append(list, rec)
	}
	return writeJSONAtomic(s.path, list)
}

func writeJSONAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
	}

	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode json %s: %w", path, err)
	}

	tmp, err := os.CreateTemp(dir, ".store-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmpPath, path); err2 != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("replace file %s: %w", path, err2)
		}
	}
	return nil
}
