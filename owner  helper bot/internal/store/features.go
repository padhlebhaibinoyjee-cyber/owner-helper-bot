package store

import (
	"fmt"
	"sync"
	"time"
)

// CustomLinkButton represents a customizable title+URL inline button.
type CustomLinkButton struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// GlobalAutoDMConfig stores bot-owner settings for automatic DM on group join requests.
type GlobalAutoDMConfig struct {
	Enabled    bool               `json:"enabled"`
	BannerPath string             `json:"banner_path,omitempty"`
	Buttons    []CustomLinkButton `json:"buttons,omitempty"`
}

// GlobalAutoDMStore persists global join-request auto-DM config on disk.
type GlobalAutoDMStore struct {
	path string
	mu   sync.RWMutex
	cfg  GlobalAutoDMConfig
}

// OpenGlobalAutoDMStore loads or initializes the global join-request auto-DM store.
func OpenGlobalAutoDMStore(path string) (*GlobalAutoDMStore, error) {
	s := &GlobalAutoDMStore{
		path: path,
		cfg:  GlobalAutoDMConfig{Enabled: false},
	}
	if err := readJSONIfExists(path, &s.cfg); err != nil {
		return nil, err
	}
	return s, nil
}

// Get returns a copy of the config.
func (s *GlobalAutoDMStore) Get() GlobalAutoDMConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.cfg
	if c.Buttons != nil {
		b := make([]CustomLinkButton, len(c.Buttons))
		copy(b, c.Buttons)
		c.Buttons = b
	}
	return c
}

// Update modifies and saves the config atomically.
func (s *GlobalAutoDMStore) Update(fn func(c *GlobalAutoDMConfig)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
	return writeJSONAtomic(s.path, s.cfg)
}

// JoinRequestStore tracks pending join requests so Auto-Approve Verify can accept either
// an existing member OR a user who has submitted a join request to the required channel/group.
type JoinRequestStore struct {
	path string
	mu   sync.RWMutex
	reqs map[string]time.Time // key: "<chatID>:<userID>"
}

// OpenJoinRequestStore loads or initializes the pending join request store.
func OpenJoinRequestStore(path string) (*JoinRequestStore, error) {
	s := &JoinRequestStore{
		path: path,
		reqs: make(map[string]time.Time),
	}
	_ = readJSONIfExists(path, &s.reqs)
	if s.reqs == nil {
		s.reqs = make(map[string]time.Time)
	}
	return s, nil
}

func jrKey(chatID, userID int64) string {
	return fmt.Sprintf("%d:%d", chatID, userID)
}

// Record stores a pending join request.
func (s *JoinRequestStore) Record(chatID, userID int64) {
	s.mu.Lock()
	s.reqs[jrKey(chatID, userID)] = time.Now().UTC()
	_ = writeJSONAtomic(s.path, s.reqs)
	s.mu.Unlock()
}

// HasPending reports whether userID has sent a join request to chatID within the last 30 days.
func (s *JoinRequestStore) HasPending(chatID, userID int64) bool {
	s.mu.RLock()
	ts, ok := s.reqs[jrKey(chatID, userID)]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	return time.Since(ts) < 30*24*time.Hour
}

// Clear removes a pending join request record once approved.
func (s *JoinRequestStore) Clear(chatID, userID int64) {
	s.mu.Lock()
	k := jrKey(chatID, userID)
	if _, ok := s.reqs[k]; ok {
		delete(s.reqs, k)
		_ = writeJSONAtomic(s.path, s.reqs)
	}
	s.mu.Unlock()
}
