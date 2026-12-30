package bot

import (
	"context"
	"fmt"
	"html"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/moderator"
	"owner-helper/internal/store"
)

type guardianScanTracker struct {
	mu       sync.Mutex
	inFlight map[string]chan struct{}
}

func newGuardianScanTracker() *guardianScanTracker {
	return &guardianScanTracker{inFlight: make(map[string]chan struct{})}
}

// acquire returns (doneCh, isLeader). If another goroutine is already scanning the same key,
// the caller waits on doneCh so duplicate burst stickers get the exact verdict instead of being skipped!
func (g *guardianScanTracker) acquire(key string) (chan struct{}, bool) {
	if key == "" {
		return nil, true
	}
	g.mu.Lock()
	if ch, busy := g.inFlight[key]; busy {
		g.mu.Unlock()
		return ch, false
	}
	ch := make(chan struct{})
	g.inFlight[key] = ch
	g.mu.Unlock()
	return ch, true
}

func (g *guardianScanTracker) release(key string) {
	if key == "" {
		return
	}
	g.mu.Lock()
	if ch, ok := g.inFlight[key]; ok {
		close(ch)
		delete(g.inFlight, key)
	}
	g.mu.Unlock()
}

// InspectMessageWithGuardian runs AI safety scanning on photos, stickers, and custom premium emojis.
func (s *Service) InspectMessageWithGuardian(ctx context.Context, rec store.ChatRecord, msg *telegram.NewMessage) {
	if s.scanner == nil || !s.scanner.Enabled() || rec.GuardianOff || msg == nil {
		return
	}

	// Never scan the bot's own messages. (Group OWNER media IS scanned and auto-deleted if unsafe!)
	senderID := msg.SenderID()
	if senderID != 0 && senderID == s.botID {
		return
	}

	// 1. Check photo.
	if photo := msg.Photo(); photo != nil {
		key := fmt.Sprintf("photo_%d", photo.ID)
		if v, ok := s.scanCachedMedia(ctx, key, photo, "image/jpeg"); ok && !v.Safe {
			s.enforceGuardianViolation(rec, msg, v)
			return
		}
	}

	// 2. Check sticker (static image webp OR video sticker webm) — else-if prevents scanning webm stickers twice!
	if st := msg.Sticker(); st != nil {
		key := fmt.Sprintf("doc_%d", st.ID)
		mime := stickerMime(st)
		if mime == "" {
			log.Printf("guardian skip unsupported sticker mime=%q in chat %d (doc=%d)", st.MimeType, rec.ID, st.ID)
		} else {
			if v, ok := s.scanCachedMedia(ctx, key, st, mime); ok && !v.Safe {
				s.enforceGuardianViolation(rec, msg, v)
				return
			}
		}
	} else if anim := msg.Animation(); anim != nil {
		key := fmt.Sprintf("anim_%d", anim.ID)
		if mime := stickerMime(anim); mime != "" {
			if v, ok := s.scanCachedMedia(ctx, key, anim, mime); ok && !v.Safe {
				s.enforceGuardianViolation(rec, msg, v)
				return
			}
		}
	} else if vid := msg.Video(); vid != nil && vid.Size > 0 && vid.Size <= 8<<20 {
		key := fmt.Sprintf("vid_%d", vid.ID)
		if mime := stickerMime(vid); mime != "" {
			if v, ok := s.scanCachedMedia(ctx, key, vid, mime); ok && !v.Safe {
				s.enforceGuardianViolation(rec, msg, v)
				return
			}
		}
	}

	// 3. Check custom premium emojis embedded in message text/caption.
	if msg.Message != nil && len(msg.Message.Entities) > 0 {
		var docIDs []int64
		seen := make(map[int64]bool)
		for _, ent := range msg.Message.Entities {
			ce, ok := ent.(*telegram.MessageEntityCustomEmoji)
			if !ok || ce.DocumentID == 0 || seen[ce.DocumentID] {
				continue
			}
			seen[ce.DocumentID] = true
			docIDs = append(docIDs, ce.DocumentID)
			if len(docIDs) >= 5 { // Cap per message to keep scanning fast
				break
			}
		}
		if len(docIDs) > 0 {
			docs, err := s.client.MessagesGetCustomEmojiDocuments(docIDs)
			if err == nil {
				for _, d := range docs {
					doc, ok := d.(*telegram.DocumentObj)
					if !ok {
						continue
					}
					key := fmt.Sprintf("emoji_%d", doc.ID)
					mime := stickerMime(doc)
					if mime == "" {
						continue
					}
					if v, ok := s.scanCachedMedia(ctx, key, doc, mime); ok && !v.Safe {
						s.enforceGuardianViolation(rec, msg, v)
						return
					}
				}
			}
		}
	}
}

