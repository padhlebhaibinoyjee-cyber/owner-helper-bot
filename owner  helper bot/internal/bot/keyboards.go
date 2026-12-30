package bot

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/store"
)

const (
	itemsPerPage  = 8
	maxTitleRunes = 60
)

// MenuLinks holds optional URL buttons shown on the /start menu.
type MenuLinks struct {
	GroupURL   string
	ChannelURL string
	SupportURL string
}

func buildStartKeyboard(botUsername string, links MenuLinks) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()

	if botUsername != "" {
		kb.AddRow(
			telegram.Button.URL(
				"➕ Add me to a Group ➕",
				fmt.Sprintf("https://t.me/%s?startgroup=true&admin=change_info+delete_messages+restrict_members+invite_users+pin_messages+manage_video_chats+promote_members", botUsername),
			),
		)
		kb.AddRow(
			telegram.Button.URL(
				"➕ Add me to a Channel ➕",
				fmt.Sprintf("https://t.me/%s?startchannel=true&admin=change_info+post_messages+edit_messages+delete_messages+invite_users+promote_members", botUsername),
			),
		)
	}

	kb.AddRow(
		telegram.Button.Data("⚙️ Manage group Settings ✍️", "list:"+FilterAll+":0"),
	)

	var community []telegram.KeyboardButton
	if links.GroupURL != "" {
		community = append(community, telegram.Button.URL("👥 Group", links.GroupURL))
	}
	if links.ChannelURL != "" {
		community = append(community, telegram.Button.URL("Channel 📢", links.ChannelURL))
	}
	if len(community) > 0 {
		kb.AddRow(community...)
	}

	var supportBtn telegram.KeyboardButton
	if links.SupportURL != "" {
		supportBtn = telegram.Button.URL("⛑ Support", links.SupportURL)
	} else {
		supportBtn = telegram.Button.Data("⛑ Support", "support")
	}
	kb.AddRow(supportBtn, telegram.Button.Data("Information 💬", "info"))
	kb.AddRow(telegram.Button.URL("👨‍💻 DEVELOPER", "https://t.me/AmourVex"))

	return kb.Build()
}

func buildBackHomeKeyboard() telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	kb.AddRow(telegram.Button.Data("⬅️ Back", "home"))
	return kb.Build()
}

func buildCancelKeyboard(backCB string) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	kb.AddRow(telegram.Button.Data("❌ Cancel", backCB))
	return kb.Build()
}

func buildChatListKeyboard(chats []store.ChatRecord, filter string, page int, groupCount, channelCount int, botUsername string) (telegram.ReplyMarkup, int, int) {
	total := len(chats)
	totalPages := 1
	if total > 0 {
		totalPages = (total + itemsPerPage - 1) / itemsPerPage
	}
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}

	start := page * itemsPerPage
	end := start + itemsPerPage
	if end > total {
		end = total
	}

	kb := telegram.NewKeyboard()

	if (groupCount > 0 && channelCount > 0) || filter != FilterAll {
		kb.AddRow(
			telegram.Button.Data(filterLabel("All", filter == FilterAll, groupCount+channelCount), "list:"+FilterAll+":0"),
			telegram.Button.Data(filterLabel("Groups", filter == FilterGroup, groupCount), "list:"+FilterGroup+":0"),
			telegram.Button.Data(filterLabel("Channels", filter == FilterChannel, channelCount), "list:"+FilterChannel+":0"),
		)
	}

	for _, ch := range chats[start:end] {
		icon := "👥"
		if ch.IsChannel() {
			icon = "📢"
		}
		label := fmt.Sprintf("%s %s", icon, truncateRunes(ch.Title, maxTitleRunes))
		if len(ch.MissingPerms) > 0 {
			label = "⚠️ " + truncateRunes(ch.Title, maxTitleRunes-2)
		}
		kb.AddRow(
			telegram.Button.Data(label, fmt.Sprintf("chat:%d:%s:%d", ch.ID, filter, page)),
		)
	}

	if totalPages > 1 {
		var nav []telegram.KeyboardButton
		if page > 0 {
			nav = append(nav, telegram.Button.Data("◀️ Prev", fmt.Sprintf("list:%s:%d", filter, page-1)))
		}
		nav = append(nav, telegram.Button.Data(fmt.Sprintf("%d / %d", page+1, totalPages), "noop"))
		if page < totalPages-1 {
			nav = append(nav, telegram.Button.Data("Next ▶️", fmt.Sprintf("list:%s:%d", filter, page+1)))
		}
		kb.AddRow(nav...)
	}

	if total == 0 && botUsername != "" {
		kb.AddRow(
			telegram.Button.URL("➕ Add to Group", fmt.Sprintf("https://t.me/%s?startgroup=true", botUsername)),
			telegram.Button.URL("➕ Add to Channel", fmt.Sprintf("https://t.me/%s?startchannel=true", botUsername)),
		)
	}

	kb.AddRow(
		telegram.Button.Data("🔄 Refresh", fmt.Sprintf("refresh:%s:%d", filter, page)),
		telegram.Button.Data("⬅️ Back", "home"),
	)

	return kb.Build(), page, totalPages
}

