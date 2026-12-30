package bot

import (
	"fmt"
	"html"
	"log"
	"sync"
	"time"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/store"
)

type banEventKey struct {
	chatID  int64
	adminID int64
}

// AntiNukeTracker tracks admin bans in rolling 24h and burst windows.
type AntiNukeTracker struct {
	mu     sync.Mutex
	events map[banEventKey][]time.Time
}

// NewAntiNukeTracker creates a new AntiNukeTracker.
func NewAntiNukeTracker() *AntiNukeTracker {
	return &AntiNukeTracker{
		events: make(map[banEventKey][]time.Time),
	}
}

// RecordBan records a ban/kick executed by adminID in chatID and returns
// (dailyCount, burstCount) within 24h and burstWindow respectively.
func (t *AntiNukeTracker) RecordBan(chatID, adminID int64, burstWindow time.Duration) (dailyCount, burstCount int) {
	now := time.Now()
	dayCutoff := now.Add(-24 * time.Hour)
	burstCutoff := now.Add(-burstWindow)
	key := banEventKey{chatID: chatID, adminID: adminID}

	t.mu.Lock()
	defer t.mu.Unlock()

	old := t.events[key]
	pruned := make([]time.Time, 0, len(old)+1)
	for _, ts := range old {
		if ts.After(dayCutoff) {
			pruned = append(pruned, ts)
			if ts.After(burstCutoff) {
				burstCount++
			}
		}
	}
	pruned = append(pruned, now)
	t.events[key] = pruned
	return len(pruned), burstCount + 1
}

// EffectiveAntiNuke merges per-group overrides with bot-owner global defaults.
func (s *Service) EffectiveAntiNuke(rec store.ChatRecord) store.AntiNukeConfig {
	def := s.defaults.Get()
	cfg := rec.AntiNuke
	if cfg.DailyBanLimit <= 0 {
		cfg.DailyBanLimit = def.DailyBanLimit
	}
	if cfg.RevokeHours <= 0 {
		cfg.RevokeHours = def.RevokeHours
	}
	if cfg.BurstWindowSec <= 0 {
		cfg.BurstWindowSec = def.BurstWindowSec
	}
	if cfg.BurstDemoteTrig <= 0 {
		cfg.BurstDemoteTrig = def.BurstDemoteTrig
	}
	if cfg.BurstDemoteMax <= 0 {
		cfg.BurstDemoteMax = def.BurstDemoteMax
	}
	return cfg
}