func (s *Service) scanCachedMedia(ctx context.Context, cacheKey string, media any, mimeType string) (store.MediaVerdict, bool) {
	if cached, ok := s.mediaCache.Get(cacheKey); ok {
		log.Printf("guardian cache-hit %s -> safe=%v cat=%s conf=%.2f", cacheKey, cached.Safe, cached.Category, cached.Confidence)
		return cached, true
	}
	waitCh, isLeader := s.scanTracker.acquire(cacheKey)
	if !isLeader {
		// Wait for the in-flight scan of the same media so burst duplicates are ALSO caught & deleted!
		select {
		case <-waitCh:
		case <-ctx.Done():
			return store.MediaVerdict{Safe: true}, false
		}
		if cached, ok := s.mediaCache.Get(cacheKey); ok {
			return cached, true
		}
		return store.MediaVerdict{Safe: true}, false
	}
	defer s.scanTracker.release(cacheKey)

	// Re-check cache after acquiring lock.
	if cached, ok := s.mediaCache.Get(cacheKey); ok {
		return cached, true
	}

	tmpDir := filepath.Join(os.TempDir(), "owner-helper-scan")
	_ = os.MkdirAll(tmpDir, 0o755)
	tmpFile := filepath.Join(tmpDir, cacheKey)

	downloaded, err := s.client.DownloadMedia(media, &telegram.DownloadOptions{
		FileName: tmpFile,
	})
	if err != nil {
		log.Printf("guardian download failed (%s): %v", cacheKey, err)
		return store.MediaVerdict{Safe: true}, false
	}
	defer os.Remove(downloaded)

	info, err := os.Stat(downloaded)
	if err != nil || info.Size() == 0 || info.Size() > 8<<20 {
		log.Printf("guardian skip size/stat issue (%s): err=%v", cacheKey, err)
		return store.MediaVerdict{Safe: true}, false
	}
	imgBytes, err := os.ReadFile(downloaded)
	if err != nil {
		return store.MediaVerdict{Safe: true}, false
	}

	scanCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	res, err := s.scanner.ScanImage(scanCtx, imgBytes, mimeType)
	if err != nil {
		log.Printf("guardian scan failed (%s): %v", cacheKey, err)
		return store.MediaVerdict{Safe: true}, false
	}
	log.Printf("guardian scan %s (%s) -> safe=%v cat=%s conf=%.2f reason=%q", cacheKey, mimeType, res.Safe, res.Category, res.Confidence, res.Reason)

	verdict := store.MediaVerdict{
		Safe:       res.Safe,
		Category:   res.Category,
		Confidence: res.Confidence,
		Reason:     res.Reason,
	}
	s.mediaCache.Set(cacheKey, verdict)
	return verdict, true
}

