package bot

import (
	"context"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/dispatcher"
	"owner-helper/internal/store"
)

// Handler routes MTProto updates through the bounded concurrent worker pool.
type Handler struct {
	client      *telegram.Client
	service     *Service
	pool        *dispatcher.Pool
	dmState     *DMStateStore
	botUsername string
	links       MenuLinks
}

// NewHandler creates a new Handler.
func NewHandler(client *telegram.Client, service *Service, pool *dispatcher.Pool, botUsername string, links MenuLinks) *Handler {
	return &Handler{
		client:      client,
		service:     service,
		pool:        pool,
		dmState:     NewDMStateStore(),
		botUsername: botUsername,
		links:       links,
	}
}

// Register attaches all MTProto event handlers to the gogram client.
func (h *Handler) Register() {
	h.client.On("participant", func(pu *telegram.ParticipantUpdate) error {
		key := int64(0)
		if pu != nil && pu.Channel != nil {
			key = canonicalChannelID(pu.Channel.ID)
		}
		h.pool.Submit(key, func(_ context.Context) {
			h.service.HandleParticipant(pu)
		})
		return nil
	})

	h.client.On("message", func(msg *telegram.NewMessage) error {
		key := msg.ChannelID()
		h.pool.Submit(key, func(ctx context.Context) {
			h.handleMessage(ctx, msg)
		})
		return nil
	})

	h.client.On("callback", func(cq *telegram.CallbackQuery) error {
		key := cq.GetChatID()
		h.pool.Submit(key, func(ctx context.Context) {
			h.handleCallback(ctx, cq)
		})
		return nil
	})

	h.client.AddRawHandler(&telegram.UpdateBotChatInviteRequester{}, func(upd telegram.Update, _ *telegram.Client) error {
		jr, ok := upd.(*telegram.UpdateBotChatInviteRequester)
		if !ok || jr == nil {
			return nil
		}
		key := peerToCanonicalID(jr.Peer)
		h.pool.Submit(key, func(_ context.Context) {
			h.service.HandleJoinRequest(jr)
		})
		return nil
	})
}

func (h *Handler) handleMessage(ctx context.Context, msg *telegram.NewMessage) {
	if msg == nil {
		return
	}

	if !isPrivatePeer(msg) {
		h.handleGroupOrChannelMessage(ctx, msg)
		return
	}

	h.handlePrivateMessage(msg)
}

func (h *Handler) handlePrivateMessage(msg *telegram.NewMessage) {
	text := strings.TrimSpace(msg.Text())
	userID := msg.SenderID()

	if isCommand(text, "cancel", h.botUsername) {
		h.dmState.Clear(userID)
		h.send(msg.ChannelID(), "❌ Cancelled.", buildStartKeyboard(h.botUsername, h.links))
		return
	}

	if isCommand(text, "start", h.botUsername) {
		h.dmState.Clear(userID)
		if payload := commandPayload(text); strings.HasPrefix(payload, "cfg_") {
			if targetChatID, err := strconv.ParseInt(strings.TrimPrefix(payload, "cfg_"), 10, 64); err == nil {
				rec, allowed, reason := h.service.VerifyOwnedChat(targetChatID, userID)
				if !allowed {
					h.send(msg.ChannelID(), "⚠️ "+html.EscapeString(reason), buildStartKeyboard(h.botUsername, h.links))
					return
				}
				h.send(msg.ChannelID(), h.formatChatDetailText(rec), buildChatDetailKeyboard(rec, FilterAll, 0))
				return
			}
		}
		h.send(msg.ChannelID(), formatHomeText(), buildStartKeyboard(h.botUsername, h.links))
		return
	}

	if isCommand(text, "help", h.botUsername) {
		h.send(msg.ChannelID(), formatHelpText(), buildBackHomeKeyboard())
		return
	}

	if isCommand(text, "defaults", h.botUsername) {
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			h.send(msg.ChannelID(), "⚠️ Sirf bot ka main owner hi global defaults change kar sakta hai.", nil)
			return
		}
		def := h.service.defaults.Get()
		h.send(msg.ChannelID(), formatGlobalDefaultsText(def), buildGlobalDefaultsKeyboard(def))
		return
	}

	if isCommand(text, "autodm", h.botUsername) {
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			h.send(msg.ChannelID(), "⚠️ Sirf bot ka main owner hi Join Auto-DM configure kar sakta hai.", nil)
			return
		}
		cfg := h.service.autoDM.Get()
		h.send(msg.ChannelID(), formatGlobalAutoDMText(cfg), buildGlobalAutoDMKeyboard(cfg))
		return
	}

	// Check if waiting for conversational DM input (forward log channel, banner photo, buttons, etc.).
	if st, ok := h.dmState.Take(userID); ok {
		h.handleDMPromptInput(userID, st, msg)
		return
	}
}

