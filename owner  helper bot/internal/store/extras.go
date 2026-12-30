package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// NSFWPackRecord represents a globally blacklisted sticker pack (/nsfw).
type NSFWPackRecord struct {
	SetID     int64     `json:"set_id"`
	ShortName string    `json:"short_name,omitempty"`
	AddedBy   int64     `json:"added_by"`
	AddedIn   int64     `json:"added_in"`
	AddedAt   time.Time `json:"added_at"`
}

// NSFWPackStore persists globally blocked sticker packs across all managed groups.
type NSFWPackStore struct {
	path   string
	mu     sync.RWMutex
	byID   map[int64]NSFWPackRecord
	byName map[string]int64
}

// OpenNSFWPackStore loads or initializes the global NSFW sticker pack store.
func OpenNSFWPackStore(path string) (*NSFWPackStore, error) {
	s := &NSFWPackStore{
		path:   path,
		byID:   make(map[int64]NSFWPackRecord),
		byName: make(map[string]int64),
	}
	var list []NSFWPackRecord
	if err := readJSONIfExists(path, &list); err != nil {
		return nil, err
	}
	for _, p := range list {
		s.byID[p.SetID] = p
		if p.ShortName != "" {
			s.byName[strings.ToLower(p.ShortName)] = p.SetID
		}
	}
	return s, nil
}

// Add registers a sticker pack globally.
func (s *NSFWPackStore) Add(rec NSFWPackRecord) (bool, error) {
	rec.AddedAt = time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byID[rec.SetID]; exists {
		return false, nil
	}
	s.byID[rec.SetID] = rec
	if rec.ShortName != "" {
		s.byName[strings.ToLower(rec.ShortName)] = rec.SetID
	}
	return true, s.saveLocked()
}

// Remove deletes a sticker pack by set ID or short name.
func (s *NSFWPackStore) Remove(setID int64, shortName string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if setID == 0 && shortName != "" {
		setID = s.byName[strings.ToLower(shortName)]
	}
	rec, exists := s.byID[setID]
	if !exists {
		return false, nil
	}
	delete(s.byID, setID)
	if rec.ShortName != "" {
		delete(s.byName, strings.ToLower(rec.ShortName))
	}
	return true, s.saveLocked()
}

// IsBlocked reports whether a sticker pack ID or short name is globally blocked.
func (s *NSFWPackStore) IsBlocked(setID int64, shortName string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if setID != 0 {
		if _, ok := s.byID[setID]; ok {
			return true
		}
	}
	if shortName != "" {
		if _, ok := s.byName[strings.ToLower(shortName)]; ok {
			return true
		}
	}
	return false
}

// Count returns total blocked sticker packs.
func (s *NSFWPackStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byID)
}

func (s *NSFWPackStore) saveLocked() error {
	list := make([]NSFWPackRecord, 0, len(s.byID))
	for _, r := range s.byID {
		list = append(list, r)
	}
	return writeJSONAtomic(s.path, list)
}

// CaseRecord tracks an enforcement decision sent to the group owner for confirmation.
type CaseRecord struct {
	ID             string            `json:"id"`
	ChatID         int64             `json:"chat_id"`
	ChatTitle      string            `json:"chat_title"`
	OffenderID     int64             `json:"offender_id"`
	OffenderName   string            `json:"offender_name"`
	OffenderRole   string            `json:"offender_role"` // "member" or "admin"
	ActionTaken     string            `json:"action_taken"` // "banned", "demoted_muted", "demoted", "hard_banned", "ban_revoked", "owner_deleted"
	Category        string            `json:"category"`
	Confidence      float64           `json:"confidence,omitempty"`
	Reason          string            `json:"reason"`
	StickerSetID    int64             `json:"sticker_set_id,omitempty"`
	StickerSetShort string            `json:"sticker_set_short,omitempty"`
	PhotoHash       uint64            `json:"photo_hash,omitempty"`
	CustomEmojiIDs  []int64           `json:"custom_emoji_ids,omitempty"`
	PreviousRights  AdminRightsConfig `json:"previous_rights,omitempty"`
	PreviousRank    string            `json:"previous_rank,omitempty"`
	Status          string            `json:"status"` // "pending", "confirmed", "reverted", "permanent_ban"
	CreatedAt       time.Time         `json:"created_at"`
}

// CaseStore persists moderation/anti-nuke cases locally so DM buttons survive restarts.
type CaseStore struct {
	path  string
	mu    sync.RWMutex
	cases map[string]CaseRecord
}