func buildChatDetailKeyboard(rec store.ChatRecord, filter string, page int) telegram.ReplyMarkup {
	id := rec.ID
	kb := telegram.NewKeyboard()

	kb.AddRow(
		telegram.Button.Data("👮 Admins", fmt.Sprintf("adm:%d:%s:%d", id, filter, page)),
		telegram.Button.Data("🛡 Ban Guard", fmt.Sprintf("an:%d:%s:%d", id, filter, page)),
	)
	kb.AddRow(
		telegram.Button.Data("🔒 Content Filter", fmt.Sprintf("cf:%d:%s:%d", id, filter, page)),
		telegram.Button.Data("⏰ Schedule", fmt.Sprintf("sc:%d:%s:%d", id, filter, page)),
	)
	kb.AddRow(
		telegram.Button.Data("🔍 Log Channel", fmt.Sprintf("lc:%d:%s:%d", id, filter, page)),
		telegram.Button.Data("✅ Auto Approve", fmt.Sprintf("aa:%d:%s:%d", id, filter, page)),
	)
	aiLabel := "🤖 AI Guard: ON ✅"
	if rec.GuardianOff {
		aiLabel = "🤖 AI Guard: OFF ❌"
	}
	kb.AddRow(
		telegram.Button.Data(aiLabel, fmt.Sprintf("tgai:%d:%s:%d", id, filter, page)),
		telegram.Button.Data("🔄 Refresh Info", fmt.Sprintf("chat:%d:%s:%d", id, filter, page)),
	)
	kb.AddRow(
		telegram.Button.Data("⬅️ Back to List", fmt.Sprintf("list:%s:%d", filter, page)),
		telegram.Button.Data("🏠 Home", "home"),
	)
	return kb.Build()
}

func buildAdminsMenuKeyboard(chatID int64, admins []store.AdminRecord, filter string, page int) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	kb.AddRow(
		telegram.Button.Data("➕ Add Admin", fmt.Sprintf("addadm:%d:%s:%d", chatID, filter, page)),
		telegram.Button.Data("➖ Remove Admin", fmt.Sprintf("remadm:%d:%s:%d", chatID, filter, page)),
	)
	kb.AddRow(
		telegram.Button.Data("⚙️ Default Admin Rights", fmt.Sprintf("defr:%d:%s:%d", chatID, filter, page)),
	)
	for _, a := range admins {
		label := "👮 " + truncateRunes(firstNonEmpty(a.Name, fmt.Sprintf("User %d", a.UserID)), 32)
		if a.RestoreBanRight {
			label = "⏳ " + truncateRunes(firstNonEmpty(a.Name, fmt.Sprintf("User %d", a.UserID)), 32)
		}
		kb.AddRow(telegram.Button.Data(label, fmt.Sprintf("ae:%d:%d", chatID, a.UserID)))
	}
	kb.AddRow(
		telegram.Button.Data("⬅️ Back", fmt.Sprintf("chat:%d:%s:%d", chatID, filter, page)),
	)
	return kb.Build()
}

// buildPermToggleKeyboard renders every single admin permission as its own inline button with ✅ / ❌.
func buildPermToggleKeyboard(chatID, adminID int64, chatType string, rights store.AdminRightsConfig, isDefault bool, filter string, page int) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	perms := PermListForType(chatType)

	for _, p := range perms {
		icon := "❌"
		if GetPerm(rights, p.Key) {
			icon = "✅"
		}
		var cb string
		if isDefault {
			cb = fmt.Sprintf("dp:%d:%s", chatID, p.Key)
		} else {
			cb = fmt.Sprintf("ap:%d:%d:%s", chatID, adminID, p.Key)
		}
		kb.AddRow(telegram.Button.Data(fmt.Sprintf("%s %s", icon, p.Label), cb))
	}

	if !isDefault {
		kb.AddRow(telegram.Button.Data("🗑 Remove Admin", fmt.Sprintf("rm:%d:%d", chatID, adminID)))
	}
	kb.AddRow(telegram.Button.Data("⬅️ Back to Admins", fmt.Sprintf("adm:%d:%s:%d", chatID, filter, page)))
	return kb.Build()
}