func (h *Handler) handleDMPromptInput(userID int64, st DMPendingState, msg *telegram.NewMessage) {
	input := strings.TrimSpace(msg.Text())

	// Global Join Auto-DM prompts (bot main owner only).
	if st.Action == ActionGlobalBanner {
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			return
		}
		if msg.Photo() == nil {
			h.send(userID, "⚠️ Please send a <b>photo</b> for the Join Auto-DM banner (or /cancel).", buildCancelKeyboard("admglobal"))
			h.dmState.Set(userID, st)
			return
		}
		bannerPath := "data/banner.jpg"
		saved, err := h.client.DownloadMedia(msg.Photo(), &telegram.DownloadOptions{FileName: bannerPath})
		if err != nil {
			h.send(userID, fmt.Sprintf("❌ Could not save banner photo: <code>%s</code>", html.EscapeString(err.Error())), nil)
			return
		}
		_ = h.service.autoDM.Update(func(c *store.GlobalAutoDMConfig) {
			c.BannerPath = saved
		})
		cfg := h.service.autoDM.Get()
		h.send(userID, "✅ Banner photo saved!\n\n"+formatGlobalAutoDMText(cfg), buildGlobalAutoDMKeyboard(cfg))
		return
	}
	if st.Action == ActionGlobalAddBtn {
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			return
		}
		title, link, ok := strings.Cut(input, "|")
		title = strings.TrimSpace(title)
		link = strings.TrimSpace(link)
		if !ok || title == "" || !strings.HasPrefix(link, "http") {
			h.send(userID, "⚠️ Format: <code>Button Title | https://t.me/yourlink</code>\nSend /cancel to abort.", buildCancelKeyboard("admglobal"))
			h.dmState.Set(userID, st)
			return
		}
		_ = h.service.autoDM.Update(func(c *store.GlobalAutoDMConfig) {
			c.Buttons = append(c.Buttons, store.CustomLinkButton{Title: title, URL: link})
		})
		cfg := h.service.autoDM.Get()
		h.send(userID, "✅ Button added!\n\n"+formatGlobalAutoDMText(cfg), buildGlobalAutoDMKeyboard(cfg))
		return
	}

	// Main bot owner global defaults prompts.
	if st.Action == ActionDefaultBanLimit || st.Action == ActionDefaultRevokeHrs {
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			return
		}
		val, err := strconv.Atoi(input)
		if err != nil || val < 1 || val > 720 {
			h.send(userID, "⚠️ Valid number bhejein (1..720).", nil)
			return
		}
		_ = h.service.defaults.Update(func(d *store.GlobalDefaults) {
			if st.Action == ActionDefaultBanLimit {
				d.DailyBanLimit = val
			} else {
				d.RevokeHours = val
			}
		})
		def := h.service.defaults.Get()
		h.send(userID, "✅ Default updated!\n\n"+formatGlobalDefaultsText(def), buildGlobalDefaultsKeyboard(def))
		return
	}

	rec, allowed, reason := h.service.VerifyOwnedChat(st.ChatID, userID)
	if !allowed {
		h.send(userID, "⚠️ "+html.EscapeString(reason), buildStartKeyboard(h.botUsername, h.links))
		return
	}

	backAdm := buildAdminsMenuKeyboard(rec.ID, nil, st.Filter, st.Page)
	switch st.Action {
	case ActionSetLogChannel:
		if msg.Message == nil || msg.Message.FwdFrom == nil || msg.Message.FwdFrom.FromID == nil {
			h.send(userID, "⚠️ Please <b>forward</b> a message from the Log channel here (or /cancel).", buildCancelKeyboard(fmt.Sprintf("lc:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		logChID := peerToCanonicalID(msg.Message.FwdFrom.FromID)
		title, err := h.service.SetLogChannel(rec.ID, userID, logChID)
		if err != nil {
			h.send(userID, fmt.Sprintf("❌ Could not set log channel: <code>%s</code>\n\nFix that and forward again, or /cancel.", html.EscapeString(err.Error())), buildCancelKeyboard(fmt.Sprintf("lc:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		updated, _ := h.service.store.Get(rec.ID)
		h.send(userID, fmt.Sprintf("✅ <b>Log channel set!</b>\nConnected to <b>%s</b> (<code>%d</code>).", html.EscapeString(title), logChID), buildLogChannelKeyboard(updated, st.Filter, st.Page))

	case ActionAddAutoApprove:
		if len(rec.AutoApprove.Buttons) >= 2 {
			h.send(userID, "⚠️ Maximum 2 required buttons allowed.", buildAutoApproveKeyboard(rec, st.Filter, st.Page))
			return
		}
		parts := strings.Split(input, "|")
		if len(parts) < 2 {
			h.send(userID, "⚠️ Format:\n<code>Button Title | https://t.me/channel_or_invite | @channel_or_-100id</code>\n\n(3rd part optional for private invite links to verify membership/join request!)\nSend /cancel to abort.", buildCancelKeyboard(fmt.Sprintf("aa:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		btnTitle := strings.TrimSpace(parts[0])
		btnURL := strings.TrimSpace(parts[1])
		if btnTitle == "" || !strings.HasPrefix(btnURL, "http") {
			h.send(userID, "⚠️ Valid title and https:// link required. Try again or /cancel.", buildCancelKeyboard(fmt.Sprintf("aa:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		var targetChatID int64
		if len(parts) >= 3 {
			rawTarget := strings.TrimSpace(parts[2])
			if id, err := strconv.ParseInt(rawTarget, 10, 64); err == nil {
				targetChatID = id
			} else if rawTarget != "" {
				if p, err := h.client.ResolveUsername(strings.TrimPrefix(rawTarget, "@")); err == nil {
					if ch, ok := p.(*telegram.Channel); ok {
						targetChatID = canonicalChannelID(ch.ID)
					}
				}
			}
		} else if strings.Contains(btnURL, "t.me/") && !strings.Contains(btnURL, "t.me/+") && !strings.Contains(btnURL, "joinchat") {
			slug := strings.TrimPrefix(btnURL, "https://t.me/")
			slug = strings.TrimPrefix(slug, "http://t.me/")
			slug = strings.Split(slug, "/")[0]
			slug = strings.Split(slug, "?")[0]
			if slug != "" {
				if p, err := h.client.ResolveUsername(slug); err == nil {
					if ch, ok := p.(*telegram.Channel); ok {
						targetChatID = canonicalChannelID(ch.ID)
					}
				}
			}
		}
		updated, _ := h.service.store.Update(rec.ID, func(cr *store.ChatRecord) {
			cr.AutoApprove.Buttons = append(cr.AutoApprove.Buttons, store.ForceJoinButton{
				Title:        btnTitle,
				URL:          btnURL,
				TargetChatID: targetChatID,
			})
		})
		h.send(userID, "✅ Required button added!\n\n"+formatAutoApproveText(updated), buildAutoApproveKeyboard(updated, st.Filter, st.Page))

	case ActionAddAdmin:
		uid, name, uname, err := h.service.resolveUserIdentifier(input)
		if err != nil {
			h.send(userID, fmt.Sprintf("❌ Could not find user: <code>%s</code>\nDobara try karein ya /cancel bhejein.", html.EscapeString(err.Error())), buildCancelKeyboard(fmt.Sprintf("adm:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		if uid == rec.OwnerID || uid == h.service.botID {
			h.send(userID, "⚠️ Owner ya bot ko admin add nahi kiya ja sakta.", backAdm)
			return
		}
		adm, err := h.service.PromoteAdmin(rec.ID, uid, name, uname, "")
		if err != nil {
			h.send(userID, fmt.Sprintf("❌ Promote failed: <code>%s</code>\n<i>Ensure karein ki bot ko <b>Add Admins</b> permission mili hai.</i>", html.EscapeString(err.Error())), backAdm)
			return
		}
		h.send(userID, fmt.Sprintf("✅ <b>%s</b> (<code>%d</code>) ab <b>%s</b> me admin ban gaye!\nNeeche se unki single permissions toggle karein:", html.EscapeString(adm.Name), adm.UserID, html.EscapeString(rec.Title)),
			buildPermToggleKeyboard(rec.ID, adm.UserID, rec.Type, adm.Rights, false, st.Filter, st.Page))

	case ActionRemoveAdmin:
		uid, name, _, err := h.service.resolveUserIdentifier(input)
		if err != nil {
			h.send(userID, fmt.Sprintf("❌ Could not find user: <code>%s</code>\nDobara try karein ya /cancel bhejein.", html.EscapeString(err.Error())), buildCancelKeyboard(fmt.Sprintf("adm:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		if err := h.service.DemoteAdmin(rec.ID, uid); err != nil {
			h.send(userID, fmt.Sprintf("❌ Remove admin failed: <code>%s</code>", html.EscapeString(err.Error())), backAdm)
			return
		}
		h.send(userID, fmt.Sprintf("🗑 <b>%s</b> (<code>%d</code>) ko <b>%s</b> ke admin list se hata diya gaya.", html.EscapeString(name), uid, html.EscapeString(rec.Title)),
			buildAdminsMenuKeyboard(rec.ID, h.safeLiveAdmins(rec.ID), st.Filter, st.Page))

	case ActionSetBanLimit, ActionSetRevokeHours, ActionSetBurstTrig, ActionSetBurstMax:
		val, err := strconv.Atoi(input)
		if err != nil || val < 1 || val > 720 {
			h.send(userID, "⚠️ Valid number bhejein (1..720).", buildCancelKeyboard(fmt.Sprintf("an:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		updated, _ := h.service.store.Update(rec.ID, func(cr *store.ChatRecord) {
			switch st.Action {
			case ActionSetBanLimit:
				cr.AntiNuke.DailyBanLimit = val
			case ActionSetRevokeHours:
				cr.AntiNuke.RevokeHours = val
			case ActionSetBurstTrig:
				cr.AntiNuke.BurstDemoteTrig = val
			case ActionSetBurstMax:
				cr.AntiNuke.BurstDemoteMax = val
			}
		})
		eff := h.service.EffectiveAntiNuke(updated)
		h.send(userID, "✅ Updated!\n\n"+h.formatAntiNukeText(updated, eff), buildAntiNukeKeyboard(updated, eff, st.Filter, st.Page))

	case ActionSetSchedStart, ActionSetSchedEnd:
		norm, ok := normalizeHHMM(input)
		if !ok {
			h.send(userID, "⚠️ Valid 24-hour time bhejein, jaise <code>23:00</code> ya <code>07:30</code>.", buildCancelKeyboard(fmt.Sprintf("sc:%d:%s:%d", rec.ID, st.Filter, st.Page)))
			h.dmState.Set(userID, st)
			return
		}
		updated, _ := h.service.store.Update(rec.ID, func(cr *store.ChatRecord) {
			if st.Action == ActionSetSchedStart {
				cr.Schedule.StartHHMM = norm
			} else {
				cr.Schedule.EndHHMM = norm
			}
		})
		h.send(userID, "✅ Schedule updated!\n\n"+h.formatScheduleText(updated), buildScheduleKeyboard(updated, st.Filter, st.Page))
	}
}

func (h *Handler) handleGroupOrChannelMessage(ctx context.Context, msg *telegram.NewMessage) {
	h.service.ObserveMessage(msg)

	text := strings.TrimSpace(msg.Text())
	chatID := msg.ChannelID()
	chatType, title, username, members := extractMessageChatMeta(msg)

	// 1. Handle commands first.
	if strings.HasPrefix(text, "/") {
		switch {
		case isCommand(text, "reload", h.botUsername):
			rec, ok := h.service.RefreshChat(chatID, chatType, title, username, members)
			if !ok {
				h.send(chatID, "⚠️ Chat sync nahi ho saka. Ensure karein ki bot added aur admin hai.", nil)
				return
			}
			h.send(chatID, formatReloadText(rec), nil)
			return

		case isCommand(text, "settings", h.botUsername):
			if chatType == "channel" || h.botUsername == "" {
				return
			}
			rec, allowed, reason := h.service.VerifyOwnedChat(chatID, msg.SenderID())
			if !allowed {
				h.send(chatID, "⚠️ "+html.EscapeString(reason), nil)
				return
			}
			kb := telegram.NewKeyboard()
			kb.AddRow(telegram.Button.URL("📩 Open in pvt", fmt.Sprintf("https://t.me/%s?start=cfg_%d", h.botUsername, rec.ID)))
			h.send(chatID, fmt.Sprintf("⚙️ <b>%s</b>\n\nSettings open karne ke liye neeche <b>Open in pvt</b> button dabayein:", html.EscapeString(rec.Title)), kb.Build())
			return

		case isCommand(text, "start", h.botUsername):
			if chatType != "channel" && h.botUsername != "" {
				kb := telegram.NewKeyboard()
				kb.AddRow(telegram.Button.URL("📩 Open in pvt", fmt.Sprintf("https://t.me/%s?start=home", h.botUsername)))
				h.send(chatID, "👋 <b>Owner Helper</b> ko manage karne ke liye mujhe private chat me open karein.", kb.Build())
			}
			return
		}

		if h.handleModerationCommand(msg) {
			return
		}
	}

	// 2. Passive enforcement pipeline (global /nsfw sticker packs -> content filter & schedule -> AI guardian).
	rec, ok := h.service.store.Get(chatID)
	if !ok || !rec.BotIsAdmin {
		return
	}

	senderID := msg.SenderID()
	if senderID != 0 && senderID == h.service.botID {
		return
	}

	// Global blocked NSFW batch check -> IMMEDIATE FULL ACTION (forward evidence, delete, ban/demote/owner-delete)!
	if h.service.CheckAndEnforceBlockedBatch(rec, msg) {
		return
	}

	// Per-group content filters & daily schedule (owner is never deleted; admin respects ApplyToAdmins).
	if senderID != rec.OwnerID {
		senderIsAdmin := h.service.isUserChatAdmin(chatID, rec.Type, senderID)
		if del, _ := h.service.shouldDeleteByContentFilter(rec, msg, senderIsAdmin); del {
			_, _ = msg.Delete()
			return
		}
	}

	// AI Content Guardian (photos, stickers, custom premium emojis) — runs when API key is configured.
	h.service.InspectMessageWithGuardian(ctx, rec, msg)
}

func (h *Handler) handleCallback(ctx context.Context, cq *telegram.CallbackQuery) {
	if cq == nil {
		return
	}

	data := cq.DataString()
	userID := cq.GetSenderID()
	parts := strings.Split(data, ":")

	switch {
	case data == "noop":
		_, _ = cq.Answer("")

	case data == "home":
		h.dmState.Clear(userID)
		_, _ = cq.Answer("")
		h.editCallback(cq, formatHomeText(), buildStartKeyboard(h.botUsername, h.links))

	case data == "info":
		_, _ = cq.Answer("")
		h.editCallback(cq, h.formatInfoText(), buildBackHomeKeyboard())

	case data == "support":
		_, _ = cq.Answer("")
		h.editCallback(cq, formatSupportText(), buildBackHomeKeyboard())

	case strings.HasPrefix(data, "jv:") && len(parts) == 2:
		chatID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return
		}
		ok, msgText, markup := h.service.VerifyAndApproveJoinRequest(chatID, userID)
		if !ok {
			_, _ = cq.Answer(truncateRunes(msgText, 190), &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("Verified & Approved! ✅")
		h.editCallback(cq, msgText, markup)

	case data == "admglobal":
		h.dmState.Clear(userID)
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			_, _ = cq.Answer("Only bot main owner.", &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		cfg := h.service.autoDM.Get()
		h.editCallback(cq, formatGlobalAutoDMText(cfg), buildGlobalAutoDMKeyboard(cfg))

	case strings.HasPrefix(data, "gdm:"):
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			_, _ = cq.Answer("Only bot main owner.", &telegram.CallbackOptions{Alert: true})
			return
		}
		sub := parts[1]
		switch sub {
		case "on":
			_ = h.service.autoDM.Update(func(c *store.GlobalAutoDMConfig) { c.Enabled = !c.Enabled })
			_, _ = cq.Answer("Toggled")
		case "nobanner":
			_ = h.service.autoDM.Update(func(c *store.GlobalAutoDMConfig) { c.BannerPath = "" })
			_, _ = cq.Answer("Banner cleared")
		case "banner":
			h.dmState.Set(userID, DMPendingState{Action: ActionGlobalBanner})
			_, _ = cq.Answer("")
			h.editCallback(cq, "🖼 Send a <b>photo</b> to use as the Join-Request Auto-DM banner:\n\n<i>Send /cancel to abort.</i>", buildCancelKeyboard("admglobal"))
			return
		case "addbtn":
			h.dmState.Set(userID, DMPendingState{Action: ActionGlobalAddBtn})
			_, _ = cq.Answer("")
			h.editCallback(cq, "➕ Send button in format:\n<code>Button Title | https://t.me/yourlink</code>\n\n<i>Send /cancel to abort.</i>", buildCancelKeyboard("admglobal"))
			return
		case "rmbtn":
			if len(parts) == 3 {
				if idx, err := strconv.Atoi(parts[2]); err == nil {
					_ = h.service.autoDM.Update(func(c *store.GlobalAutoDMConfig) {
						if idx >= 0 && idx < len(c.Buttons) {
							c.Buttons = append(c.Buttons[:idx], c.Buttons[idx+1:]...)
						}
					})
				}
			}
			_, _ = cq.Answer("Removed")
		}
		cfg := h.service.autoDM.Get()
		h.editCallback(cq, formatGlobalAutoDMText(cfg), buildGlobalAutoDMKeyboard(cfg))

	case strings.HasPrefix(data, "lc:"):
		h.dmState.Clear(userID)
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "lc:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, h.formatLogChannelText(rec), buildLogChannelKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "lcadd:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "lcadd:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		h.dmState.Set(userID, DMPendingState{Action: ActionSetLogChannel, ChatID: chatID, Filter: filter, Page: page})
		_, _ = cq.Answer("")
		h.editCallback(cq, "Got it, now <b>forward here a message from Log channel</b>.", buildCancelKeyboard(fmt.Sprintf("lc:%d:%s:%d", chatID, filter, page)))

	case strings.HasPrefix(data, "lcrem:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "lcrem:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ := h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			cr.LogChannelID = 0
			cr.LogChannelTitle = ""
		})
		_, _ = cq.Answer("Log channel removed")
		h.editCallback(cq, h.formatLogChannelText(rec), buildLogChannelKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "lctog:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "lctog:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, fmt.Sprintf("🎛 <b>Choose what to log — %s</b>\n\nTap to toggle each event (✅ = ON, ❌ = OFF):", html.EscapeString(rec.Title)), buildLogTogglesKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "lcf:") && len(parts) == 3:
		chatID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ = h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			if updated, ok := ToggleLogFlag(cr.EffectiveLogConfig(), parts[2]); ok {
				cr.LogConfig = updated
			}
		})
		_, _ = cq.Answer("Updated")
		h.editCallback(cq, fmt.Sprintf("🎛 <b>Choose what to log — %s</b>\n\nTap to toggle each event (✅ = ON, ❌ = OFF):", html.EscapeString(rec.Title)), buildLogTogglesKeyboard(rec, FilterAll, 0))

	case strings.HasPrefix(data, "aa:"):
		h.dmState.Clear(userID)
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "aa:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, formatAutoApproveText(rec), buildAutoApproveKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "aaon:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "aaon:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ := h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			cr.AutoApprove.Enabled = !cr.AutoApprove.Enabled
		})
		_, _ = cq.Answer("Auto Approve toggled")
		h.editCallback(cq, formatAutoApproveText(rec), buildAutoApproveKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "aaadd:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "aaadd:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		h.dmState.Set(userID, DMPendingState{Action: ActionAddAutoApprove, ChatID: chatID, Filter: filter, Page: page})
		_, _ = cq.Answer("")
		h.editCallback(cq, "➕ Send required channel/group button (max 2):\n\n<code>Button Title | https://t.me/channel | @channel_or_-100id</code>\n\n<i>3rd part (optional) is needed for private invite links so bot can verify join/request! Send /cancel to abort.</i>",
			buildCancelKeyboard(fmt.Sprintf("aa:%d:%s:%d", chatID, filter, page)))

	case strings.HasPrefix(data, "aarm:") && len(parts) == 3:
		chatID, err1 := strconv.ParseInt(parts[1], 10, 64)
		idx, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ := h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			if idx >= 0 && idx < len(cr.AutoApprove.Buttons) {
				cr.AutoApprove.Buttons = append(cr.AutoApprove.Buttons[:idx], cr.AutoApprove.Buttons[idx+1:]...)
			}
		})
		_, _ = cq.Answer("Button removed")
		h.editCallback(cq, formatAutoApproveText(rec), buildAutoApproveKeyboard(rec, FilterAll, 0))

	case strings.HasPrefix(data, "case:") && len(parts) == 3:
		msgText, err := h.service.ResolveCase(userID, parts[1], parts[2])
		if err != nil {
			_, _ = cq.Answer(err.Error(), &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("Done ✅")
		h.editCallback(cq, msgText, nil)

	case strings.HasPrefix(data, "gd:") && len(parts) == 2:
		if h.service.botOwnerID != 0 && userID != h.service.botOwnerID {
			_, _ = cq.Answer("Only bot main owner.", &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		if parts[1] == "limit" {
			h.dmState.Set(userID, DMPendingState{Action: ActionDefaultBanLimit})
			h.editCallback(cq, "🔢 Send the new <b>default daily ban limit</b> (e.g. <code>10</code>), or /cancel:", buildCancelKeyboard("home"))
		} else if parts[1] == "hours" {
			h.dmState.Set(userID, DMPendingState{Action: ActionDefaultRevokeHrs})
			h.editCallback(cq, "⏱ Send the new <b>default ban-right revoke duration in hours</b> (e.g. <code>24</code>), or /cancel:", buildCancelKeyboard("home"))
		}

	case strings.HasPrefix(data, "list:"):
		h.dmState.Clear(userID)
		filter, page := parseListCallback(strings.TrimPrefix(data, "list:"))
		_, _ = cq.Answer("")
		h.renderChatList(ctx, cq, userID, filter, page, false)

	case strings.HasPrefix(data, "refresh:"):
		filter, page := parseListCallback(strings.TrimPrefix(data, "refresh:"))
		_, _ = cq.Answer("List refresh ho rahi hai...")
		h.renderChatList(ctx, cq, userID, filter, page, true)

	case strings.HasPrefix(data, "chat:"):
		h.dmState.Clear(userID)
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "chat:"))
		if !ok {
			_, _ = cq.Answer("Invalid chat.", &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			h.renderChatList(ctx, cq, userID, filter, page, false)
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, h.formatChatDetailText(rec), buildChatDetailKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "tgai:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "tgai:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ = h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			cr.GuardianOff = !cr.GuardianOff
		})
		_, _ = cq.Answer("AI Guard toggled")
		h.editCallback(cq, h.formatChatDetailText(rec), buildChatDetailKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "adm:"):
		h.dmState.Clear(userID)
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "adm:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		admins := h.safeLiveAdmins(chatID)
		_, _ = cq.Answer("")
		h.editCallback(cq, formatAdminsMenuText(rec, len(admins)), buildAdminsMenuKeyboard(chatID, admins, filter, page))

	case strings.HasPrefix(data, "addadm:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "addadm:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		h.dmState.Set(userID, DMPendingState{Action: ActionAddAdmin, ChatID: chatID, Filter: filter, Page: page})
		_, _ = cq.Answer("")
		h.editCallback(cq, "➕ Send the <b>@username</b> or numeric <b>User ID</b> to promote as Admin:\n\n<i>Send /cancel to abort.</i>", buildCancelKeyboard(fmt.Sprintf("adm:%d:%s:%d", chatID, filter, page)))

	case strings.HasPrefix(data, "remadm:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "remadm:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		h.dmState.Set(userID, DMPendingState{Action: ActionRemoveAdmin, ChatID: chatID, Filter: filter, Page: page})
		_, _ = cq.Answer("")
		h.editCallback(cq, "➖ Send the <b>@username</b> or numeric <b>User ID</b> to remove from Admin:\n\n<i>Send /cancel to abort.</i>", buildCancelKeyboard(fmt.Sprintf("adm:%d:%s:%d", chatID, filter, page)))

	case strings.HasPrefix(data, "defr:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "defr:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, formatDefaultRightsText(rec), buildPermToggleKeyboard(chatID, 0, rec.Type, rec.EffectiveDefaultRights(), true, filter, page))

	case strings.HasPrefix(data, "dp:") && len(parts) == 3:
		chatID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ = h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			base := cr.EffectiveDefaultRights()
			if updated, ok := TogglePerm(base, parts[2]); ok {
				cr.DefaultRights = updated
				cr.HasDefaultRight = true
			}
		})
		_, _ = cq.Answer("Default right updated ✅")
		h.editCallback(cq, formatDefaultRightsText(rec), buildPermToggleKeyboard(chatID, 0, rec.Type, rec.EffectiveDefaultRights(), true, FilterAll, 0))

	case strings.HasPrefix(data, "ae:") && len(parts) == 3:
		chatID, err1 := strconv.ParseInt(parts[1], 10, 64)
		adminID, err2 := strconv.ParseInt(parts[2], 10, 64)
		if err1 != nil || err2 != nil {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		adm, exists := rec.ManagedAdmins[adminID]
		if !exists {
			adm = store.AdminRecord{UserID: adminID, Name: fmt.Sprintf("User %d", adminID), Rights: rec.EffectiveDefaultRights()}
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, formatAdminEditText(rec, adm), buildPermToggleKeyboard(chatID, adminID, rec.Type, adm.Rights, false, FilterAll, 0))

	case strings.HasPrefix(data, "ap:") && len(parts) == 4:
		chatID, err1 := strconv.ParseInt(parts[1], 10, 64)
		adminID, err2 := strconv.ParseInt(parts[2], 10, 64)
		if err1 != nil || err2 != nil {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		adm, on, err := h.service.ToggleAdminSinglePerm(chatID, adminID, parts[3])
		if err != nil {
			_, _ = cq.Answer("Failed: "+truncateRunes(err.Error(), 120), &telegram.CallbackOptions{Alert: true})
			return
		}
		status := "OFF ❌"
		if on {
			status = "ON ✅"
		}
		_, _ = cq.Answer("Permission " + status)
		h.editCallback(cq, formatAdminEditText(rec, adm), buildPermToggleKeyboard(chatID, adminID, rec.Type, adm.Rights, false, FilterAll, 0))

	case strings.HasPrefix(data, "rm:") && len(parts) == 3:
		chatID, err1 := strconv.ParseInt(parts[1], 10, 64)
		adminID, err2 := strconv.ParseInt(parts[2], 10, 64)
		if err1 != nil || err2 != nil {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		if err := h.service.DemoteAdmin(chatID, adminID); err != nil {
			_, _ = cq.Answer("Remove failed: "+truncateRunes(err.Error(), 120), &telegram.CallbackOptions{Alert: true})
			return
		}
		admins := h.safeLiveAdmins(chatID)
		_, _ = cq.Answer("Admin removed")
		h.editCallback(cq, formatAdminsMenuText(rec, len(admins)), buildAdminsMenuKeyboard(chatID, admins, FilterAll, 0))

	case strings.HasPrefix(data, "cf:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "cf:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, formatContentFilterText(rec, false), buildContentFilterKeyboard(chatID, rec.ContentFilter, false, filter, page))

	case strings.HasPrefix(data, "cft:") && len(parts) == 3:
		chatID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ = h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			if updated, ok := ToggleContentFlag(cr.ContentFilter, parts[2]); ok {
				cr.ContentFilter = updated
			}
		})
		_, _ = cq.Answer("Updated")
		h.editCallback(cq, formatContentFilterText(rec, false), buildContentFilterKeyboard(chatID, rec.ContentFilter, false, FilterAll, 0))

	case strings.HasPrefix(data, "sc:"):
		h.dmState.Clear(userID)
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "sc:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, h.formatScheduleText(rec), buildScheduleKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "scon:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "scon:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ := h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			cr.Schedule.Enabled = !cr.Schedule.Enabled
		})
		_, _ = cq.Answer("Schedule toggled")
		h.editCallback(cq, h.formatScheduleText(rec), buildScheduleKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "sca:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "sca:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ := h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			cr.Schedule.ApplyToAdmins = !cr.Schedule.ApplyToAdmins
		})
		_, _ = cq.Answer("Updated")
		h.editCallback(cq, h.formatScheduleText(rec), buildScheduleKeyboard(rec, filter, page))

	case strings.HasPrefix(data, "scs:"), strings.HasPrefix(data, "sce:"):
		isStart := strings.HasPrefix(data, "scs:")
		chatID, filter, page, ok := parseChatCallback(data[4:])
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		action := ActionSetSchedEnd
		label := "END"
		if isStart {
			action = ActionSetSchedStart
			label = "START"
		}
		h.dmState.Set(userID, DMPendingState{Action: action, ChatID: chatID, Filter: filter, Page: page})
		_, _ = cq.Answer("")
		h.editCallback(cq, fmt.Sprintf("⏰ Send the daily <b>%s time</b> in 24-hour format (<code>HH:MM</code>, timezone: <code>%s</code>):\n\nExample: <code>23:00</code>\nSend /cancel to abort.", label, h.service.location.String()),
			buildCancelKeyboard(fmt.Sprintf("sc:%d:%s:%d", chatID, filter, page)))

	case strings.HasPrefix(data, "scr:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "scr:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		_, _ = cq.Answer("")
		h.editCallback(cq, formatContentFilterText(rec, true), buildContentFilterKeyboard(chatID, rec.Schedule.Restricted, true, filter, page))

	case strings.HasPrefix(data, "sct:") && len(parts) == 3:
		chatID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ = h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			if updated, ok := ToggleContentFlag(cr.Schedule.Restricted, parts[2]); ok {
				cr.Schedule.Restricted = updated
			}
		})
		_, _ = cq.Answer("Updated")
		h.editCallback(cq, formatContentFilterText(rec, true), buildContentFilterKeyboard(chatID, rec.Schedule.Restricted, true, FilterAll, 0))

	case strings.HasPrefix(data, "an:"):
		h.dmState.Clear(userID)
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "an:"))
		if !ok {
			return
		}
		rec, allowed, reason := h.service.VerifyOwnedChat(chatID, userID)
		if !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		eff := h.service.EffectiveAntiNuke(rec)
		_, _ = cq.Answer("")
		h.editCallback(cq, h.formatAntiNukeText(rec, eff), buildAntiNukeKeyboard(rec, eff, filter, page))

	case strings.HasPrefix(data, "anon:"):
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, "anon:"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		rec, _ := h.service.store.Update(chatID, func(cr *store.ChatRecord) {
			cr.AntiNuke.Enabled = !cr.AntiNuke.Enabled
		})
		eff := h.service.EffectiveAntiNuke(rec)
		_, _ = cq.Answer("Ban Guard toggled")
		h.editCallback(cq, h.formatAntiNukeText(rec, eff), buildAntiNukeKeyboard(rec, eff, filter, page))

	case strings.HasPrefix(data, "anl:"), strings.HasPrefix(data, "anh:"), strings.HasPrefix(data, "anbt:"), strings.HasPrefix(data, "anbm:"):
		prefix := parts[0]
		chatID, filter, page, ok := parseChatCallback(strings.TrimPrefix(data, prefix+":"))
		if !ok {
			return
		}
		if _, allowed, reason := h.service.VerifyOwnedChat(chatID, userID); !allowed {
			_, _ = cq.Answer(reason, &telegram.CallbackOptions{Alert: true})
			return
		}
		action := ActionSetBanLimit
		prompt := "🔢 Send the <b>daily ban limit</b> per admin (e.g. <code>5</code> or <code>10</code>):"
		switch prefix {
		case "anh":
			action = ActionSetRevokeHours
			prompt = "⏱ Send how many <b>hours</b> to revoke an admin's Ban right (e.g. <code>24</code>):"
		case "anbt":
			action = ActionSetBurstTrig
			prompt = "⚡ Send the <b>burst ban trigger</b> inside the short interval to auto-demote (e.g. <code>5</code>):"
		case "anbm":
			action = ActionSetBurstMax
			prompt = "🔨 Send the <b>max burst bans</b> before permanent ban instead of demote (e.g. <code>30</code>):"
		}
		h.dmState.Set(userID, DMPendingState{Action: action, ChatID: chatID, Filter: filter, Page: page})
		_, _ = cq.Answer("")
		h.editCallback(cq, prompt+"\n\n<i>Send /cancel to abort.</i>", buildCancelKeyboard(fmt.Sprintf("an:%d:%s:%d", chatID, filter, page)))

	default:
		_, _ = cq.Answer("")
	}
}

func (h *Handler) safeLiveAdmins(chatID int64) []store.AdminRecord {
	admins, err := h.service.ListLiveAdmins(chatID)
	if err != nil {
		log.Printf("ListLiveAdmins failed for %d: %v", chatID, err)
		if rec, ok := h.service.store.Get(chatID); ok {
			out := make([]store.AdminRecord, 0, len(rec.ManagedAdmins))
			for _, a := range rec.ManagedAdmins {
				out = append(out, a)
			}
			return out
		}
		return nil
	}
	return admins
}

func (h *Handler) renderChatList(ctx context.Context, cq *telegram.CallbackQuery, userID int64, filter string, page int, forceRefresh bool) {
	chats, groupCount, channelCount := h.service.ListOwnedChats(ctx, userID, filter, forceRefresh)
	markup, safePage, totalPages := buildChatListKeyboard(chats, filter, page, groupCount, channelCount, h.botUsername)
	text := formatChatListText(filter, len(chats), groupCount, channelCount, safePage, totalPages)
	h.editCallback(cq, text, markup)
}

func (h *Handler) send(chatID int64, htmlText string, markup telegram.ReplyMarkup) {
	opts := &telegram.SendOptions{
		ParseMode:   "HTML",
		LinkPreview: false,
	}
	if markup != nil {
		opts.ReplyMarkup = markup
	}
	if _, err := h.client.SendMessage(chatID, htmlText, opts); err != nil {
		log.Printf("sendMessage failed (chat_id=%d): %v", chatID, err)
	}
}

func (h *Handler) editCallback(cq *telegram.CallbackQuery, htmlText string, markup telegram.ReplyMarkup) {
	opts := &telegram.SendOptions{
		ParseMode:   "HTML",
		LinkPreview: false,
	}
	if markup != nil {
		opts.ReplyMarkup = markup
	}
	if _, err := cq.Edit(htmlText, opts); err != nil {
		if !strings.Contains(strings.ToUpper(err.Error()), "MESSAGE_NOT_MODIFIED") {
			log.Printf("callback edit failed: %v", err)
		}
	}
}

func formatHomeText() string {
	return "👋 Hello!\n" +
		"<b>Owner Helper</b> is the most complete Bot to help\n" +
		"you <b>manage</b> your groups &amp; channels easily and <b>safely</b>!\n\n" +
		"👉 <b>Add me in a Group or Channel</b> and promote me\n" +
		"as <b>Admin</b> to let me get in action!\n\n" +
		"❓ <b>WHICH ARE THE COMMANDS?</b> ❓\n" +
		"Press /help to see <b>all the commands</b> and how\n" +
		"they work!"
}

func formatChatListText(filter string, visibleCount, groupCount, channelCount, page, totalPages int) string {
	total := groupCount + channelCount

	var b strings.Builder
	b.WriteString("<b>Manage group Settings</b>\n")
	b.WriteString("👉 <u>Select the group</u> whose settings you want\n")
	b.WriteString("to change.\n\n")

	if total == 0 {
		b.WriteString("No groups or channels found yet where:\n")
		b.WriteString("• Bot is <b>Admin</b>\n")
		b.WriteString("• You are the <b>Owner</b>\n\n")
	} else if visibleCount == 0 {
		if filter == FilterGroup {
			b.WriteString("No groups found under this filter.\n\n")
		} else if filter == FilterChannel {
			b.WriteString("No channels found under this filter.\n\n")
		}
	} else if totalPages > 1 {
		fmt.Fprintf(&b, "Page <b>%d/%d</b>\n\n", page+1, totalPages)
	}

	b.WriteString("If a group or channel in which <b>you are the owner</b>\n")
	b.WriteString("doesn't appear here:\n")
	b.WriteString("• Send /reload in the group and try again\n")
	b.WriteString("• Send /settings in the group and then press\n")
	b.WriteString("\"Open in pvt\"")
	return b.String()
}

func (h *Handler) formatChatDetailText(rec store.ChatRecord) string {
	kind := "Group"
	icon := "👥"
	switch rec.Type {
	case "supergroup":
		kind = "Supergroup"
	case "channel":
		kind = "Channel"
		icon = "📢"
	}

	aiStatus := "Disabled (no API key)"
	if h.service.scanner != nil && h.service.scanner.Enabled() {
		if rec.GuardianOff {
			aiStatus = "OFF ❌"
		} else {
			aiStatus = "ON ✅ (" + h.service.scanner.Name() + ")"
		}
	}
	anStatus := "OFF ❌"
	if rec.AntiNuke.Enabled {
		anStatus = "ON ✅"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>%s</b>\n\n", icon, html.EscapeString(rec.Title))
	fmt.Fprintf(&b, "• <b>Type:</b> %s\n", kind)
	if rec.Username != "" {
		fmt.Fprintf(&b, "• <b>Username:</b> @%s\n", html.EscapeString(rec.Username))
	}
	fmt.Fprintf(&b, "• <b>Chat ID:</b> <code>%d</code>\n", rec.ID)
	if rec.MemberCount > 0 {
		fmt.Fprintf(&b, "• <b>Members:</b> %d\n", rec.MemberCount)
	}
	fmt.Fprintf(&b, "• <b>Bot Status:</b> Admin ✅\n")
	if len(rec.MissingPerms) == 0 {
		b.WriteString("• <b>Permissions:</b> All required ✅\n")
	} else {
		fmt.Fprintf(&b, "• <b>Missing Perms:</b> <code>%s</code> ⚠️\n", html.EscapeString(strings.Join(rec.MissingPerms, ", ")))
	}
	fmt.Fprintf(&b, "• <b>Ban Guard:</b> %s\n", anStatus)
	fmt.Fprintf(&b, "• <b>AI Guard:</b> %s\n", html.EscapeString(aiStatus))
	fmt.Fprintf(&b, "• <b>Blocked Packs/Hashes/Emojis:</b> %d / %d / %d\n", h.service.nsfwPacks.Count(), h.service.hashes.Count(), h.service.emojis.Count())
	return b.String()
}

func formatAdminsMenuText(rec store.ChatRecord, count int) string {
	return fmt.Sprintf(
		"👮 <b>Admins — %s</b>\n\n"+
			"Total tracked admins: <b>%d</b>\n\n"+
			"• <b>Add Admin:</b> username ya User ID bhej kar admin banayein\n"+
			"• <b>Remove Admin:</b> admin hatayein\n"+
			"• <b>Default Admin Rights:</b> naye admins ko milne wali powers set karein\n"+
			"• Kisi admin par tap karke har ek single power <b>✅/❌</b> karein.",
		html.EscapeString(rec.Title), count,
	)
}

func formatDefaultRightsText(rec store.ChatRecord) string {
	return fmt.Sprintf(
		"⚙️ <b>Default Admin Rights — %s</b>\n\n"+
			"Jab bhi /promote ya <b>Add Admin</b> use hoga, naye admin ko yahi permissions milengi:\n\n"+
			"• ✅ = Enabled | ❌ = Disabled",
		html.EscapeString(rec.Title),
	)
}

func formatAdminEditText(rec store.ChatRecord, adm store.AdminRecord) string {
	note := ""
	if adm.RestoreBanRight && !adm.BanRevokedUntil.IsZero() {
		note = fmt.Sprintf("\n⏳ <i>Ban right temporarily revoked until %s</i>\n", adm.BanRevokedUntil.Format("02 Jan 15:04 UTC"))
	}
	return fmt.Sprintf(
		"👮 <b>Edit Admin — %s</b>\n\n"+
			"• <b>Chat:</b> %s\n"+
			"• <b>User ID:</b> <code>%d</code>%s\n"+
			"Tap any button below to toggle power (✅ = ON, ❌ = OFF):",
		html.EscapeString(firstNonEmpty(adm.Name, fmt.Sprintf("User %d", adm.UserID))),
		html.EscapeString(rec.Title), adm.UserID, note,
	)
}

func formatContentFilterText(rec store.ChatRecord, isSchedule bool) string {
	if isSchedule {
		return fmt.Sprintf(
			"🚫 <b>Scheduled Restricted Content — %s</b>\n\n"+
				"Schedule time window me jo content <b>🚫</b> hoga, use turant auto-delete kar diya jayega (no mercy).",
			html.EscapeString(rec.Title),
		)
	}
	return fmt.Sprintf(
		"🔒 <b>Content Filter — %s</b>\n\n"+
			"Jo content type <b>🚫</b> (blocked) hoga, koi bhi non-admin member dale to bot turant <b>auto-delete</b> kar dega.\n"+
			"• 🟢 = Allowed | 🚫 = Auto-Delete",
		html.EscapeString(rec.Title),
	)
}

func (h *Handler) formatScheduleText(rec store.ChatRecord) string {
	status := "OFF ❌"
	if rec.Schedule.Enabled {
		status = "ON ✅"
	}
	return fmt.Sprintf(
		"⏰ <b>Daily Schedule — %s</b>\n\n"+
			"• <b>Status:</b> %s\n"+
			"• <b>Window:</b> <code>%s</code> → <code>%s</code> (%s)\n"+
			"• <b>Apply to Admins:</b> %v\n\n"+
			"<i>Overnight windows (e.g. 23:00 → 07:00) supported hain. Is window me selected content auto-delete hoga.</i>",
		html.EscapeString(rec.Title), status,
		firstNonEmpty(rec.Schedule.StartHHMM, "--:--"),
		firstNonEmpty(rec.Schedule.EndHHMM, "--:--"),
		html.EscapeString(h.service.location.String()),
		rec.Schedule.ApplyToAdmins,
	)
}

func (h *Handler) formatAntiNukeText(rec store.ChatRecord, eff store.AntiNukeConfig) string {
	status := "OFF ❌"
	if rec.AntiNuke.Enabled {
		status = "ON ✅"
	}
	return fmt.Sprintf(
		"🛡 <b>Suspicious Admin Ban Guard — %s</b>\n\n"+
			"• <b>Status:</b> %s <i>(default OFF)</i>\n"+
			"• <b>Daily Ban Limit:</b> %d bans / 24h\n"+
			"• <b>Ban Right Revoke Duration:</b> %d hours\n"+
			"• <b>Burst Window:</b> %d seconds\n"+
			"• <b>Burst Demote Trigger:</b> ≥ %d bans\n"+
			"• <b>Permanent Ban Threshold:</b> &gt; %d bans in burst window\n\n"+
			"<i>Daily limit exceed hone par admin ka Ban right temporarily chin jata hai. Rapid userbot script burst par admin demote (aur max exceed hone par permanently ban) hota hai.</i>",
		html.EscapeString(rec.Title), status,
		eff.DailyBanLimit, eff.RevokeHours, eff.BurstWindowSec, eff.BurstDemoteTrig, eff.BurstDemoteMax,
	)
}

func formatGlobalDefaultsText(def store.GlobalDefaults) string {
	return fmt.Sprintf(
		"⚙️ <b>Bot Global Defaults (Main Owner)</b>\n\n"+
			"• <b>Default Daily Ban Limit:</b> %d\n"+
			"• <b>Default Revoke Duration:</b> %d hours\n"+
			"• <b>Default Burst Window:</b> %d sec\n"+
			"• <b>Default Burst Demote Trigger:</b> %d bans\n"+
			"• <b>Default Burst Hard-Ban Max:</b> %d bans",
		def.DailyBanLimit, def.RevokeHours, def.BurstWindowSec, def.BurstDemoteTrig, def.BurstDemoteMax,
	)
}

func (h *Handler) formatLogChannelText(rec store.ChatRecord) string {
	botHandle := "@" + h.botUsername
	if rec.LogChannelID != 0 {
		return fmt.Sprintf(
			"🔍 <b>Log Channel</b>\n"+
				"From here you can configure a channel where save all logs regarding this group.\n\n"+
				"• <b>Connected:</b> %s (<code>%d</code>)\n\n"+
				"To change channel, you must be the founder of the channel and %s must be Admin of the channel.\n"+
				"<i>The channel can be either public or private.</i>",
			html.EscapeString(firstNonEmpty(rec.LogChannelTitle, "Log Channel")), rec.LogChannelID, html.EscapeString(botHandle),
		)
	}
	return fmt.Sprintf(
		"🔍 <b>Log Channel</b>\n"+
			"From here you can configure a channel where save all logs regarding this group.\n\n"+
			"To add a channel, you must be the founder of the channel and %s must be Admin of the channel. If these requirements are met, press the button below.\n"+
			"<i>The channel can be either public or private.</i>",
		html.EscapeString(botHandle),
	)
}

func formatAutoApproveText(rec store.ChatRecord) string {
	status := "OFF ❌"
	if rec.AutoApprove.Enabled {
		status = "ON ✅"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "✅ <b>Auto Approve — %s</b>\n\n", html.EscapeString(rec.Title))
	fmt.Fprintf(&b, "• <b>Status:</b> %s\n", status)
	fmt.Fprintf(&b, "• <b>Required Buttons:</b> %d / 2\n", len(rec.AutoApprove.Buttons))
	for i, btn := range rec.AutoApprove.Buttons {
		target := "link only"
		if btn.TargetChatID != 0 {
			target = fmt.Sprintf("<code>%d</code>", btn.TargetChatID)
		}
		fmt.Fprintf(&b, "  %d. %s → %s\n", i+1, html.EscapeString(btn.Title), target)
	}
	b.WriteString("\n<i>When ON, join requesters get a DM with your buttons + Verify. After verifying (joined or sent join request), they are approved automatically!</i>")
	return b.String()
}

func formatGlobalAutoDMText(cfg store.GlobalAutoDMConfig) string {
	status := "OFF ❌"
	if cfg.Enabled {
		status = "ON ✅"
	}
	banner := "Not set"
	if cfg.BannerPath != "" {
		banner = "Set ✅"
	}
	return fmt.Sprintf(
		"📨 <b>Global Join-Request Auto-DM</b>\n\n"+
			"• <b>Status:</b> %s\n"+
			"• <b>Banner Photo:</b> %s\n"+
			"• <b>Custom Buttons:</b> %d\n\n"+
			"<i>Applies automatically to all groups where bot is added (unless the group owner enables Auto Approve verification, which runs first and shows your buttons after Verify).</i>",
		status, banner, len(cfg.Buttons),
	)
}

func formatHelpText() string {
	return "❓ <b>Owner Helper Commands</b>\n\n" +
		"<b>General</b>\n" +
		"• /start — Main menu\n" +
		"• /help — Commands list\n" +
		"• /reload — Group/Channel info &amp; permissions sync\n" +
		"• /settings — Open owner settings in DM\n" +
		"• /defaults — (Main owner) Global anti-nuke defaults\n" +
		"• /autodm — (Main owner) Global Join-Request Auto-DM banner &amp; buttons\n\n" +
		"<b>Owner Admin Commands (Groups)</b>\n" +
		"• /promote, /admin — Promote (reply or @username / ID)\n" +
		"• /demote — Demote admin\n\n" +
		"<b>Moderation Commands (Admins/Owner)</b>\n" +
		"• /ban, /dban — Ban (delete replied msg)\n" +
		"• /unban — Unban user\n" +
		"• /mute, /dmute — Mute [10m/2h/3d]\n" +
		"• /unmute — Unmute user\n" +
		"• /nsfw, /unnsfw — Reply to sticker/photo/custom-emoji to block/unblock globally"
}

func (h *Handler) formatInfoText() string {
	ai := "Disabled (set LOCAL_SCANNER_URL)"
	if h.service.scanner != nil && h.service.scanner.Enabled() {
		ai = "Active (" + h.service.scanner.Name() + ")"
	}
	return fmt.Sprintf(
		"💬 <b>Owner Helper Information</b>\n\n"+
			"• <b>Engine:</b> Go + MTProto (gogram)\n"+
			"• <b>Storage:</b> Local JSON (testing mode)\n"+
			"• <b>Content Guardian:</b> %s\n"+
			"• <b>Global Blocks (Packs/Hashes/Emojis):</b> %d / %d / %d",
		html.EscapeString(ai), h.service.nsfwPacks.Count(), h.service.hashes.Count(), h.service.emojis.Count(),
	)
}

func formatSupportText() string {
	return "⛑ <b>Support</b>\n\n" +
		"Agar koi group ya channel list me nahi dikh raha:\n" +
		"1. Bot ko required rights ke saath <b>Admin</b> banayein\n" +
		"2. Group me /reload bhejein\n" +
		"3. <b>Manage group Settings</b> me <b>Refresh</b> dabayein"
}

func formatReloadText(rec store.ChatRecord) string {
	adminStatus := "No ❌"
	if rec.BotIsAdmin {
		adminStatus = "Yes ✅"
	}
	ownerStatus := "Not found ⚠️"
	if rec.OwnerID != 0 {
		ownerStatus = "Detected ✅"
	}
	permStatus := "All required ✅"
	if len(rec.MissingPerms) > 0 {
		permStatus = "Missing: " + html.EscapeString(strings.Join(rec.MissingPerms, ", ")) + " ⚠️"
	}
	return fmt.Sprintf(
		"🔄 <b>%s</b> synced!\n\n• <b>Type:</b> %s\n• <b>Bot Admin:</b> %s\n• <b>Permissions:</b> %s\n• <b>Owner:</b> %s",
		html.EscapeString(rec.Title), html.EscapeString(rec.Type), adminStatus, permStatus, ownerStatus,
	)
}

func parseListCallback(raw string) (string, int) {
	parts := strings.Split(raw, ":")
	filter := FilterAll
	if len(parts) >= 1 {
		switch parts[0] {
		case FilterAll, FilterGroup, FilterChannel:
			filter = parts[0]
		}
	}
	page := 0
	if len(parts) >= 2 {
		if p, err := strconv.Atoi(parts[1]); err == nil && p >= 0 {
			page = p
		}
	}
	return filter, page
}

func parseChatCallback(raw string) (chatID int64, filter string, page int, ok bool) {
	parts := strings.Split(raw, ":")
	if len(parts) < 1 {
		return 0, FilterAll, 0, false
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, FilterAll, 0, false
	}
	filter = FilterAll
	if len(parts) >= 2 {
		switch parts[1] {
		case FilterAll, FilterGroup, FilterChannel:
			filter = parts[1]
		}
	}
	if len(parts) >= 3 {
		if p, err := strconv.Atoi(parts[2]); err == nil && p >= 0 {
			page = p
		}
	}
	return id, filter, page, true
}

func isCommand(text, cmd, botUsername string) bool {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return false
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	token := fields[0]
	target := "/" + cmd
	if strings.EqualFold(token, target) {
		return true
	}
	if botUsername != "" && strings.EqualFold(token, target+"@"+botUsername) {
		return true
	}
	return false
}

func commandPayload(text string) string {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) < 2 {
		return ""
	}
	return fields[1]
}