// handleAdminBanAction checks suspicious ban activity when another admin bans/kicks someone.
func (s *Service) handleAdminBanAction(pu *telegram.ParticipantUpdate) {
	if pu == nil || pu.Channel == nil || pu.Actor == nil {
		return
	}
	actorID := pu.ActorID()
	if actorID == 0 || actorID == s.botID {
		return
	}

	chatID := canonicalChannelID(pu.Channel.ID)
	rec, ok := s.store.Get(chatID)
	if !ok || !rec.BotIsAdmin || !rec.AntiNuke.Enabled {
		return
	}
	// Never touch the group/channel owner.
	if actorID == rec.OwnerID {
		return
	}

	cfg := s.EffectiveAntiNuke(rec)
	dailyCount, burstCount := s.antiNuke.RecordBan(chatID, actorID, time.Duration(cfg.BurstWindowSec)*time.Second)

	actorName := formatUserDisplay(pu.Actor)
	chatType := channelChatType(pu.Channel)
	chatTitle := firstNonEmpty(pu.Channel.Title, rec.Title, "Untitled Chat")

	// 1. Burst / userbot script protection (checked FIRST because speed matters!).
	if burstCount >= cfg.BurstDemoteTrig {
		prevRights := s.getSavedOrDefaultRights(rec, actorID)
		prevRank := ""
		if adm, exists := rec.ManagedAdmins[actorID]; exists {
			prevRank = adm.Rank
		}
		promoterNote := ""
		if adm, exists := rec.ManagedAdmins[actorID]; exists && adm.PromotedBy != 0 {
			promoterNote = fmt.Sprintf(" (promoted by admin %d)", adm.PromotedBy)
		}

		// Over hard-ban threshold (> 30 by default) -> permanent ban the rogue admin!
		if burstCount > cfg.BurstDemoteMax {
			_, demErr := s.client.EditAdmin(chatID, actorID, &telegram.AdminOptions{
				IsAdmin: false,
				Rights:  &telegram.ChatAdminRights{},
			})
			_, banErr := s.client.EditBanned(chatID, actorID, &telegram.BannedOptions{Ban: true})
			errNote := ""
			if demErr != nil || banErr != nil {
				errNote = fmt.Sprintf(" (demoteErr=%v, banErr=%v)%s", demErr, banErr, promoterNote)
			}
			s.removeManagedAdmin(chatID, actorID)

			caseRec, _ := s.cases.Create(store.CaseRecord{
				ChatID:         chatID,
				ChatTitle:      chatTitle,
				OffenderID:     actorID,
				OffenderName:   actorName,
				OffenderRole:   "admin",
				ActionTaken:    "hard_banned",
				Category:       "anti_nuke_hard_ban",
				Reason:         fmt.Sprintf("Executed %d bans inside %ds (exceeded max %d).%s", burstCount, cfg.BurstWindowSec, cfg.BurstDemoteMax, promoterNote),
				PreviousRights: prevRights,
				PreviousRank:   prevRank,
			})
			s.notifyOwnerCase(rec.OwnerID, caseRec, errNote)
			return
		}

		// Burst trigger hit and <= max (e.g. <= 30) -> DEMOTE immediately!
		_, demErr := s.client.EditAdmin(chatID, actorID, &telegram.AdminOptions{
			IsAdmin: false,
			Rights:  &telegram.ChatAdminRights{},
		})
		errNote := ""
		if demErr != nil {
			errNote = fmt.Sprintf(" (demote failed: %v%s)", demErr, promoterNote)
		} else {
			s.removeManagedAdmin(chatID, actorID)
		}

		caseRec, _ := s.cases.Create(store.CaseRecord{
			ChatID:         chatID,
			ChatTitle:      chatTitle,
			OffenderID:     actorID,
			OffenderName:   actorName,
			OffenderRole:   "admin",
			ActionTaken:    "demoted",
			Category:       "anti_nuke_demote",
			Reason:         fmt.Sprintf("Suspicious ban burst detected: %d bans inside %ds (under hard-ban threshold %d).%s", burstCount, cfg.BurstWindowSec, cfg.BurstDemoteMax, promoterNote),
			PreviousRights: prevRights,
			PreviousRank:   prevRank,
		})
		s.notifyOwnerCase(rec.OwnerID, caseRec, errNote)
		return
	}

	// 2. Daily ban limit exceeded -> revoke BanUsers right for configured cooldown hours.
	if dailyCount > cfg.DailyBanLimit {
		adm, hasAdm := rec.ManagedAdmins[actorID]
		if hasAdm && adm.RestoreBanRight && time.Now().Before(adm.BanRevokedUntil) {
			return // Already revoked
		}
		prevRights := s.getSavedOrDefaultRights(rec, actorID)
		if !prevRights.BanUsers {
			return
		}

		newRights := prevRights
		newRights.BanUsers = false
		rank := adm.Rank
		_, err := s.client.EditAdmin(chatID, actorID, &telegram.AdminOptions{
			IsAdmin: true,
			Rights:  ToTelegramRights(newRights, chatType),
			Rank:    rank,
		})
		if err != nil {
			s.logger.Error(fmt.Sprintf("anti-nuke revoke ban right failed in %d for %d", chatID, actorID), err)
			s.notifyOwnerRaw(rec.OwnerID, fmt.Sprintf(
				"⚠️ <b>Ban Limit Alert (%s)</b>\nAdmin %s (<code>%d</code>) exceeded the daily ban limit (%d/%d), "+
					"but I could not revoke their Ban right: <code>%s</code>\n\n<i>Note: I can only modify admins promoted through this bot.</i>",
				html.EscapeString(chatTitle), html.EscapeString(actorName), actorID, dailyCount, cfg.DailyBanLimit, html.EscapeString(err.Error()),
			))
			return
		}

		restoreAt := time.Now().UTC().Add(time.Duration(cfg.RevokeHours) * time.Hour)
		_, _ = s.store.Update(chatID, func(cr *store.ChatRecord) {
			if cr.ManagedAdmins == nil {
				cr.ManagedAdmins = make(map[int64]store.AdminRecord)
			}
			a := cr.ManagedAdmins[actorID]
			a.UserID = actorID
			a.Name = actorName
			a.Username = pu.Actor.Username
			a.Rights = newRights
			a.PromotedByBot = true
			a.RestoreBanRight = true
			a.BanRevokedUntil = restoreAt
			a.UpdatedAt = time.Now().UTC()
			cr.ManagedAdmins[actorID] = a
		})

		s.notifyOwnerRaw(rec.OwnerID, fmt.Sprintf(
			"🛡 <b>Daily Ban Limit Exceeded</b>\n\n"+
				"• <b>Chat:</b> %s (<code>%d</code>)\n"+
				"• <b>Admin:</b> %s (<code>%d</code>)\n"+
				"• <b>Bans (24h):</b> %d (limit: %d)\n"+
				"• <b>Action:</b> <code>Ban Users</code> right temporarily revoked for <b>%dh</b>\n"+
				"• <b>Auto-restore:</b> %s",
			html.EscapeString(chatTitle), chatID, html.EscapeString(actorName), actorID,
			dailyCount, cfg.DailyBanLimit, cfg.RevokeHours, restoreAt.Format("02 Jan 15:04 UTC"),
		))
		s.logGroupAction(rec, "punish", "🛡", "#BAN_RIGHT_REVOKED", "Owner Helper", s.botID, actorName, actorID, []string{
			fmt.Sprintf("• <b>Bans (24h):</b> %d/%d", dailyCount, cfg.DailyBanLimit),
			fmt.Sprintf("• <b>Duration:</b> %dh", cfg.RevokeHours),
		}, nil)
	}
}

