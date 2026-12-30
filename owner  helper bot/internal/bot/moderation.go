package bot

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/store"
)

// resolveTargetUser extracts the target user ID + display name from either a replied message,
// a @username, or a numeric user ID argument.
func (s *Service) resolveTargetUser(msg *telegram.NewMessage, arg string) (userID int64, name string, username string, err error) {
	if arg == "" && msg != nil && msg.IsReply() {
		rep, repErr := msg.GetReplyMessage()
		if repErr == nil && rep != nil && rep.SenderID() != 0 {
			u := rep.Sender
			uname := ""
			if u != nil {
				uname = u.Username
			}
			return rep.SenderID(), formatUserDisplay(u), uname, nil
		}
	}
	if arg == "" {
		return 0, "", "", fmt.Errorf("reply to a user or provide @username / user_id")
	}
	return s.resolveUserIdentifier(arg)
}

// resolveUserIdentifier resolves a @username or numeric user ID into user info.
func (s *Service) resolveUserIdentifier(raw string) (userID int64, name string, username string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, "", "", fmt.Errorf("empty username or user ID")
	}
	if id, parseErr := strconv.ParseInt(raw, 10, 64); parseErr == nil && id > 0 {
		if u, uErr := s.client.GetUser(id); uErr == nil && u != nil {
			return u.ID, formatUserDisplay(u), u.Username, nil
		}
		return id, fmt.Sprintf("User %d", id), "", nil
	}

	uname := strings.TrimPrefix(raw, "@")
	peer, rErr := s.client.ResolveUsername(uname)
	if rErr != nil {
		return 0, "", "", fmt.Errorf("could not resolve @%s: %v", uname, rErr)
	}
	switch v := peer.(type) {
	case *telegram.UserObj:
		return v.ID, formatUserDisplay(v), v.Username, nil
	default:
		return 0, "", "", fmt.Errorf("@%s is not a user account", uname)
	}
}

// PromoteAdmin promotes a user using the chat's default admin rights and records them locally.
func (s *Service) PromoteAdmin(chatID, userID int64, name, username, rank string) (store.AdminRecord, error) {
	rec, ok := s.store.Get(chatID)
	if !ok {
		return store.AdminRecord{}, fmt.Errorf("chat not found in store; run /reload first")
	}
	rights := rec.EffectiveDefaultRights()
	if _, err := s.client.EditAdmin(chatID, userID, &telegram.AdminOptions{
		IsAdmin: true,
		Rights:  ToTelegramRights(rights, rec.Type),
		Rank:    rank,
	}); err != nil {
		return store.AdminRecord{}, err
	}

	adm := store.AdminRecord{
		UserID:        userID,
		Name:          firstNonEmpty(name, fmt.Sprintf("User %d", userID)),
		Username:      username,
		Rank:          rank,
		Rights:        rights,
		PromotedByBot: true,
		UpdatedAt:     time.Now().UTC(),
	}
	_, _ = s.store.Update(chatID, func(cr *store.ChatRecord) {
		if cr.ManagedAdmins == nil {
			cr.ManagedAdmins = make(map[int64]store.AdminRecord)
		}
		cr.ManagedAdmins[userID] = adm
	})
	return adm, nil
}

// DemoteAdmin demotes an admin and removes them from the local managed-admins map.
func (s *Service) DemoteAdmin(chatID, userID int64) error {
	if _, err := s.client.EditAdmin(chatID, userID, &telegram.AdminOptions{
		IsAdmin: false,
		Rights:  &telegram.ChatAdminRights{},
	}); err != nil {
		return err
	}
	s.removeManagedAdmin(chatID, userID)
	return nil
}

