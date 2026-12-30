package bot

import (
	"context"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/logger"
	"owner-helper/internal/moderator"
	"owner-helper/internal/store"
)

const (
	verifyCacheTTL    = 30 * time.Second
	maxConcurrentSync = 5
)

// Filter modes for the Manage group Settings list.
const (
	FilterAll     = "all"
	FilterGroup   = "group"
	FilterChannel = "channel"
)

// ServiceDeps groups all stores and optional integrations used by Service.
type ServiceDeps struct {
	Store      *store.Store
	NSFW       *store.NSFWPackStore
	Hashes     *store.HashBlockStore
	Emojis     *store.EmojiBlockStore
	Cases       *store.CaseStore
	MediaCache  *store.MediaCacheStore
	Defaults    *store.GlobalDefaultsStore
	AutoDM      *store.GlobalAutoDMStore
	JoinReqs    *store.JoinRequestStore
	Logger      *logger.EventLogger
	Scanner     moderator.Scanner
	Location    *time.Location
	BotID       int64
	BotOwnerID  int64
	BotUsername string
	AutoLeave   bool
}

// Service handles MTProto chat tracking, permission checks, logger alerts,
// moderation actions, anti-nuke monitoring, and live owner/admin verification.
type Service struct {
	client      *telegram.Client
	store       *store.Store
	nsfwPacks   *store.NSFWPackStore
	hashes      *store.HashBlockStore
	emojis      *store.EmojiBlockStore
	cases       *store.CaseStore
	mediaCache  *store.MediaCacheStore
	defaults    *store.GlobalDefaultsStore
	autoDM      *store.GlobalAutoDMStore
	joinReqs    *store.JoinRequestStore
	logger      *logger.EventLogger
	scanner     moderator.Scanner
	location    *time.Location
	botID       int64
	botOwnerID  int64
	botUsername string
	autoLeave   bool
	antiNuke    *AntiNukeTracker
	scanTracker *guardianScanTracker
}

// NewService creates a new Service.
func NewService(client *telegram.Client, deps ServiceDeps) *Service {
	loc := deps.Location
	if loc == nil {
		loc = time.UTC
	}
	return &Service{
		client:      client,
		store:       deps.Store,
		nsfwPacks:   deps.NSFW,
		hashes:      deps.Hashes,
		emojis:      deps.Emojis,
		cases:       deps.Cases,
		mediaCache:  deps.MediaCache,
		defaults:    deps.Defaults,
		autoDM:      deps.AutoDM,
		joinReqs:    deps.JoinReqs,
		logger:      deps.Logger,
		scanner:     deps.Scanner,
		location:    loc,
		botID:       deps.BotID,
		botOwnerID:  deps.BotOwnerID,
		botUsername: deps.BotUsername,
		autoLeave:   deps.AutoLeave,
		antiNuke:    NewAntiNukeTracker(),
		scanTracker: newGuardianScanTracker(),
	}
}