// OpenCaseStore loads or initializes the moderation case store.
func OpenCaseStore(path string) (*CaseStore, error) {
	s := &CaseStore{
		path:  path,
		cases: make(map[string]CaseRecord),
	}
	var list []CaseRecord
	if err := readJSONIfExists(path, &list); err != nil {
		return nil, err
	}
	for _, c := range list {
		s.cases[c.ID] = c
	}
	return s, nil
}

// Create stores a new case with a short random hex ID.
func (s *CaseStore) Create(rec CaseRecord) (CaseRecord, error) {
	if rec.ID == "" {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		rec.ID = hex.EncodeToString(b)
	}
	rec.CreatedAt = time.Now().UTC()
	if rec.Status == "" {
		rec.Status = "pending"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cases[rec.ID] = rec
	return rec, s.saveLocked()
}

// Get retrieves a case by ID.
func (s *CaseStore) Get(id string) (CaseRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.cases[id]
	return c, ok
}

// SetStatus updates a case's resolution status.
func (s *CaseStore) SetStatus(id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cases[id]
	if !ok {
		return fmt.Errorf("case %s not found", id)
	}
	c.Status = status
	s.cases[id] = c
	return s.saveLocked()
}

func (s *CaseStore) saveLocked() error {
	list := make([]CaseRecord, 0, len(s.cases))
	for _, c := range s.cases {
		list = append(list, c)
	}
	return writeJSONAtomic(s.path, list)
}

// MediaVerdict stores a cached AI safety verdict for a sticker/emoji/media document ID.
type MediaVerdict struct {
	Safe       bool      `json:"safe"`
	Category   string    `json:"category,omitempty"`
	Confidence float64   `json:"confidence,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
}

// MediaCacheStore caches AI moderation results by document key to avoid duplicate API calls.
type MediaCacheStore struct {
	path  string
	mu    sync.RWMutex
	items map[string]MediaVerdict
}

// OpenMediaCacheStore loads or initializes the media verdict cache.
func OpenMediaCacheStore(path string) (*MediaCacheStore, error) {
	s := &MediaCacheStore{
		path:  path,
		items: make(map[string]MediaVerdict),
	}
	_ = readJSONIfExists(path, &s.items)
	if s.items == nil {
		s.items = make(map[string]MediaVerdict)
	}
	return s, nil
}

// Get returns a cached verdict if present.
func (s *MediaCacheStore) Get(key string) (MediaVerdict, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.items[key]
	return v, ok
}

// Set saves a verdict to memory and disk.
func (s *MediaCacheStore) Set(key string, v MediaVerdict) {
	v.CheckedAt = time.Now().UTC()
	s.mu.Lock()
	s.items[key] = v
	_ = writeJSONAtomic(s.path, s.items)
	s.mu.Unlock()
}

// GlobalDefaults stores bot-wide anti-nuke defaults configurable by the main bot owner.
type GlobalDefaults struct {
	DailyBanLimit   int `json:"daily_ban_limit"`
	RevokeHours     int `json:"revoke_hours"`
	BurstWindowSec  int `json:"burst_window_sec"`
	BurstDemoteTrig int `json:"burst_demote_trig"`
	BurstDemoteMax  int `json:"burst_demote_max"`
}

// GlobalDefaultsStore persists main-owner default anti-nuke values.
type GlobalDefaultsStore struct {
	path string
	mu   sync.RWMutex
	val  GlobalDefaults
}

// OpenGlobalDefaultsStore loads saved defaults or initializes with fallback values from config.
func OpenGlobalDefaultsStore(path string, fallback GlobalDefaults) (*GlobalDefaultsStore, error) {
	s := &GlobalDefaultsStore{
		path: path,
		val:  fallback,
	}
	var loaded GlobalDefaults
	if err := readJSONIfExists(path, &loaded); err != nil {
		return nil, err
	}
	if loaded.DailyBanLimit > 0 {
		s.val.DailyBanLimit = loaded.DailyBanLimit
	}
	if loaded.RevokeHours > 0 {
		s.val.RevokeHours = loaded.RevokeHours
	}
	if loaded.BurstWindowSec > 0 {
		s.val.BurstWindowSec = loaded.BurstWindowSec
	}
	if loaded.BurstDemoteTrig > 0 {
		s.val.BurstDemoteTrig = loaded.BurstDemoteTrig
	}
	if loaded.BurstDemoteMax > 0 {
		s.val.BurstDemoteMax = loaded.BurstDemoteMax
	}
	return s, nil
}

// Get returns current global defaults.
func (s *GlobalDefaultsStore) Get() GlobalDefaults {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.val
}

// Update modifies and saves global defaults atomically.
func (s *GlobalDefaultsStore) Update(fn func(d *GlobalDefaults)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.val)
	return writeJSONAtomic(s.path, s.val)
}

func readJSONIfExists(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}