// ToggleAdminSinglePerm flips one permission bit for an admin live and saves it locally.
func (s *Service) ToggleAdminSinglePerm(chatID, adminID int64, permKey string) (store.AdminRecord, bool, error) {
	rec, ok := s.store.Get(chatID)
	if !ok {
		return store.AdminRecord{}, false, fmt.Errorf("chat not found")
	}
	adm, exists := rec.ManagedAdmins[adminID]
	if !exists {
		adm = store.AdminRecord{
			UserID: adminID,
			Rights: rec.EffectiveDefaultRights(),
		}
		if u, err := s.client.GetUser(adminID); err == nil && u != nil {
			adm.Name = formatUserDisplay(u)
			adm.Username = u.Username
		}
	}
	newRights, valid := TogglePerm(adm.Rights, permKey)
	if !valid {
		return adm, false, fmt.Errorf("unknown permission key")
	}
	if _, err := s.client.EditAdmin(chatID, adminID, &telegram.AdminOptions{
		IsAdmin: true,
		Rights:  ToTelegramRights(newRights, rec.Type),
		Rank:    adm.Rank,
	}); err != nil {
		return adm, false, err
	}
	adm.Rights = newRights
	adm.PromotedByBot = true
	adm.UpdatedAt = time.Now().UTC()
	_, _ = s.store.Update(chatID, func(cr *store.ChatRecord) {
		if cr.ManagedAdmins == nil {
			cr.ManagedAdmins = make(map[int64]store.AdminRecord)
		}
		cr.ManagedAdmins[adminID] = adm
	})
	return adm, GetPerm(newRights, permKey), nil
}