// HandleParticipant processes MTProto participant updates for supergroups and channels.
func (s *Service) HandleParticipant(pu *telegram.ParticipantUpdate) {
	if pu == nil || pu.Channel == nil {
		return
	}

	// Track other users (3rd-party admin promotions, suspicious admin bans/kicks).
	if pu.UserID() != s.botID {
		chatID := canonicalChannelID(pu.Channel.ID)
		if pu.IsPromoted() && pu.UserID() != 0 {
			if admPart, ok := pu.New.(*telegram.ChannelParticipantAdmin); ok {
				_, _ = s.store.Update(chatID, func(cr *store.ChatRecord) {
					if cr.ManagedAdmins == nil {
						cr.ManagedAdmins = make(map[int64]store.AdminRecord)
					}
					a := cr.ManagedAdmins[pu.UserID()]
					a.UserID = pu.UserID()
					a.Name = formatUserDisplay(pu.User)
					if pu.User != nil {
						a.Username = pu.User.Username
					}
					a.Rank = admPart.Rank
					a.Rights = FromTelegramRights(admPart.AdminRights)
					if pu.ActorID() == s.botID {
						a.PromotedByBot = true
					}
					if pu.ActorID() != 0 && pu.ActorID() != s.botID {
						a.PromotedBy = pu.ActorID()
					}
					a.UpdatedAt = time.Now().UTC()
					cr.ManagedAdmins[pu.UserID()] = a
				})
			}
		}
		if pu.IsDemoted() && pu.UserID() != 0 {
			s.removeManagedAdmin(chatID, pu.UserID())
		}
		if pu.IsBanned() || pu.IsKicked() {
			s.handleAdminBanAction(pu)
		}
		return
	}

	chatID := canonicalChannelID(pu.Channel.ID)
	chatType := channelChatType(pu.Channel)
	title := strings.TrimSpace(pu.Channel.Title)
	if title == "" {
		title = "Untitled Chat"
	}
	username := pu.Channel.Username
	members := int(pu.Channel.ParticipantsCount)

	// Bot removed / kicked / banned / left.
	if pu.IsKicked() || pu.IsBanned() || pu.IsLeft() {
		action := "removed"
		switch {
		case pu.IsBanned():
			action = "banned"
		case pu.IsKicked():
			action = "kicked"
		case pu.IsLeft():
			action = "left"
		}
		_ = s.store.Delete(chatID)
		s.logger.BotRemovedOrDemoted(action, title, chatID, username, chatType, pu.Actor)
		return
	}

	// Bot demoted from admin.
	if pu.IsDemoted() {
		_, _ = s.store.Update(chatID, func(rec *store.ChatRecord) {
			rec.Title = title
			rec.Username = username
			rec.Type = chatType
			rec.BotIsAdmin = false
			rec.BotStatus = "member"
			rec.MissingPerms = requiredPermLabels(chatType)
			rec.MemberCount = members
			rec.LastVerifiedAt = time.Now().UTC()
		})
		s.logger.BotRemovedOrDemoted("demoted", title, chatID, username, chatType, pu.Actor)
		if s.autoLeave {
			_, _ = s.client.SendMessage(chatID, "⚠️ <b>Bot ko admin se hata diya gaya hai.</b> Leaving... 👋", &telegram.SendOptions{ParseMode: "HTML"})
			_ = s.store.Delete(chatID)
			_ = s.client.LeaveChannel(chatID)
		}
		return
	}

	// Bot added or promoted (or admin rights edited).
	adminPart, isAdmin := pu.New.(*telegram.ChannelParticipantAdmin)
	_, isCreator := pu.New.(*telegram.ChannelParticipantCreator)

	if isAdmin || isCreator {
		var perms PermissionReport
		if isCreator {
			perms = PermissionReport{IsAdmin: true}
		} else {
			perms = CheckAdminRights(chatType, adminPart.AdminRights)
		}

		action := "promoted"
		if pu.IsAdded() {
			action = "added as admin"
		}

		ownerID, hasOwner := s.fetchChannelOwnerID(chatID)
		_, _ = s.store.Update(chatID, func(rec *store.ChatRecord) {
			rec.Title = title
			rec.Username = username
			rec.Type = chatType
			if hasOwner {
				rec.OwnerID = ownerID
			}
			rec.BotIsAdmin = true
			rec.BotStatus = "admin"
			rec.MissingPerms = perms.Missing
			rec.MemberCount = members
			rec.LastVerifiedAt = time.Now().UTC()
		})

		left := false
		if !perms.HasRequired() {
			if chatType != "channel" {
				_, _ = s.client.SendMessage(chatID, formatMissingPermsWarning(chatType, perms.Missing, s.autoLeave), &telegram.SendOptions{ParseMode: "HTML"})
			}
			if s.autoLeave {
				left = true
				_ = s.store.Delete(chatID)
				_ = s.client.LeaveChannel(chatID)
			}
		}

		s.logger.BotAddedOrPromoted(action, title, chatID, username, chatType, members, pu.Actor, perms.Missing, left)
		return
	}

	// Bot added as a regular non-admin member.
	if pu.IsAdded() {
		missing := requiredPermLabels(chatType)
		_, _ = s.store.Update(chatID, func(rec *store.ChatRecord) {
			rec.Title = title
			rec.Username = username
			rec.Type = chatType
			rec.BotIsAdmin = false
			rec.BotStatus = "member"
			rec.MissingPerms = missing
			rec.MemberCount = members
			rec.LastVerifiedAt = time.Now().UTC()
		})
		left := false
		if chatType != "channel" {
			_, _ = s.client.SendMessage(chatID, formatMissingPermsWarning(chatType, missing, s.autoLeave), &telegram.SendOptions{ParseMode: "HTML"})
		}
		if s.autoLeave {
			left = true
			_ = s.store.Delete(chatID)
			_ = s.client.LeaveChannel(chatID)
		}
		s.logger.BotAddedOrPromoted("added (not admin)", title, chatID, username, chatType, members, pu.Actor, missing, left)
	}
}