func (s *Service) enforceGuardianViolation(rec store.ChatRecord, msg *telegram.NewMessage, verdict store.MediaVerdict) {
	chatID := rec.ID
	offenderID := msg.SenderID()
	offenderName := formatUserDisplay(msg.Sender)

	// Forward offending evidence (sticker/photo/video/GIF) BEFORE deleting!
	if rec.LogChannelID != 0 {
		_, _ = s.client.Forward(rec.LogChannelID, chatID, []int32{msg.ID})
	}
	if rec.OwnerID != 0 {
		_, _ = s.client.Forward(rec.OwnerID, chatID, []int32{msg.ID})
	}

	// Capture media identifiers so confirming the case blocks the ENTIRE batch/pack globally!
	var setID int64
	var setShort string
	var photoHash uint64
	var emojiIDs []int64
	if st := msg.Sticker(); st != nil {
		if id, sn, ok := extractStickerSet(st); ok {
			setID = id
			setShort = sn
		}
	}
	if photo := msg.Photo(); photo != nil {
		if h, ok := s.computePhotoDHash(photo); ok {
			photoHash = h
		}
	}
	if msg.Message != nil && len(msg.Message.Entities) > 0 {
		for _, ent := range msg.Message.Entities {
			if ce, ok := ent.(*telegram.MessageEntityCustomEmoji); ok && ce.DocumentID != 0 {
				emojiIDs = append(emojiIDs, ce.DocumentID)
			}
		}
	}

	// Delete the offending message/post immediately!
	_, _ = msg.Delete()

	// Group OWNER sent unsafe content: delete immediately (never ban/demote owner) + ask owner to confirm batch block.
	if offenderID != 0 && offenderID == rec.OwnerID {
		caseRec, _ := s.cases.Create(store.CaseRecord{
			ChatID:          chatID,
			ChatTitle:       rec.Title,
			OffenderID:      offenderID,
			OffenderName:    offenderName,
			OffenderRole:    "owner",
			ActionTaken:     "owner_deleted",
			Category:        verdict.Category,
			Confidence:      verdict.Confidence,
			Reason:          verdict.Reason,
			StickerSetID:    setID,
			StickerSetShort: setShort,
			PhotoHash:       photoHash,
			CustomEmojiIDs:  emojiIDs,
		})
		s.notifyOwnerCase(rec.OwnerID, caseRec, "")
		return
	}

	// Channel post: try identifying posting admin via MTProto admin log.
	if rec.IsChannel() && offenderID == 0 {
		if adminID := s.findRecentChannelPostAdmin(chatID, msg.ID); adminID != 0 && adminID != rec.OwnerID {
			offenderID = adminID
			offenderName = fmt.Sprintf("Admin %d", adminID)
		}
	}

	if offenderID == 0 || offenderID == rec.OwnerID || offenderID == s.botID {
		s.notifyOwnerRaw(rec.OwnerID, fmt.Sprintf(
			"⚠️ <b>Unsafe Content Deleted</b>\n\n• <b>Chat:</b> %s\n• <b>Category:</b> %s (%.0f%%)\n• <b>Reason:</b> %s\n\n<i>Sender could not be identified automatically.</i>",
			html.EscapeString(rec.Title), html.EscapeString(verdict.Category), verdict.Confidence*100, html.EscapeString(verdict.Reason),
		))
		return
	}

	isAdmin := s.isUserChatAdmin(chatID, rec.Type, offenderID)

	if isAdmin {
		prevRights := s.getSavedOrDefaultRights(rec, offenderID)
		prevRank := ""
		if adm, ok := rec.ManagedAdmins[offenderID]; ok {
			prevRank = adm.Rank
		}
		_, demErr := s.client.EditAdmin(chatID, offenderID, &telegram.AdminOptions{
			IsAdmin: false,
			Rights:  &telegram.ChatAdminRights{},
		})
		if rec.IsGroup() {
			_, _ = s.client.EditBanned(chatID, offenderID, &telegram.BannedOptions{
				Mute:   true,
				Rights: &telegram.ChatBannedRights{SendMessages: true},
			})
		}
		errNote := ""
		if demErr != nil {
			errNote = fmt.Sprintf(" (demote error: %v)", demErr)
		} else {
			s.removeManagedAdmin(chatID, offenderID)
		}

		caseRec, _ := s.cases.Create(store.CaseRecord{
			ChatID:          chatID,
			ChatTitle:       rec.Title,
			OffenderID:      offenderID,
			OffenderName:    offenderName,
			OffenderRole:    "admin",
			ActionTaken:     "demoted_muted",
			Category:        verdict.Category,
			Confidence:      verdict.Confidence,
			Reason:          verdict.Reason,
			StickerSetID:    setID,
			StickerSetShort: setShort,
			PhotoHash:       photoHash,
			CustomEmojiIDs:  emojiIDs,
			PreviousRights:  prevRights,
			PreviousRank:    prevRank,
		})
		s.notifyOwnerCase(rec.OwnerID, caseRec, errNote)
		return
	}

	// Normal member: instant ban (skip duplicate ban/DM if already banned or just demoted+muted in a burst!)
	if s.isUserBannedLive(chatID, offenderID) || s.isUserMutedLive(chatID, offenderID) {
		return
	}
	errNote := ""
	if _, banErr := s.client.EditBanned(chatID, offenderID, &telegram.BannedOptions{Ban: true}); banErr != nil {
		errNote = fmt.Sprintf(" (ban error: %v)", banErr)
	}
	caseRec, _ := s.cases.Create(store.CaseRecord{
		ChatID:          chatID,
		ChatTitle:       rec.Title,
		OffenderID:      offenderID,
		OffenderName:    offenderName,
		OffenderRole:    "member",
		ActionTaken:     "banned",
		Category:        verdict.Category,
		Confidence:      verdict.Confidence,
		Reason:          verdict.Reason,
		StickerSetID:    setID,
		StickerSetShort: setShort,
		PhotoHash:       photoHash,
		CustomEmojiIDs:  emojiIDs,
	})
	s.notifyOwnerCase(rec.OwnerID, caseRec, errNote)
}