func (h *Handler) handleModerationCommand(msg *telegram.NewMessage) bool {
	text := strings.TrimSpace(msg.Text())
	chatID := msg.ChannelID()
	chatType, title, username, members := extractMessageChatMeta(msg)
	senderID := msg.SenderID()

	// Ensure chat is tracked for moderation commands.
	rec, exists := h.service.store.Get(chatID)
	if !exists {
		rec, _ = h.service.RefreshChat(chatID, chatType, title, username, members)
	}

	args := strings.Fields(text)
	if len(args) == 0 {
		return false
	}

	switch {
	case isCommand(text, "promote", h.botUsername), isCommand(text, "admin", h.botUsername):
		if chatType == "channel" {
			return true
		}
		if senderID != rec.OwnerID {
			h.send(chatID, "⚠️ Sirf is group ka <b>Owner</b> hi /promote ya /admin use kar sakta hai.", nil)
			return true
		}
		targetArg, rank := splitTargetAndRest(msg, args[1:])
		uid, name, uname, err := h.service.resolveTargetUser(msg, targetArg)
		if err != nil {
			h.send(chatID, "⚠️ Usage: reply karke <code>/promote [title]</code> ya <code>/promote @username [title]</code>", nil)
			return true
		}
		if uid == h.service.botID || uid == rec.OwnerID {
			h.send(chatID, "⚠️ Is user ko promote nahi kiya ja sakta.", nil)
			return true
		}
		if _, err := h.service.PromoteAdmin(chatID, uid, name, uname, rank); err != nil {
			h.send(chatID, fmt.Sprintf("❌ Promote failed: <code>%s</code>\n<i>Ensure karein ki bot ko <b>Add Admins</b> right mila hai.</i>", html.EscapeString(err.Error())), nil)
			return true
		}
		if updatedRec, ok := h.service.store.Get(chatID); ok {
			h.service.logGroupAction(updatedRec, "roles", "➕", "#ROLE_ADDED #ADMIN 👮", formatUserDisplay(msg.Sender), senderID, name, uid, formatRightsBulletList(updatedRec.EffectiveDefaultRights(), updatedRec.Type), nil)
		}
		h.send(chatID, fmt.Sprintf("✅ <b>%s</b> ko admin promote kar diya gaya hai!\n<i>Single powers DM → Manage group Settings → Admins se change karein.</i>", html.EscapeString(name)), nil)
		return true

	case isCommand(text, "demote", h.botUsername):
		if chatType == "channel" {
			return true
		}
		if senderID != rec.OwnerID {
			h.send(chatID, "⚠️ Sirf is group ka <b>Owner</b> hi /demote use kar sakta hai.", nil)
			return true
		}
		targetArg, _ := splitTargetAndRest(msg, args[1:])
		uid, name, _, err := h.service.resolveTargetUser(msg, targetArg)
		if err != nil {
			h.send(chatID, "⚠️ Usage: reply karke <code>/demote</code> ya <code>/demote @username</code>", nil)
			return true
		}
		if uid == rec.OwnerID || uid == h.service.botID {
			h.send(chatID, "⚠️ Owner ya bot ko demote nahi kiya ja sakta.", nil)
			return true
		}
		if err := h.service.DemoteAdmin(chatID, uid); err != nil {
			h.send(chatID, fmt.Sprintf("❌ Demote failed: <code>%s</code>", html.EscapeString(err.Error())), nil)
			return true
		}
		h.service.logGroupAction(rec, "roles", "➖", "#ROLE_REMOVED #DEMOTE", formatUserDisplay(msg.Sender), senderID, name, uid, nil, nil)
		h.send(chatID, fmt.Sprintf("🔻 <b>%s</b> ko admin se demote kar diya gaya.", html.EscapeString(name)), nil)
		return true

	case isCommand(text, "ban", h.botUsername), isCommand(text, "dban", h.botUsername):
		if !h.requireOwnerOrAdmin(chatID, rec, senderID) {
			return true
		}
		delReply := isCommand(text, "dban", h.botUsername)
		targetArg, reason := splitTargetAndRest(msg, args[1:])
		uid, name, _, err := h.service.resolveTargetUser(msg, targetArg)
		if err != nil {
			h.send(chatID, "⚠️ Usage: reply karke <code>/ban [reason]</code> ya <code>/ban @username [reason]</code>", nil)
			return true
		}
		if uid == rec.OwnerID || uid == h.service.botID || h.service.isUserChatAdmin(chatID, rec.Type, uid) {
			h.send(chatID, "❌ Owner, bot, ya admin ko ban nahi kiya ja sakta.", nil)
			return true
		}
		if h.service.isUserBannedLive(chatID, uid) {
			h.send(chatID, fmt.Sprintf("ℹ️ <b>%s</b> pehle se banned hai.", html.EscapeString(name)), nil)
			return true
		}
		if delReply && msg.IsReply() {
			if rep, rErr := msg.GetReplyMessage(); rErr == nil && rep != nil {
				_, _ = rep.Delete()
			}
		}
		if _, err := h.client.EditBanned(chatID, uid, &telegram.BannedOptions{Ban: true}); err != nil {
			h.send(chatID, fmt.Sprintf("❌ Ban failed: <code>%s</code>", html.EscapeString(err.Error())), nil)
			return true
		}
		var extra []string
		out := fmt.Sprintf("🔨 <b>Banned</b> %s (<code>%d</code>)", html.EscapeString(name), uid)
		if reason != "" {
			out += "\n<b>Reason:</b> " + html.EscapeString(reason)
			extra = append(extra, "• <b>Reason:</b> "+html.EscapeString(reason))
		}
		h.service.logGroupAction(rec, "banmute", "🚫", "#BAN", formatUserDisplay(msg.Sender), senderID, name, uid, extra, nil)
		h.send(chatID, out, nil)
		return true

	case isCommand(text, "unban", h.botUsername):
		if !h.requireOwnerOrAdmin(chatID, rec, senderID) {
			return true
		}
		targetArg, _ := splitTargetAndRest(msg, args[1:])
		uid, name, _, err := h.service.resolveTargetUser(msg, targetArg)
		if err != nil {
			h.send(chatID, "⚠️ Usage: reply karke <code>/unban</code> ya <code>/unban @username</code>", nil)
			return true
		}
		if !h.service.isUserBannedLive(chatID, uid) {
			h.send(chatID, fmt.Sprintf("ℹ️ <b>%s</b> banned nahi hai.", html.EscapeString(name)), nil)
			return true
		}
		if _, err := h.client.EditBanned(chatID, uid, &telegram.BannedOptions{Unban: true}); err != nil {
			h.send(chatID, fmt.Sprintf("❌ Unban failed: <code>%s</code>", html.EscapeString(err.Error())), nil)
			return true
		}
		h.service.logGroupAction(rec, "banmute", "♻️", "#UNBAN", formatUserDisplay(msg.Sender), senderID, name, uid, nil, nil)
		h.send(chatID, fmt.Sprintf("♻️ <b>Unbanned</b> %s (<code>%d</code>)", html.EscapeString(name), uid), nil)
		return true

	case isCommand(text, "mute", h.botUsername), isCommand(text, "dmute", h.botUsername):
		if chatType == "channel" || !h.requireOwnerOrAdmin(chatID, rec, senderID) {
			return true
		}
		delReply := isCommand(text, "dmute", h.botUsername)
		targetArg, rest := splitTargetAndRest(msg, args[1:])
		uid, name, _, err := h.service.resolveTargetUser(msg, targetArg)
		if err != nil {
			h.send(chatID, "⚠️ Usage: reply karke <code>/mute [10m/2h/3d]</code> ya <code>/mute @username [10m/2h/3d]</code>", nil)
			return true
		}
		if uid == rec.OwnerID || uid == h.service.botID || h.service.isUserChatAdmin(chatID, rec.Type, uid) {
			h.send(chatID, "❌ Owner, bot, ya admin ko mute nahi kiya ja sakta.", nil)
			return true
		}
		if h.service.isUserMutedLive(chatID, uid) {
			h.send(chatID, fmt.Sprintf("ℹ️ <b>%s</b> pehle se muted hai.", html.EscapeString(name)), nil)
			return true
		}
		if delReply && msg.IsReply() {
			if rep, rErr := msg.GetReplyMessage(); rErr == nil && rep != nil {
				_, _ = rep.Delete()
			}
		}
		rights := &telegram.ChatBannedRights{SendMessages: true}
		durLabel := "permanently"
		if rest != "" {
			tok := strings.Fields(rest)[0]
			if d, ok := parseSimpleDuration(tok); ok {
				rights.UntilDate = int32(time.Now().Add(d).Unix())
				durLabel = "for " + tok
			}
		}
		if _, err := h.client.EditBanned(chatID, uid, &telegram.BannedOptions{Mute: true, Rights: rights}); err != nil {
			h.send(chatID, fmt.Sprintf("❌ Mute failed: <code>%s</code>", html.EscapeString(err.Error())), nil)
			return true
		}
		h.service.logGroupAction(rec, "banmute", "🔇", "#MUTE", formatUserDisplay(msg.Sender), senderID, name, uid, []string{"• <b>Duration:</b> " + html.EscapeString(durLabel)}, nil)
		h.send(chatID, fmt.Sprintf("🔇 <b>Muted</b> %s (<code>%d</code>) %s", html.EscapeString(name), uid, html.EscapeString(durLabel)), nil)
		return true

	case isCommand(text, "unmute", h.botUsername):
		if chatType == "channel" || !h.requireOwnerOrAdmin(chatID, rec, senderID) {
			return true
		}
		targetArg, _ := splitTargetAndRest(msg, args[1:])
		uid, name, _, err := h.service.resolveTargetUser(msg, targetArg)
		if err != nil {
			h.send(chatID, "⚠️ Usage: reply karke <code>/unmute</code> ya <code>/unmute @username</code>", nil)
			return true
		}
		if !h.service.isUserMutedLive(chatID, uid) {
			h.send(chatID, fmt.Sprintf("ℹ️ <b>%s</b> muted nahi hai.", html.EscapeString(name)), nil)
			return true
		}
		if _, err := h.client.EditBanned(chatID, uid, &telegram.BannedOptions{Unmute: true}); err != nil {
			h.send(chatID, fmt.Sprintf("❌ Unmute failed: <code>%s</code>", html.EscapeString(err.Error())), nil)
			return true
		}
		h.service.logGroupAction(rec, "banmute", "🔊", "#UNMUTE", formatUserDisplay(msg.Sender), senderID, name, uid, nil, nil)
		h.send(chatID, fmt.Sprintf("🔊 <b>Unmuted</b> %s (<code>%d</code>)", html.EscapeString(name), uid), nil)
		return true

	case isCommand(text, "nsfw", h.botUsername):
		if !h.requireOwnerOrAdmin(chatID, rec, senderID) {
			return true
		}
		if !msg.IsReply() {
			h.send(chatID, "⚠️ Kisi sticker, photo, ya custom-emoji message par reply karke <code>/nsfw</code> bhejein.", nil)
			return true
		}
		rep, err := msg.GetReplyMessage()
		if err != nil || rep == nil {
			h.send(chatID, "⚠️ Replied message nahi mila.", nil)
			return true
		}
		// 1. Sticker pack global block.
		if st := rep.Sticker(); st != nil {
			setID, shortName, ok := extractStickerSet(st)
			if !ok {
				h.send(chatID, "⚠️ Is sticker ka sticker pack ID nahi mila.", nil)
				return true
			}
			added, addErr := h.service.nsfwPacks.Add(store.NSFWPackRecord{
				SetID:     setID,
				ShortName: shortName,
				AddedBy:   senderID,
				AddedIn:   chatID,
			})
			if addErr != nil {
				h.send(chatID, "❌ Sticker pack save nahi ho saka.", nil)
				return true
			}
			_, _ = rep.Delete()
			if added {
				h.send(chatID, fmt.Sprintf("🚫 <b>NSFW Sticker Pack Blocked Globally!</b>\nIs pack (<code>%d</code>) ke saare stickers ab <b>sabhi groups</b> me auto-delete honge (no ban/mute).", setID), nil)
			} else {
				h.send(chatID, "ℹ️ Yeh sticker pack pehle se globally blocked hai. Sticker delete kar diya gaya.", nil)
			}
			return true
		}
		// 2. Photo perceptual dHash global block (blocks resized/recompressed copies too!).
		if photo := rep.Photo(); photo != nil {
			hash, ok := h.service.computePhotoDHash(photo)
			if !ok {
				h.send(chatID, "⚠️ Photo hash calculate nahi ho saka.", nil)
				return true
			}
			added, _ := h.service.hashes.Add(store.HashBlockRecord{
				Hash:    hash,
				AddedBy: senderID,
				AddedIn: chatID,
			})
			_, _ = rep.Delete()
			if added {
				h.send(chatID, fmt.Sprintf("🚫 <b>Photo Blocked Globally (dHash)!</b>\nHash: <code>%x</code>\nYeh photo (ya iski resized/compressed copy) ab <b>sabhi groups</b> me auto-delete hogi (no ban/mute).", hash), nil)
			} else {
				h.send(chatID, "ℹ️ Yeh photo hash pehle se blocked hai. Delete kar diya gaya.", nil)
			}
			return true
		}
		// 3. Custom premium emoji document ID global block.
		if rep.Message != nil && len(rep.Message.Entities) > 0 {
			var blockedCount int
			for _, ent := range rep.Message.Entities {
				if ce, ok := ent.(*telegram.MessageEntityCustomEmoji); ok && ce.DocumentID != 0 {
					if added, _ := h.service.emojis.Add(ce.DocumentID); added {
						blockedCount++
					}
				}
			}
			if blockedCount > 0 {
				_, _ = rep.Delete()
				h.send(chatID, fmt.Sprintf("🚫 <b>%d Custom Emoji(s) Blocked Globally!</b>\nAb sabhi groups me auto-delete honge (no ban/mute).", blockedCount), nil)
				return true
			}
		}
		h.send(chatID, "⚠️ Sirf sticker, photo, ya custom-emoji message par reply karke <code>/nsfw</code> use karein.", nil)
		return true

	case isCommand(text, "unnsfw", h.botUsername):
		if !h.requireOwnerOrAdmin(chatID, rec, senderID) {
			return true
		}
		if !msg.IsReply() {
			h.send(chatID, "⚠️ Kisi sticker, photo, ya custom-emoji message par reply karke <code>/unnsfw</code> bhejein.", nil)
			return true
		}
		rep, err := msg.GetReplyMessage()
		if err != nil || rep == nil {
			return true
		}
		if st := rep.Sticker(); st != nil {
			setID, shortName, ok := extractStickerSet(st)
			if !ok {
				h.send(chatID, "⚠️ Sticker pack ID nahi mila.", nil)
				return true
			}
			removed, _ := h.service.nsfwPacks.Remove(setID, shortName)
			if removed {
				h.send(chatID, "✅ Sticker pack global NSFW blocklist se hata diya gaya.", nil)
			} else {
				h.send(chatID, "ℹ️ Yeh sticker pack blocklist me nahi tha.", nil)
			}
			return true
		}
		if photo := rep.Photo(); photo != nil {
			hash, ok := h.service.computePhotoDHash(photo)
			if !ok {
				h.send(chatID, "⚠️ Photo hash nahi nikal saka.", nil)
				return true
			}
			removed, _ := h.service.hashes.Remove(hash, 6)
			if removed {
				h.send(chatID, "✅ Photo hash blocklist se hata diya gaya.", nil)
			} else {
				h.send(chatID, "ℹ️ Yeh photo blocklist me nahi thi.", nil)
			}
			return true
		}
		if rep.Message != nil && len(rep.Message.Entities) > 0 {
			var removedCount int
			for _, ent := range rep.Message.Entities {
				if ce, ok := ent.(*telegram.MessageEntityCustomEmoji); ok && ce.DocumentID != 0 {
					if r, _ := h.service.emojis.Remove(ce.DocumentID); r {
						removedCount++
					}
				}
			}
			if removedCount > 0 {
				h.send(chatID, fmt.Sprintf("✅ %d custom emoji(s) unblock kar diye gaye.", removedCount), nil)
				return true
			}
		}
		h.send(chatID, "ℹ️ Is message me koi blocked sticker/photo/custom-emoji nahi mila.", nil)
		return true
	}

	return false
}