func buildContentFilterKeyboard(chatID int64, cf store.ContentFilterConfig, isSchedule bool, filter string, page int) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	prefix := "cft"
	backCB := fmt.Sprintf("chat:%d:%s:%d", chatID, filter, page)
	if isSchedule {
		prefix = "sct"
		backCB = fmt.Sprintf("sc:%d:%s:%d", chatID, filter, page)
	}

	for i := 0; i < len(ContentFilterItems); i += 2 {
		var row []telegram.KeyboardButton
		for j := i; j < i+2 && j < len(ContentFilterItems); j++ {
			item := ContentFilterItems[j]
			icon := "🟢"
			if GetContentFlag(cf, item.Key) {
				icon = "🚫"
			}
			row = append(row, telegram.Button.Data(
				fmt.Sprintf("%s %s", icon, item.Label),
				fmt.Sprintf("%s:%d:%s", prefix, chatID, item.Key),
			))
		}
		kb.AddRow(row...)
	}

	kb.AddRow(telegram.Button.Data("⬅️ Back", backCB))
	return kb.Build()
}

func buildScheduleKeyboard(rec store.ChatRecord, filter string, page int) telegram.ReplyMarkup {
	id := rec.ID
	kb := telegram.NewKeyboard()

	toggle := "⏰ Schedule: OFF ❌"
	if rec.Schedule.Enabled {
		toggle = "⏰ Schedule: ON ✅"
	}
	kb.AddRow(telegram.Button.Data(toggle, fmt.Sprintf("scon:%d:%s:%d", id, filter, page)))

	start := firstNonEmpty(rec.Schedule.StartHHMM, "Not Set")
	end := firstNonEmpty(rec.Schedule.EndHHMM, "Not Set")
	kb.AddRow(
		telegram.Button.Data("🟢 Start: "+start, fmt.Sprintf("scs:%d:%s:%d", id, filter, page)),
		telegram.Button.Data("🔴 End: "+end, fmt.Sprintf("sce:%d:%s:%d", id, filter, page)),
	)

	adminApply := "👮 Apply to Admins: NO"
	if rec.Schedule.ApplyToAdmins {
		adminApply = "👮 Apply to Admins: YES ✅"
	}
	kb.AddRow(telegram.Button.Data(adminApply, fmt.Sprintf("sca:%d:%s:%d", id, filter, page)))
	kb.AddRow(telegram.Button.Data("🚫 Restricted Content", fmt.Sprintf("scr:%d:%s:%d", id, filter, page)))
	kb.AddRow(telegram.Button.Data("⬅️ Back", fmt.Sprintf("chat:%d:%s:%d", id, filter, page)))
	return kb.Build()
}

func buildAntiNukeKeyboard(rec store.ChatRecord, eff store.AntiNukeConfig, filter string, page int) telegram.ReplyMarkup {
	id := rec.ID
	kb := telegram.NewKeyboard()

	toggle := "🛡 Ban Guard: OFF ❌"
	if rec.AntiNuke.Enabled {
		toggle = "🛡 Ban Guard: ON ✅"
	}
	kb.AddRow(telegram.Button.Data(toggle, fmt.Sprintf("anon:%d:%s:%d", id, filter, page)))
	kb.AddRow(
		telegram.Button.Data(fmt.Sprintf("Daily Limit: %d", eff.DailyBanLimit), fmt.Sprintf("anl:%d:%s:%d", id, filter, page)),
		telegram.Button.Data(fmt.Sprintf("Revoke: %dh", eff.RevokeHours), fmt.Sprintf("anh:%d:%s:%d", id, filter, page)),
	)
	kb.AddRow(
		telegram.Button.Data(fmt.Sprintf("Burst Demote: %d", eff.BurstDemoteTrig), fmt.Sprintf("anbt:%d:%s:%d", id, filter, page)),
		telegram.Button.Data(fmt.Sprintf("Hard Ban > %d", eff.BurstDemoteMax), fmt.Sprintf("anbm:%d:%s:%d", id, filter, page)),
	)
	kb.AddRow(telegram.Button.Data("⬅️ Back", fmt.Sprintf("chat:%d:%s:%d", id, filter, page)))
	return kb.Build()
}

