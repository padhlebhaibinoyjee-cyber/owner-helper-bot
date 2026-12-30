package bot

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/moderator"
	"owner-helper/internal/store"
)

// MediaTypeKeys maps content filter keys to user-friendly labels.
var ContentFilterItems = []struct {
	Key   string
	Label string
}{
	{Key: "stickers", Label: "Stickers"},
	{Key: "gifs", Label: "GIFs"},
	{Key: "videos", Label: "Videos"},
	{Key: "photos", Label: "Photos"},
	{Key: "posts", Label: "Posts/Forwards"},
	{Key: "docs", Label: "Documents"},
	{Key: "audio", Label: "Audio/Voice"},
}

// GetContentFlag returns the state of a content filter field.
func GetContentFlag(cf store.ContentFilterConfig, key string) bool {
	switch key {
	case "stickers":
		return cf.Stickers
	case "gifs":
		return cf.GIFs
	case "videos":
		return cf.Videos
	case "photos":
		return cf.Photos
	case "posts":
		return cf.Posts
	case "docs":
		return cf.Documents
	case "audio":
		return cf.Audio
	default:
		return false
	}
}

// ToggleContentFlag toggles a content filter field.
func ToggleContentFlag(cf store.ContentFilterConfig, key string) (store.ContentFilterConfig, bool) {
	switch key {
	case "stickers":
		cf.Stickers = !cf.Stickers
	case "gifs":
		cf.GIFs = !cf.GIFs
	case "videos":
		cf.Videos = !cf.Videos
	case "photos":
		cf.Photos = !cf.Photos
	case "posts":
		cf.Posts = !cf.Posts
	case "docs":
		cf.Documents = !cf.Documents
	case "audio":
		cf.Audio = !cf.Audio
	default:
		return cf, false
	}
	return cf, true
}

// extractStickerSet extracts the sticker pack ID from a sticker DocumentObj.
func extractStickerSet(doc *telegram.DocumentObj) (setID int64, shortName string, ok bool) {
	if doc == nil {
		return 0, "", false
	}
	for _, attr := range doc.Attributes {
		sa, isSticker := attr.(*telegram.DocumentAttributeSticker)
		if !isSticker || sa.Stickerset == nil {
			continue
		}
		switch ss := sa.Stickerset.(type) {
		case *telegram.InputStickerSetID:
			return ss.ID, "", true
		case *telegram.InputStickerSetShortName:
			return 0, ss.ShortName, true
		}
	}
	return 0, "", false
}

// shouldDeleteByContentFilter checks both always-on filters and daily schedule restrictions.
func (s *Service) shouldDeleteByContentFilter(rec store.ChatRecord, msg *telegram.NewMessage, senderIsAdmin bool) (bool, string) {
	if msg == nil {
		return false, ""
	}
	kind := detectMessageContentKind(msg)
	if kind == "" {
		return false, ""
	}

	// Always-on content filter applies to non-admins.
	if !senderIsAdmin && GetContentFlag(rec.ContentFilter, kind) {
		return true, "blocked_" + kind
	}

	// Scheduled daily restriction window (no mercy auto-delete!).
	if rec.Schedule.Enabled && isScheduleActive(rec.Schedule, s.location, time.Now()) {
		if (!senderIsAdmin || rec.Schedule.ApplyToAdmins) && GetContentFlag(rec.Schedule.Restricted, kind) {
			return true, "schedule_" + kind
		}
	}
	return false, ""
}

func detectMessageContentKind(msg *telegram.NewMessage) string {
	if msg.IsForward() {
		return "posts"
	}
	switch {
	case msg.Sticker() != nil:
		return "stickers"
	case msg.Animation() != nil:
		return "gifs"
	case msg.Video() != nil:
		return "videos"
	case msg.Photo() != nil:
		return "photos"
	case msg.Voice() != nil || msg.Audio() != nil:
		return "audio"
	case msg.Document() != nil:
		return "docs"
	default:
		return ""
	}
}