// ObserveMessage passively discovers groups/channels and keeps accurate titles/types fresh.
func (s *Service) ObserveMessage(msg *telegram.NewMessage) {
	if msg == nil || isPrivatePeer(msg) {
		return
	}

	chatID := msg.ChannelID()
	if chatID == 0 {
		return
	}

	chatType, title, username, members := extractMessageChatMeta(msg)
	if chatType == "" {
		return
	}

	rec, exists := s.store.Get(chatID)
	if !exists {
		s.RefreshChat(chatID, chatType, title, username, members)
		return
	}

	needsUpdate := false
	if title != "" && title != "." && rec.Title != title {
		rec.Title = title
		needsUpdate = true
	}
	if rec.Username != username && (username != "" || msg.Channel != nil) {
		rec.Username = username
		needsUpdate = true
	}
	if rec.Type != chatType {
		rec.Type = chatType
		needsUpdate = true
	}
	if members > 0 && rec.MemberCount != members {
		rec.MemberCount = members
		needsUpdate = true
	}
	if needsUpdate {
		_, _ = s.store.Update(chatID, func(cr *store.ChatRecord) {
			cr.Title = rec.Title
			cr.Username = rec.Username
			cr.Type = rec.Type
			cr.MemberCount = rec.MemberCount
		})
	}
}

// RefreshChat verifies bot admin status, real full title, required permissions, and owner ID via MTProto.
func (s *Service) RefreshChat(chatID int64, hintType, hintTitle, hintUsername string, hintMembers int) (store.ChatRecord, bool) {
	existing, exists := s.store.Get(chatID)

	// CRITICAL FIX: always detect supergroup/channel directly from canonical ID (-100...).
	var chatType string
	if isChannelStyleID(chatID) {
		chatType = firstNonEmpty(hintType, existing.Type)
		if chatType == "" || chatType == "group" {
			chatType = "supergroup"
		}
		return s.refreshChannel(chatID, existing, exists, chatType, hintTitle, hintUsername, hintMembers)
	}
	return s.refreshBasicGroup(chatID, existing, exists, hintTitle, hintMembers)
}

func (s *Service) refreshChannel(chatID int64, existing store.ChatRecord, exists bool, chatType, hintTitle, hintUsername string, hintMembers int) (store.ChatRecord, bool) {
	// Fetch real full channel metadata so button titles are never stuck as "." or empty.
	realTitle := firstNonEmpty(hintTitle, existing.Title)
	realUsername := firstNonEmpty(hintUsername, existing.Username)
	realMembers := maxInt(hintMembers, existing.MemberCount)

	if peer, err := s.client.ResolvePeer(chatID); err == nil {
		if chPeer, ok := peer.(*telegram.InputPeerChannel); ok {
			if chats, err := s.client.ChannelsGetChannels([]telegram.InputChannel{
				&telegram.InputChannelObj{ChannelID: chPeer.ChannelID, AccessHash: chPeer.AccessHash},
			}); err == nil {
				if obj, ok := chats.(*telegram.MessagesChatsObj); ok {
					for _, c := range obj.Chats {
						if ch, ok := c.(*telegram.Channel); ok {
							chatType = channelChatType(ch)
							if strings.TrimSpace(ch.Title) != "" {
								realTitle = strings.TrimSpace(ch.Title)
							}
							realUsername = ch.Username
							if ch.ParticipantsCount > 0 {
								realMembers = int(ch.ParticipantsCount)
							}
						}
					}
				}
			}
		}
	}
	if realTitle == "" {
		realTitle = "Untitled Chat"
	}

	admins, _, err := s.client.GetChatMembers(chatID, &telegram.ParticipantOptions{
		Filter: &telegram.ChannelParticipantsAdmins{},
		Limit:  -1,
	})
	if err != nil {
		if isPermanentAccessError(err) {
			if exists {
				_ = s.store.Delete(chatID)
			}
			return store.ChatRecord{}, false
		}
		if isAdminRequiredError(err) {
			rec, _ := s.store.Update(chatID, func(cr *store.ChatRecord) {
				cr.Type = chatType
				cr.Title = realTitle
				cr.Username = realUsername
				cr.MemberCount = realMembers
				cr.BotIsAdmin = false
				cr.BotStatus = "member"
				cr.MissingPerms = requiredPermLabels(chatType)
				cr.LastVerifiedAt = time.Now().UTC()
			})
			return rec, true
		}
		log.Printf("GetChatMembers(admins) failed for %d: %v", chatID, err)
		return existing, exists
	}

	var ownerID int64
	var botIsAdmin bool
	botStatus := "member"
	var missingPerms []string

	for _, p := range admins {
		if p == nil || p.User == nil {
			continue
		}
		if _, isCreator := p.Participant.(*telegram.ChannelParticipantCreator); isCreator {
			ownerID = p.User.ID
		}
		if p.User.ID == s.botID {
			if _, isCreator := p.Participant.(*telegram.ChannelParticipantCreator); isCreator {
				botIsAdmin = true
				botStatus = "creator"
			} else if adm, isAdm := p.Participant.(*telegram.ChannelParticipantAdmin); isAdm {
				botIsAdmin = true
				botStatus = "admin"
				missingPerms = CheckAdminRights(chatType, adm.AdminRights).Missing
			}
		}
	}
	if !botIsAdmin {
		missingPerms = requiredPermLabels(chatType)
	}

	// Preserve all user-configured settings while refreshing metadata + live admin state!
	rec, err := s.store.Update(chatID, func(cr *store.ChatRecord) {
		cr.Title = realTitle
		cr.Username = realUsername
		cr.Type = chatType
		cr.OwnerID = ownerID
		cr.BotIsAdmin = botIsAdmin
		cr.BotStatus = botStatus
		cr.MissingPerms = missingPerms
		cr.MemberCount = realMembers
		cr.LastVerifiedAt = time.Now().UTC()
	})
	if err != nil {
		s.logger.Error("store upsert refreshed channel", err)
	}
	return rec, true
}

