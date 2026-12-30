package store

import (
	"math/bits"
	"sync"
	"time"
)

// HashBlockRecord represents a globally blocked perceptual image hash (dHash).
type HashBlockRecord struct {
	Hash     uint64    `json:"hash"`
	Label    string    `json:"label,omitempty"`
	AddedBy  int64     `json:"added_by"`
	AddedIn  int64     `json:"added_in"`
	AddedAt  time.Time `json:"added_at"`
}

// HashBlockStore persists globally blocked perceptual image hashes across all groups.
type HashBlockStore struct {
	path   string
	mu     sync.RWMutex
	hashes map[uint64]HashBlockRecord
}

// OpenHashBlockStore loads or initializes the global image dHash blocklist.
func OpenHashBlockStore(path string) (*HashBlockStore, error) {
	s := &HashBlockStore{
		path:   path,
		hashes: make(map[uint64]HashBlockRecord),
	}
	var list []HashBlockRecord
	if err := readJSONIfExists(path, &list); err != nil {
		return nil, err
	}
	for _, r := range list {
		s.hashes[r.Hash] = r
	}
	return s, nil
}

// Add registers a perceptual hash globally.
func (s *HashBlockStore) Add(rec HashBlockRecord) (bool, error) {
	rec.AddedAt = time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.hashes[rec.Hash]; exists {
		return false, nil
	}
	s.hashes[rec.Hash] = rec
	return true, s.saveLocked()
}

// Remove deletes a perceptual hash (or closest match within maxDist).
func (s *HashBlockStore) Remove(hash uint64, maxDist int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.hashes[hash]; exists {
		delete(s.hashes, hash)
		return true, s.saveLocked()
	}
	for h := range s.hashes {
		if bits.OnesCount64(h^hash) <= maxDist {
			delete(s.hashes, h)
			return true, s.saveLocked()
		}
	}
	return false, nil
}

// Matches reports whether hash is within maxDist bits of any blocked hash.
func (s *HashBlockStore) Matches(hash uint64, maxDist int) (HashBlockRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.hashes[hash]; ok {
		return r, true
	}
	for h, r := range s.hashes {
		if bits.OnesCount64(h^hash) <= maxDist {
			return r, true
		}
	}
	return HashBlockRecord{}, false
}

// Count returns total blocked image hashes.
func (s *HashBlockStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.hashes)
}

func (s *HashBlockStore) saveLocked() error {
	list := make([]HashBlockRecord, 0, len(s.hashes))
	for _, r := range s.hashes {
		list = append(list, r)
	}
	return writeJSONAtomic(s.path, list)
}

// EmojiBlockStore persists globally blocked Telegram custom emoji document IDs.
type EmojiBlockStore struct {
	path string
	mu   sync.RWMutex
	ids  map[int64]time.Time
}

// OpenEmojiBlockStore loads or initializes the global custom emoji blocklist.
func OpenEmojiBlockStore(path string) (*EmojiBlockStore, error) {
	s := &EmojiBlockStore{
		path: path,
		ids:  make(map[int64]time.Time),
	}
	_ = readJSONIfExists(path, &s.ids)
	if s.ids == nil {
		s.ids = make(map[int64]time.Time)
	}
	return s, nil
}

// Add blocks a custom emoji document ID globally.
func (s *EmojiBlockStore) Add(docID int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.ids[docID]; ok {
		return false, nil
	}
	s.ids[docID] = time.Now().UTC()
	return true, writeJSONAtomic(s.path, s.ids)
}

// Remove unblocks a custom emoji document ID globally.
func (s *EmojiBlockStore) Remove(docID int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.ids[docID]; !ok {
		return false, nil
	}
	delete(s.ids, docID)
	return true, writeJSONAtomic(s.path, s.ids)
}

// IsBlocked reports whether docID is globally blocked.
func (s *EmojiBlockStore) IsBlocked(docID int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.ids[docID]
	return ok
}

// Count returns total blocked custom emojis.
func (s *EmojiBlockStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.ids)
}