// RestoreExpiredBanRights restores any admin's BanUsers right whose cooldown has expired.
func (s *Service) RestoreExpiredBanRights() {
	now := time.Now().UTC()
	for _, rec := range s.store.List() {
		if len(rec.ManagedAdmins) == 0 || !rec.BotIsAdmin {
			continue
		}
		for adminID, adm := range rec.ManagedAdmins {
			if !adm.RestoreBanRight || adm.BanRevokedUntil.IsZero() || now.Before(adm.BanRevokedUntil) {
				continue
			}
			restored := adm.Rights
			restored.BanUsers = true
			_, err := s.client.EditAdmin(rec.ID, adminID, &telegram.AdminOptions{
				IsAdmin: true,
				Rights:  ToTelegramRights(restored, rec.Type),
				Rank:    adm.Rank,
			})
			if err != nil {
				log.Printf("failed to restore ban right for admin %d in chat %d: %v", adminID, rec.ID, err)
				continue
			}
			_, _ = s.store.Update(rec.ID, func(cr *store.ChatRecord) {
				if a, ok := cr.ManagedAdmins[adminID]; ok {
					a.Rights = restored
					a.RestoreBanRight = false
					a.BanRevokedUntil = time.Time{}
					a.UpdatedAt = time.Now().UTC()
					cr.ManagedAdmins[adminID] = a
				}
			})
			s.notifyOwnerRaw(rec.OwnerID, fmt.Sprintf(
				"✅ <b>Ban Right Restored</b>\n\n• <b>Chat:</b> %s\n• <b>Admin:</b> %s (<code>%d</code>)\nCooldown completed; <code>Ban Users</code> right is active again.",
				html.EscapeString(rec.Title), html.EscapeString(firstNonEmpty(adm.Name, fmt.Sprintf("User %d", adminID))), adminID,
			))
		}
	}
}

func (s *Service) getSavedOrDefaultRights(rec store.ChatRecord, adminID int64) store.AdminRightsConfig {
	if adm, ok := rec.ManagedAdmins[adminID]; ok && HasAnyRight(adm.Rights) {
		return adm.Rights
	}
	return rec.EffectiveDefaultRights()
}

func (s *Service) removeManagedAdmin(chatID, adminID int64) {
	_, _ = s.store.Update(chatID, func(cr *store.ChatRecord) {
		delete(cr.ManagedAdmins, adminID)
	})
}

func formatUserDisplay(u *telegram.UserObj) string {
	if u == nil {
		return "Unknown User"
	}
	name := ""
	if u.FirstName != "" || u.LastName != "" {
		name = u.FirstName
		if u.LastName != "" {
			if name != "" {
				name += " "
			}
			name += u.LastName
		}
	}
	if u.Username != "" {
		if name != "" {
			return fmt.Sprintf("%s (@%s)", name, u.Username)
		}
		return "@" + u.Username
	}
	if name != "" {
		return name
	}
	return fmt.Sprintf("User %d", u.ID)
}