func (s *Service) refreshBasicGroup(chatID int64, existing store.ChatRecord, exists bool, hintTitle string, hintMembers int) (store.ChatRecord, bool) {
	rawID := -chatID
	if rawID <= 0 {
		return existing, exists
	}
	full, err := s.client.MessagesGetFullChat(rawID)
	if err != nil {
		if isPermanentAccessError(err) {
			if exists {
				_ = s.store.Delete(chatID)
			}
			return store.ChatRecord{}, false
		}
		log.Printf("MessagesGetFullChat failed for %d: %v", chatID, err)
		return existing, exists
	}

	title := firstNonEmpty(hintTitle, existing.Title, "Untitled Group")
	members := maxInt(hintMembers, existing.MemberCount)
	for _, ch := range full.Chats {
		if c, ok := ch.(*telegram.ChatObj); ok && c.ID == rawID {
			if strings.TrimSpace(c.Title) != "" {
				title = strings.TrimSpace(c.Title)
			}
			if c.ParticipantsCount > 0 {
				members = int(c.ParticipantsCount)
			}
		}
	}

	var ownerID int64
	botIsAdmin := false
	botStatus := "member"

	if chatFull, ok := full.FullChat.(*telegram.ChatFullObj); ok {
		if parts, ok := chatFull.Participants.(*telegram.ChatParticipantsObj); ok {
			for _, p := range parts.Participants {
				switch v := p.(type) {
				case *telegram.ChatParticipantCreator:
					ownerID = v.UserID
					if v.UserID == s.botID {
						botIsAdmin = true
						botStatus = "creator"
					}
				case *telegram.ChatParticipantAdmin:
					if v.UserID == s.botID {
						botIsAdmin = true
						botStatus = "admin"
					}
				}
			}
		}
	}

	rec, err := s.store.Update(chatID, func(cr *store.ChatRecord) {
		cr.Title = title
		cr.Type = "group"
		cr.OwnerID = ownerID
		cr.BotIsAdmin = botIsAdmin
		cr.BotStatus = botStatus
		cr.MemberCount = members
		cr.LastVerifiedAt = time.Now().UTC()
		if !botIsAdmin {
			cr.MissingPerms = requiredPermLabels("group")
		} else {
			cr.MissingPerms = nil
		}
	})
	if err != nil {
		s.logger.Error("store upsert refreshed group", err)
	}
	return rec, true
}