func (s *Service) findRecentChannelPostAdmin(chatID int64, msgID int32) int64 {
	peer, err := s.client.ResolvePeer(chatID)
	if err != nil {
		return 0
	}
	chPeer, ok := peer.(*telegram.InputPeerChannel)
	if !ok {
		return 0
	}
	res, err := s.client.ChannelsGetAdminLog(&telegram.ChannelsGetAdminLogParams{
		Channel: &telegram.InputChannelObj{ChannelID: chPeer.ChannelID, AccessHash: chPeer.AccessHash},
		Limit:   15,
	})
	if err != nil || res == nil {
		return 0
	}
	for _, ev := range res.Events {
		if ev == nil || ev.UserID == 0 {
			continue
		}
		if act, ok := ev.Action.(*telegram.ChannelAdminLogEventActionDeleteMessage); ok {
			if m, ok := act.Message.(*telegram.MessageObj); ok && m.ID == msgID {
				return ev.UserID
			}
		}
	}
	return 0
}

func (s *Service) notifyOwnerCase(ownerID int64, c store.CaseRecord, extraNote string) {
	if ownerID == 0 {
		return
	}
	kb := telegram.NewKeyboard()
	var text string

	if c.OffenderRole == "owner" {
		text = fmt.Sprintf(
			"⚠️ <b>Owner Media Auto-Deleted</b>\n\n"+
				"• <b>Group/Channel:</b> %s (<code>%d</code>)\n"+
				"• <b>Sender:</b> %s (<code>%d</code> — Owner)\n"+
				"• <b>Category:</b> <code>%s</code>\n"+
				"• <b>Confidence:</b> %.0f%%\n"+
				"• <b>Reason:</b> %s\n"+
				"• <b>Action Taken:</b> Message deleted (owner not banned)\n\n"+
				"Confirm to block this entire sticker pack / photo / emoji batch globally?",
			html.EscapeString(c.ChatTitle), c.ChatID,
			html.EscapeString(c.OffenderName), c.OffenderID,
			html.EscapeString(c.Category),
			c.Confidence*100,
			html.EscapeString(c.Reason),
		)
		kb.AddRow(
			telegram.Button.Data("✅ Confirm & Block Batch", "case:ok:"+c.ID),
			telegram.Button.Data("❌ False Alarm", "case:dismiss:"+c.ID),
		)
	} else if c.OffenderRole == "admin" {
		if c.ActionTaken == "hard_banned" {
			text = fmt.Sprintf(
				"🚨 <b>Admin Permanently Banned</b>\n\n"+
					"• <b>Group/Channel:</b> %s (<code>%d</code>)\n"+
					"• <b>Admin:</b> %s (<code>%d</code>)\n"+
					"• <b>Category:</b> <code>%s</code>\n"+
					"• <b>Reason:</b> %s\n"+
					"• <b>Action Taken:</b> Demoted &amp; permanently banned%s\n\n"+
					"Was this action correct?",
				html.EscapeString(c.ChatTitle), c.ChatID,
				html.EscapeString(c.OffenderName), c.OffenderID,
				html.EscapeString(c.Category),
				html.EscapeString(c.Reason),
				html.EscapeString(extraNote),
			)
			kb.AddRow(
				telegram.Button.Data("✅ Right (Keep Ban)", "case:ok:"+c.ID),
				telegram.Button.Data("♻️ Unban & Re-Admin", "case:readmin:"+c.ID),
			)
		} else {
			text = fmt.Sprintf(
				"🚨 <b>Admin Enforcement Report</b>\n\n"+
					"• <b>Group/Channel:</b> %s (<code>%d</code>)\n"+
					"• <b>Admin:</b> %s (<code>%d</code>)\n"+
					"• <b>Category:</b> <code>%s</code>\n"+
					"• <b>Confidence:</b> %.0f%%\n"+
					"• <b>Reason:</b> %s\n"+
					"• <b>Action Taken:</b> %s%s\n\n"+
					"Please confirm how to proceed:",
				html.EscapeString(c.ChatTitle), c.ChatID,
				html.EscapeString(c.OffenderName), c.OffenderID,
				html.EscapeString(c.Category),
				c.Confidence*100,
				html.EscapeString(c.Reason),
				html.EscapeString(c.ActionTaken),
				html.EscapeString(extraNote),
			)
			kb.AddRow(
				telegram.Button.Data("✅ Re-Admin (False Alarm)", "case:readmin:"+c.ID),
				telegram.Button.Data("🔨 Permanent Ban", "case:permban:"+c.ID),
			)
			kb.AddRow(
				telegram.Button.Data("🤐 Keep Demoted", "case:ok:"+c.ID),
			)
		}
	} else {
		text = fmt.Sprintf(
			"🛡 <b>Member Ban Report</b>\n\n"+
				"• <b>Group/Channel:</b> %s (<code>%d</code>)\n"+
				"• <b>Member:</b> %s (<code>%d</code>)\n"+
				"• <b>Category:</b> <code>%s</code>\n"+
				"• <b>Confidence:</b> %.0f%%\n"+
				"• <b>Reason:</b> %s\n"+
				"• <b>Action Taken:</b> Message deleted &amp; member banned%s\n\n"+
				"Did the bot take the right action?",
			html.EscapeString(c.ChatTitle), c.ChatID,
			html.EscapeString(c.OffenderName), c.OffenderID,
			html.EscapeString(c.Category),
			c.Confidence*100,
			html.EscapeString(c.Reason),
			html.EscapeString(extraNote),
		)
		kb.AddRow(
			telegram.Button.Data("✅ Right (Keep Ban)", "case:ok:"+c.ID),
			telegram.Button.Data("❌ Wrong (Unban)", "case:unban:"+c.ID),
		)
	}

	markup := kb.Build()
	if _, err := s.client.SendMessage(ownerID, text, &telegram.SendOptions{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	}); err != nil {
		log.Printf("failed to send owner DM alert to %d: %v", ownerID, err)
	}
	// Send the SAME alert + confirmation buttons to the group's own Log Channel (NOT main LOGGER_CHAT_ID!).
	if rec, ok := s.store.Get(c.ChatID); ok && rec.LogChannelID != 0 {
		s.sendGroupLog(rec, "punish", text, markup)
	}
}