func isScheduleActive(sched store.ScheduleConfig, loc *time.Location, now time.Time) bool {
	startMin, ok1 := parseHHMM(sched.StartHHMM)
	endMin, ok2 := parseHHMM(sched.EndHHMM)
	if !ok1 || !ok2 || startMin == endMin {
		return false
	}
	if loc == nil {
		loc = time.UTC
	}
	t := now.In(loc)
	cur := t.Hour()*60 + t.Minute()
	if startMin < endMin {
		return cur >= startMin && cur < endMin
	}
	// Overnight window (e.g. 23:00 -> 07:00)
	return cur >= startMin || cur < endMin
}

func parseHHMM(s string) (int, bool) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func normalizeHHMM(s string) (string, bool) {
	mins, ok := parseHHMM(s)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%02d:%02d", mins/60, mins%60), true
}

// CheckAndEnforceBlockedBatch checks whether a message contains any sticker from a globally blocked
// NSFW pack, any blocked custom emoji, or any photo matching a blocked dHash.
// Per user spec: takes FULL enforcement action immediately (forward evidence, delete, ban member /
// demote+mute admin / delete-only owner + confirmation buttons)!
func (s *Service) CheckAndEnforceBlockedBatch(rec store.ChatRecord, msg *telegram.NewMessage) bool {
	if msg == nil {
		return false
	}

	// 1. Globally blocked sticker pack (instant check — zero download!).
	if st := msg.Sticker(); st != nil {
		if setID, shortName, ok := extractStickerSet(st); ok && s.nsfwPacks.IsBlocked(setID, shortName) {
			s.enforceGuardianViolation(rec, msg, store.MediaVerdict{
				Safe:       false,
				Category:   "nudity_pack",
				Confidence: 1.0,
				Reason:     fmt.Sprintf("Sticker belongs to globally blocked NSFW pack (%d).", setID),
			})
			return true
		}
	}

	// 2. Globally blocked custom premium emoji IDs.
	if s.emojis != nil && s.emojis.Count() > 0 && msg.Message != nil && len(msg.Message.Entities) > 0 {
		for _, ent := range msg.Message.Entities {
			if ce, ok := ent.(*telegram.MessageEntityCustomEmoji); ok && s.emojis.IsBlocked(ce.DocumentID) {
				s.enforceGuardianViolation(rec, msg, store.MediaVerdict{
					Safe:       false,
					Category:   "blocked_emoji",
					Confidence: 1.0,
					Reason:     fmt.Sprintf("Message contains globally blocked custom emoji (%d).", ce.DocumentID),
				})
				return true
			}
		}
	}

	// 3. Globally blocked photo perceptual dHash (resized/recompressed copies match too!).
	if s.hashes != nil && s.hashes.Count() > 0 {
		if photo := msg.Photo(); photo != nil {
			if hash, ok := s.computePhotoDHash(photo); ok {
				if _, matched := s.hashes.Matches(hash, 6); matched {
					s.enforceGuardianViolation(rec, msg, store.MediaVerdict{
						Safe:       false,
						Category:   "blocked_photo",
						Confidence: 1.0,
						Reason:     fmt.Sprintf("Photo matches globally blocked NSFW hash (%x).", hash),
					})
					return true
				}
			}
		}
	}

	return false
}

func (s *Service) computePhotoDHash(photo *telegram.PhotoObj) (uint64, bool) {
	if photo == nil {
		return 0, false
	}
	tmpDir := filepath.Join(os.TempDir(), "owner-helper-scan")
	_ = os.MkdirAll(tmpDir, 0o755)
	tmpFile := filepath.Join(tmpDir, fmt.Sprintf("hash_%d.jpg", photo.ID))
	downloaded, err := s.client.DownloadMedia(photo, &telegram.DownloadOptions{FileName: tmpFile})
	if err != nil {
		return 0, false
	}
	defer os.Remove(downloaded)
	b, err := os.ReadFile(downloaded)
	if err != nil {
		return 0, false
	}
	return moderator.ComputeDHash(b)
}
