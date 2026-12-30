package bot

import (
	"fmt"
	"html"
	"log"
	"os"
	"strings"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/store"
)

// HandleJoinRequest processes UpdateBotChatInviteRequester for both:
// 1. Per-group Auto-Approve with verification (takes priority if enabled!)
// 2. Bot-owner Global Join-Request Auto-DM (fallback when Auto-Approve is OFF)
func (s *Service) HandleJoinRequest(upd *telegram.UpdateBotChatInviteRequester) {
	if upd == nil || upd.Peer == nil || upd.UserID == 0 {
		return
	}

	chatID := peerToCanonicalID(upd.Peer)
	if chatID == 0 {
		return
	}

	// Record pending join request so Auto-Approve Verify accepts pending requests too.
	s.joinReqs.Record(chatID, upd.UserID)

	rec, exists := s.store.Get(chatID)
	if !exists {
		rec, _ = s.RefreshChat(chatID, "", "", "", 0)
	}

	userName := fmt.Sprintf("User %d", upd.UserID)
	if u, err := s.client.GetUser(upd.UserID); err == nil && u != nil {
		userName = formatUserDisplay(u)
	}

	// Log to per-group log channel if enabled.
	if rec.LogChannelID != 0 {
		s.logGroupAction(rec, "join_req", "📨", "#JOIN_REQUEST", userName, upd.UserID, "", 0, nil, nil)
	}

	// Priority 1: Per-group Auto-Approve with Verify button.
	if rec.AutoApprove.Enabled && len(rec.AutoApprove.Buttons) > 0 {
		s.sendAutoApproveDM(rec, upd.UserID)
		return
	}

	// Priority 2: Bot-owner Global Join-Request Auto-DM.
	globalDM := s.autoDM.Get()
	if !globalDM.Enabled {
		return
	}
	s.sendGlobalJoinAutoDM(rec, upd.UserID, globalDM)
}

func (s *Service) sendAutoApproveDM(rec store.ChatRecord, userID int64) {
	groupLink := s.chatClickableTitle(rec)
	text := fmt.Sprintf(
		"👋 <b>Welcome to %s!</b>\n\n"+
			"Join the required channel(s)/group(s) below to <b>auto approve</b> you in %s.\n\n"+
			"<i>After joining (or sending join request), press <b>Verify</b> below.</i>",
		groupLink, groupLink,
	)

	kb := telegram.NewKeyboard()
	for _, btn := range rec.AutoApprove.Buttons {
		if btn.Title != "" && btn.URL != "" {
			kb.AddRow(telegram.Button.URL(btn.Title, btn.URL))
		}
	}
	kb.AddRow(telegram.Button.Data("✅ Verify", fmt.Sprintf("jv:%d", rec.ID)))

	if _, err := s.client.SendMessage(userID, text, &telegram.SendOptions{
		ParseMode:   "HTML",
		LinkPreview: false,
		ReplyMarkup: kb.Build(),
	}); err != nil {
		log.Printf("auto-approve DM failed (user=%d chat=%d): %v", userID, rec.ID, err)
	}
}

func (s *Service) sendGlobalJoinAutoDM(rec store.ChatRecord, userID int64, globalDM store.GlobalAutoDMConfig) {
	groupLink := s.chatClickableTitle(rec)
	about := s.fetchChatDescription(rec.ID)

	var caption strings.Builder
	fmt.Fprintf(&caption, "👋 <b>Welcome to %s</b>\n", groupLink)
	if about != "" {
		fmt.Fprintf(&caption, "\n%s", html.EscapeString(about))
	}

	markup := s.buildGlobalPromoKeyboard(globalDM)

	if globalDM.BannerPath != "" {
		if _, err := os.Stat(globalDM.BannerPath); err == nil {
			if _, err := s.client.SendMedia(userID, globalDM.BannerPath, &telegram.MediaOptions{
				Caption:     caption.String(),
				ParseMode:   "HTML",
				ReplyMarkup: markup,
			}); err == nil {
				return
			} else {
				log.Printf("global auto-DM banner send failed, falling back to text: %v", err)
			}
		}
	}

	if _, err := s.client.SendMessage(userID, caption.String(), &telegram.SendOptions{
		ParseMode:   "HTML",
		LinkPreview: false,
		ReplyMarkup: markup,
	}); err != nil {
		log.Printf("global auto-DM send failed (user=%d chat=%d): %v", userID, rec.ID, err)
	}
}

func (s *Service) buildGlobalPromoKeyboard(globalDM store.GlobalAutoDMConfig) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	for _, btn := range globalDM.Buttons {
		if btn.Title != "" && btn.URL != "" {
			kb.AddRow(telegram.Button.URL(btn.Title, btn.URL))
		}
	}
	if s.botUsername != "" {
		kb.AddRow(telegram.Button.URL("➕ Add me to your Group", fmt.Sprintf("https://t.me/%s?startgroup=true", s.botUsername)))
	}
	return kb.Build()
}