func (s *Service) notifyOwnerRaw(ownerID int64, htmlText string) {
	if ownerID == 0 {
		return
	}
	if _, err := s.client.SendMessage(ownerID, htmlText, &telegram.SendOptions{
		ParseMode:   "HTML",
		LinkPreview: false,
	}); err != nil {
		log.Printf("failed to send owner DM to %d: %v", ownerID, err)
	}
}

// ResolveCase executes an owner's decision button (ok / unban / readmin / permban).
func (s *Service) ResolveCase(userID int64, action, caseID string) (string, error) {
	c, ok := s.cases.Get(caseID)
	if !ok {
		return "", fmt.Errorf("Case not found.")
	}
	rec, exists := s.store.Get(c.ChatID)
	if !exists || rec.OwnerID != userID {
		return "", fmt.Errorf("Only the group/channel owner can decide this case.")
	}
	if c.Status != "pending" {
		return fmt.Sprintf("Case already resolved (%s).", c.Status), nil
	}

	switch action {
	case "dismiss":
		_ = s.cases.SetStatus(caseID, "reverted")
		return fmt.Sprintf("ℹ️ <b>Marked as False Alarm.</b>\nCase <code>%s</code> dismissed — nothing was blocked globally.", c.ID), nil

	case "ok":
		_ = s.cases.SetStatus(caseID, "confirmed")
		blockNote := s.blockCaseMediaBatch(c, userID)
		return fmt.Sprintf("✅ <b>Confirmed!</b>\nCase <code>%s</code> for %s kept as enforced.%s", c.ID, html.EscapeString(c.OffenderName), blockNote), nil

	case "unban":
		if _, err := s.client.EditBanned(c.ChatID, c.OffenderID, &telegram.BannedOptions{Unban: true}); err != nil {
			return "", fmt.Errorf("unban failed: %v", err)
		}
		_ = s.cases.SetStatus(caseID, "reverted")
		return fmt.Sprintf("♻️ <b>Member Unbanned!</b>\n%s has been unbanned from <b>%s</b>.", html.EscapeString(c.OffenderName), html.EscapeString(c.ChatTitle)), nil

	case "readmin":
		_, _ = s.client.EditBanned(c.ChatID, c.OffenderID, &telegram.BannedOptions{Unban: true, Unmute: true})
		rights := c.PreviousRights
		if !HasAnyRight(rights) {
			rights = rec.EffectiveDefaultRights()
		}
		if _, err := s.client.EditAdmin(c.ChatID, c.OffenderID, &telegram.AdminOptions{
			IsAdmin: true,
			Rights:  ToTelegramRights(rights, rec.Type),
			Rank:    c.PreviousRank,
		}); err != nil {
			return "", fmt.Errorf("re-admin failed: %v", err)
		}
		_, _ = s.store.Update(c.ChatID, func(cr *store.ChatRecord) {
			if cr.ManagedAdmins == nil {
				cr.ManagedAdmins = make(map[int64]store.AdminRecord)
			}
			cr.ManagedAdmins[c.OffenderID] = store.AdminRecord{
				UserID:        c.OffenderID,
				Name:          c.OffenderName,
				Rank:          c.PreviousRank,
				Rights:        rights,
				PromotedByBot: true,
				UpdatedAt:     time.Now().UTC(),
			}
		})
		_ = s.cases.SetStatus(caseID, "reverted")
		return fmt.Sprintf("✅ <b>Admin Restored!</b>\n%s has been unmuted and promoted back in <b>%s</b>.", html.EscapeString(c.OffenderName), html.EscapeString(c.ChatTitle)), nil

	case "permban":
		if _, err := s.client.EditBanned(c.ChatID, c.OffenderID, &telegram.BannedOptions{Ban: true}); err != nil {
			return "", fmt.Errorf("permanent ban failed: %v", err)
		}
		s.removeManagedAdmin(c.ChatID, c.OffenderID)
		_ = s.cases.SetStatus(caseID, "permanent_ban")
		blockNote := s.blockCaseMediaBatch(c, userID)
		return fmt.Sprintf("🔨 <b>Permanently Banned!</b>\n%s has been banned from <b>%s</b>.%s", html.EscapeString(c.OffenderName), html.EscapeString(c.ChatTitle), blockNote), nil

	default:
		return "", fmt.Errorf("Unknown action.")
	}
}