func buildGlobalDefaultsKeyboard(def store.GlobalDefaults) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	kb.AddRow(
		telegram.Button.Data(fmt.Sprintf("Default Daily Limit: %d", def.DailyBanLimit), "gd:limit"),
		telegram.Button.Data(fmt.Sprintf("Default Revoke: %dh", def.RevokeHours), "gd:hours"),
	)
	kb.AddRow(telegram.Button.Data("📨 Join Auto-DM Settings", "admglobal"))
	kb.AddRow(telegram.Button.Data("🏠 Home", "home"))
	return kb.Build()
}

func buildLogChannelKeyboard(rec store.ChatRecord, filter string, page int) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	id := rec.ID
	if rec.LogChannelID == 0 {
		kb.AddRow(telegram.Button.Data("➕ Add Log Channel", fmt.Sprintf("lcadd:%d:%s:%d", id, filter, page)))
	} else {
		kb.AddRow(telegram.Button.Data("🎛 Choose what to log", fmt.Sprintf("lctog:%d:%s:%d", id, filter, page)))
		kb.AddRow(telegram.Button.Data("🔄 Change Log Channel", fmt.Sprintf("lcadd:%d:%s:%d", id, filter, page)))
		kb.AddRow(telegram.Button.Data("🗑 Remove Log Channel", fmt.Sprintf("lcrem:%d:%s:%d", id, filter, page)))
	}
	kb.AddRow(telegram.Button.Data("⬅️ Back", fmt.Sprintf("chat:%d:%s:%d", id, filter, page)))
	return kb.Build()
}

func buildLogTogglesKeyboard(rec store.ChatRecord, filter string, page int) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	cfg := rec.EffectiveLogConfig()
	for i := 0; i < len(GroupLogToggleItems); i += 2 {
		var row []telegram.KeyboardButton
		for j := i; j < i+2 && j < len(GroupLogToggleItems); j++ {
			item := GroupLogToggleItems[j]
			icon := "❌"
			if GetLogFlag(cfg, item.Key) {
				icon = "✅"
			}
			row = append(row, telegram.Button.Data(
				fmt.Sprintf("%s %s", icon, item.Label),
				fmt.Sprintf("lcf:%d:%s", rec.ID, item.Key),
			))
		}
		kb.AddRow(row...)
	}
	kb.AddRow(telegram.Button.Data("⬅️ Back", fmt.Sprintf("lc:%d:%s:%d", rec.ID, filter, page)))
	return kb.Build()
}

func buildAutoApproveKeyboard(rec store.ChatRecord, filter string, page int) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	id := rec.ID
	toggle := "✅ Auto Approve: OFF ❌"
	if rec.AutoApprove.Enabled {
		toggle = "✅ Auto Approve: ON"
	}
	kb.AddRow(telegram.Button.Data(toggle, fmt.Sprintf("aaon:%d:%s:%d", id, filter, page)))
	if len(rec.AutoApprove.Buttons) < 2 {
		kb.AddRow(telegram.Button.Data("➕ Add Required Button", fmt.Sprintf("aaadd:%d:%s:%d", id, filter, page)))
	}
	for i, b := range rec.AutoApprove.Buttons {
		kb.AddRow(telegram.Button.Data(fmt.Sprintf("🗑 Remove: %s", truncateRunes(b.Title, 24)), fmt.Sprintf("aarm:%d:%d", id, i)))
	}
	kb.AddRow(telegram.Button.Data("⬅️ Back", fmt.Sprintf("chat:%d:%s:%d", id, filter, page)))
	return kb.Build()
}

func buildGlobalAutoDMKeyboard(cfg store.GlobalAutoDMConfig) telegram.ReplyMarkup {
	kb := telegram.NewKeyboard()
	toggle := "📨 Join Auto-DM: OFF ❌"
	if cfg.Enabled {
		toggle = "📨 Join Auto-DM: ON ✅"
	}
	kb.AddRow(telegram.Button.Data(toggle, "gdm:on"))
	kb.AddRow(
		telegram.Button.Data("🖼 Set Banner Photo", "gdm:banner"),
		telegram.Button.Data("🗑 Clear Banner", "gdm:nobanner"),
	)
	kb.AddRow(telegram.Button.Data("➕ Add Custom Button", "gdm:addbtn"))
	for i, b := range cfg.Buttons {
		kb.AddRow(telegram.Button.Data(fmt.Sprintf("🗑 Remove: %s", truncateRunes(b.Title, 24)), fmt.Sprintf("gdm:rmbtn:%d", i)))
	}
	kb.AddRow(telegram.Button.Data("🏠 Home", "home"))
	return kb.Build()
}

func filterLabel(name string, active bool, count int) string {
	if active {
		return fmt.Sprintf("• %s (%d) •", name, count)
	}
	return fmt.Sprintf("%s (%d)", name, count)
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max-1])) + "…"
}