// ListOwnedChats returns all tracked chats where the bot is admin AND userID is the owner (creator).
func (s *Service) ListOwnedChats(_ context.Context, userID int64, filter string, forceRefresh bool) (filtered []store.ChatRecord, groupCount, channelCount int) {
	all := s.store.List()
	now := time.Now().UTC()

	var needRefresh []store.ChatRecord
	var cached []store.ChatRecord
	for _, rec := range all {
		stale := rec.LastVerifiedAt.IsZero() || now.Sub(rec.LastVerifiedAt) > verifyCacheTTL || (isChannelStyleID(rec.ID) && rec.Type == "group")
		if forceRefresh || stale {
			needRefresh = append(needRefresh, rec)
		} else {
			cached = append(cached, rec)
		}
	}

	verified := make([]store.ChatRecord, 0, len(all))
	verified = append(verified, cached...)

	if len(needRefresh) > 0 {
		results := make([]store.ChatRecord, len(needRefresh))
		keep := make([]bool, len(needRefresh))
		sem := make(chan struct{}, maxConcurrentSync)
		var wg sync.WaitGroup

		for i, rec := range needRefresh {
			wg.Add(1)
			go func(idx int, r store.ChatRecord) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				updated, ok := s.RefreshChat(r.ID, r.Type, r.Title, r.Username, r.MemberCount)
				if ok {
					results[idx] = updated
					keep[idx] = true
				}
			}(i, rec)
		}
		wg.Wait()

		for i, ok := range keep {
			if ok {
				verified = append(verified, results[i])
			}
		}
	}

	for _, rec := range verified {
		if !rec.BotIsAdmin || rec.OwnerID != userID {
			continue
		}

		if rec.IsChannel() {
			channelCount++
		} else {
			groupCount++
		}

		switch filter {
		case FilterGroup:
			if rec.IsGroup() {
				filtered = append(filtered, rec)
			}
		case FilterChannel:
			if rec.IsChannel() {
				filtered = append(filtered, rec)
			}
		default:
			filtered = append(filtered, rec)
		}
	}

	sort.Slice(filtered, func(i, j int) bool {
		if filter == FilterAll && filtered[i].IsChannel() != filtered[j].IsChannel() {
			return !filtered[i].IsChannel()
		}
		ti := strings.ToLower(filtered[i].Title)
		tj := strings.ToLower(filtered[j].Title)
		if ti == tj {
			return filtered[i].ID < filtered[j].ID
		}
		return ti < tj
	})

	return filtered, groupCount, channelCount
}

// VerifyOwnedChat live-checks that bot is admin and userID is the owner of chatID.
func (s *Service) VerifyOwnedChat(chatID, userID int64) (store.ChatRecord, bool, string) {
	rec, ok := s.RefreshChat(chatID, "", "", "", 0)
	if !ok {
		return store.ChatRecord{}, false, "Bot is chat me maujood nahi hai ya access nahi hai."
	}
	if !rec.BotIsAdmin {
		return rec, false, "Bot ab is chat me admin nahi hai. Pehle bot ko admin banayein."
	}
	if rec.OwnerID != userID {
		return rec, false, "Sirf is chat ka owner hi isay manage kar sakta hai."
	}
	return rec, true, ""
}