// VerifyAndApproveJoinRequest verifies required channels/groups (joined OR requested)
// and approves the user into chatID automatically.
func (s *Service) VerifyAndApproveJoinRequest(chatID, userID int64) (approved bool, message string, markup telegram.ReplyMarkup) {
	rec, ok := s.store.Get(chatID)
	if !ok {
		return false, "Group configuration not found.", nil
	}

	// Verify every required force-join target (if target chat ID is known).
	for _, btn := range rec.AutoApprove.Buttons {
		if btn.TargetChatID == 0 {
			continue
		}
		if s.hasJoinedOrRequested(btn.TargetChatID, userID) {
			continue
		}
		return false, fmt.Sprintf("Please join (or send a join request to) \"%s\" first, then tap Verify.", btn.Title), nil
	}

	// Resolve peers and approve join request via MTProto.
	peer, err := s.client.ResolvePeer(chatID)
	if err != nil {
		return false, fmt.Sprintf("Failed to resolve group: %v", err), nil
	}
	userPeer, err := s.client.ResolvePeer(userID)
	if err != nil {
		return false, fmt.Sprintf("Failed to resolve user: %v", err), nil
	}
	inputUser, ok := userPeer.(*telegram.InputPeerUser)
	if !ok {
		return false, "Invalid user account.", nil
	}

	if _, err := s.client.MessagesHideChatJoinRequest(true, peer, &telegram.InputUserObj{
		UserID:     inputUser.UserID,
		AccessHash: inputUser.AccessHash,
	}); err != nil {
		errUpper := strings.ToUpper(err.Error())
		if !strings.Contains(errUpper, "HIDE_REQUESTER_MISSING") {
			return false, fmt.Sprintf("Could not approve request: %v", err), nil
		}
	}

	s.joinReqs.Clear(chatID, userID)

	// Log auto-approval to the group's log channel.
	userName := fmt.Sprintf("User %d", userID)
	if u, uErr := s.client.GetUser(userID); uErr == nil && u != nil {
		userName = formatUserDisplay(u)
	}
	s.logGroupAction(rec, "joins", "✅", "#AUTO_APPROVED", "Owner Helper", s.botID, userName, userID, nil, nil)

	globalDM := s.autoDM.Get()
	return true, fmt.Sprintf("✅ <b>Approved!</b>\nYou have been approved to join %s.", s.chatClickableTitle(rec)), s.buildGlobalPromoKeyboard(globalDM)
}

func (s *Service) hasJoinedOrRequested(targetChatID, userID int64) bool {
	if s.joinReqs.HasPending(targetChatID, userID) {
		return true
	}
	if isChannelStyleID(targetChatID) {
		p, err := s.client.GetChatMember(targetChatID, userID)
		if err == nil && p != nil {
			switch p.Status {
			case telegram.Member, telegram.Admin, telegram.Creator, telegram.Restricted:
				return true
			}
		}
		return false
	}
	rawID := -targetChatID
	if rawID > 0 {
		full, err := s.client.MessagesGetFullChat(rawID)
		if err == nil && full != nil {
			if cf, ok := full.FullChat.(*telegram.ChatFullObj); ok {
				if parts, ok := cf.Participants.(*telegram.ChatParticipantsObj); ok {
					for _, pt := range parts.Participants {
						switch v := pt.(type) {
						case *telegram.ChatParticipantObj:
							if v.UserID == userID {
								return true
							}
						case *telegram.ChatParticipantAdmin:
							if v.UserID == userID {
								return true
							}
						case *telegram.ChatParticipantCreator:
							if v.UserID == userID {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}

func (s *Service) fetchChatDescription(chatID int64) string {
	if isChannelStyleID(chatID) {
		peer, err := s.client.ResolvePeer(chatID)
		if err != nil {
			return ""
		}
		chPeer, ok := peer.(*telegram.InputPeerChannel)
		if !ok {
			return ""
		}
		full, err := s.client.ChannelsGetFullChannel(&telegram.InputChannelObj{
			ChannelID:  chPeer.ChannelID,
			AccessHash: chPeer.AccessHash,
		})
		if err != nil || full == nil {
			return ""
		}
		if cf, ok := full.FullChat.(*telegram.ChannelFull); ok {
			return strings.TrimSpace(cf.About)
		}
		return ""
	}
	rawID := -chatID
	if rawID <= 0 {
		return ""
	}
	full, err := s.client.MessagesGetFullChat(rawID)
	if err != nil || full == nil {
		return ""
	}
	if cf, ok := full.FullChat.(*telegram.ChatFullObj); ok {
		return strings.TrimSpace(cf.About)
	}
	return ""
}

func (s *Service) chatClickableTitle(rec store.ChatRecord) string {
	title := html.EscapeString(firstNonEmpty(rec.Title, "this group"))
	if rec.Username != "" {
		return fmt.Sprintf(`<a href="https://t.me/%s">%s</a>`, html.EscapeString(rec.Username), title)
	}
	return fmt.Sprintf("<b>%s</b>", title)
}

func peerToCanonicalID(peer telegram.Peer) int64 {
	switch p := peer.(type) {
	case *telegram.PeerChannel:
		return canonicalChannelID(p.ChannelID)
	case *telegram.PeerChat:
		return -p.ChatID
	default:
		return 0
	}
}