func (s *Service) blockCaseMediaBatch(c store.CaseRecord, confirmedBy int64) string {
	var notes []string
	if c.StickerSetID != 0 || c.StickerSetShort != "" {
		if added, err := s.nsfwPacks.Add(store.NSFWPackRecord{
			SetID:     c.StickerSetID,
			ShortName: c.StickerSetShort,
			AddedBy:   confirmedBy,
			AddedIn:   c.ChatID,
		}); err == nil && added {
			notes = append(notes, "Entire sticker pack blocked globally across all groups!")
		} else if err == nil {
			notes = append(notes, "Sticker pack was already blocked globally.")
		}
	}
	if c.PhotoHash != 0 {
		if added, err := s.hashes.Add(store.HashBlockRecord{
			Hash:    c.PhotoHash,
			Label:   c.Category,
			AddedBy: confirmedBy,
			AddedIn: c.ChatID,
		}); err == nil && added {
			notes = append(notes, "Photo hash blocked globally across all groups!")
		}
	}
	if len(c.CustomEmojiIDs) > 0 {
		count := 0
		for _, id := range c.CustomEmojiIDs {
			if added, _ := s.emojis.Add(id); added {
				count++
			}
		}
		if count > 0 {
			notes = append(notes, fmt.Sprintf("%d custom emoji(s) blocked globally!", count))
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return "\n\n🚫 <b>Auto-Block Applied:</b>\n• " + strings.Join(notes, "\n• ")
}

func stickerMime(doc *telegram.DocumentObj) string {
	if doc == nil {
		return ""
	}
	m := strings.ToLower(doc.MimeType)
	if strings.HasPrefix(m, "image/") || strings.HasPrefix(m, "video/") {
		return m
	}
	return ""
}

// Keep moderator package referenced cleanly for future multi-provider support.
var _ moderator.Scanner