func (h *Handler) requireOwnerOrAdmin(chatID int64, rec store.ChatRecord, senderID int64) bool {
	if senderID == 0 {
		return false
	}
	if senderID == rec.OwnerID || h.service.isUserChatAdmin(chatID, rec.Type, senderID) {
		return true
	}
	h.send(chatID, "⚠️ Access denied: sirf group admins ya owner hi yeh command use kar sakte hain.", nil)
	return false
}

func splitTargetAndRest(msg *telegram.NewMessage, args []string) (target string, rest string) {
	if msg != nil && msg.IsReply() {
		if len(args) == 0 {
			return "", ""
		}
		// If replying and arg starts with @ or is numeric user ID, treat as explicit target; else it's reason/duration/rank.
		first := args[0]
		if strings.HasPrefix(first, "@") {
			return first, strings.TrimSpace(strings.Join(args[1:], " "))
		}
		if _, err := strconv.ParseInt(first, 10, 64); err == nil {
			return first, strings.TrimSpace(strings.Join(args[1:], " "))
		}
		return "", strings.TrimSpace(strings.Join(args, " "))
	}
	if len(args) == 0 {
		return "", ""
	}
	return args[0], strings.TrimSpace(strings.Join(args[1:], " "))
}

func parseSimpleDuration(s string) (time.Duration, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) < 2 {
		return 0, false
	}
	unit := s[len(s)-1]
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n <= 0 {
		return 0, false
	}
	switch unit {
	case 'm':
		return time.Duration(n) * time.Minute, true
	case 'h':
		return time.Duration(n) * time.Hour, true
	case 'd':
		return time.Duration(n) * 24 * time.Hour, true
	case 'w':
		return time.Duration(n) * 7 * 24 * time.Hour, true
	default:
		return 0, false
	}
}