// ListLiveAdmins returns non-bot, non-owner admins in a channel/supergroup (synced into ManagedAdmins).
func (s *Service) ListLiveAdmins(chatID int64) ([]store.AdminRecord, error) {
	rec, ok := s.store.Get(chatID)
	if !ok {
		return nil, nil
	}
	if !isChannelStyleID(chatID) {
		out := make([]store.AdminRecord, 0, len(rec.ManagedAdmins))
		for _, a := range rec.ManagedAdmins {
			out = append(out, a)
		}
		return out, nil
	}

	admins, _, err := s.client.GetChatMembers(chatID, &telegram.ParticipantOptions{
		Filter: &telegram.ChannelParticipantsAdmins{},
		Limit:  -1,
	})
	if err != nil {
		return nil, err
	}

	var out []store.AdminRecord
	_, _ = s.store.Update(chatID, func(cr *store.ChatRecord) {
		if cr.ManagedAdmins == nil {
			cr.ManagedAdmins = make(map[int64]store.AdminRecord)
		}
		for _, p := range admins {
			if p == nil || p.User == nil {
				continue
			}
			uid := p.User.ID
			if uid == s.botID || uid == cr.OwnerID {
				continue
			}
			admPart, isAdm := p.Participant.(*telegram.ChannelParticipantAdmin)
			if !isAdm {
				continue
			}
			existing := cr.ManagedAdmins[uid]
			existing.UserID = uid
			existing.Name = formatUserDisplay(p.User)
			existing.Username = p.User.Username
			existing.Rank = admPart.Rank
			existing.Rights = FromTelegramRights(admPart.AdminRights)
			existing.UpdatedAt = time.Now().UTC()
			cr.ManagedAdmins[uid] = existing
			out = append(out, existing)
		}
	})

	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (s *Service) isUserBannedLive(chatID, userID int64) bool {
	if !isChannelStyleID(chatID) || userID == 0 {
		return false
	}
	p, err := s.client.GetChatMember(chatID, userID)
	if err != nil || p == nil {
		return false
	}
	if banned, ok := p.Participant.(*telegram.ChannelParticipantBanned); ok && banned.BannedRights != nil {
		return banned.BannedRights.ViewMessages
	}
	return false
}

func (s *Service) isUserMutedLive(chatID, userID int64) bool {
	if !isChannelStyleID(chatID) || userID == 0 {
		return false
	}
	p, err := s.client.GetChatMember(chatID, userID)
	if err != nil || p == nil {
		return false
	}
	if banned, ok := p.Participant.(*telegram.ChannelParticipantBanned); ok && banned.BannedRights != nil {
		return !banned.BannedRights.ViewMessages && banned.BannedRights.SendMessages
	}
	return false
}

func (s *Service) isUserChatAdmin(chatID int64, chatType string, userID int64) bool {
	if userID == 0 {
		return false
	}
	if rec, ok := s.store.Get(chatID); ok && rec.OwnerID == userID {
		return true
	}
	if !isChannelStyleID(chatID) || chatType == "group" {
		if rec, ok := s.store.Get(chatID); ok {
			_, exists := rec.ManagedAdmins[userID]
			return exists
		}
		return false
	}
	p, err := s.client.GetChatMember(chatID, userID)
	if err != nil || p == nil {
		return false
	}
	return p.Status == telegram.Admin || p.Status == telegram.Creator
}

func (s *Service) fetchChannelOwnerID(chatID int64) (int64, bool) {
	admins, _, err := s.client.GetChatMembers(chatID, &telegram.ParticipantOptions{
		Filter: &telegram.ChannelParticipantsAdmins{},
		Limit:  -1,
	})
	if err != nil {
		return 0, false
	}
	for _, p := range admins {
		if p == nil || p.User == nil {
			continue
		}
		if _, ok := p.Participant.(*telegram.ChannelParticipantCreator); ok {
			return p.User.ID, true
		}
	}
	return 0, false
}

func isPrivatePeer(msg *telegram.NewMessage) bool {
	if msg == nil || msg.Message == nil || msg.Message.PeerID == nil {
		return true
	}
	_, ok := msg.Message.PeerID.(*telegram.PeerUser)
	return ok
}

// extractMessageChatMeta inspects msg.Message.PeerID directly so supergroups are NEVER misclassified as basic groups.
func extractMessageChatMeta(msg *telegram.NewMessage) (chatType, title, username string, members int) {
	if msg == nil || msg.Message == nil || msg.Message.PeerID == nil {
		return "", "", "", 0
	}
	switch msg.Message.PeerID.(type) {
	case *telegram.PeerChannel:
		if msg.Channel != nil {
			chatType = channelChatType(msg.Channel)
			title = strings.TrimSpace(msg.Channel.Title)
			username = msg.Channel.Username
			members = int(msg.Channel.ParticipantsCount)
			return
		}
		return "supergroup", "", "", 0
	case *telegram.PeerChat:
		if msg.Chat != nil {
			return "group", strings.TrimSpace(msg.Chat.Title), "", int(msg.Chat.ParticipantsCount)
		}
		return "group", "", "", 0
	default:
		return "", "", "", 0
	}
}

func isChannelStyleID(chatID int64) bool {
	return chatID <= -1000000000000
}

func channelChatType(ch *telegram.Channel) string {
	if ch != nil && ch.Broadcast && !ch.Megagroup {
		return "channel"
	}
	return "supergroup"
}

func canonicalChannelID(rawID int64) int64 {
	if rawID <= 0 {
		return rawID
	}
	return -1000000000000 - rawID
}

func isAdminRequiredError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToUpper(err.Error()), "CHAT_ADMIN_REQUIRED")
}

func isPermanentAccessError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToUpper(err.Error())
	return strings.Contains(s, "CHANNEL_PRIVATE") ||
		strings.Contains(s, "CHANNEL_INVALID") ||
		strings.Contains(s, "CHAT_INVALID") ||
		strings.Contains(s, "USER_NOT_PARTICIPANT") ||
		strings.Contains(s, "PEER_ID_INVALID")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
