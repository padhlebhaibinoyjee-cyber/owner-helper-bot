package bot

import (
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/store"
)

// GroupLogToggleItem defines one button in "Choose what to log" (2-column grid matching screenshot).
var GroupLogToggleItems = []struct {
	Key   string
	Label string
}{
	{Key: "joins", Label: "Joins"},
	{Key: "left", Label: "Left"},
	{Key: "join_req", Label: "Join requests"},
	{Key: "bot_add", Label: "Bot added"},
	{Key: "punish", Label: "Punishments"},
	{Key: "media", Label: "Media"},
	{Key: "banmute", Label: "Ban/Mute"},
	{Key: "warns", Label: "Warns"},
	{Key: "admin", Label: "@Admin"},
	{Key: "settings", Label: "Settings"},
	{Key: "roles", Label: "Roles"},
	{Key: "tag", Label: "Tag edited"},
}

// GetLogFlag returns the boolean value of a group log toggle.
func GetLogFlag(cfg store.GroupLogConfig, key string) bool {
	switch key {
	case "joins":
		return cfg.Joins
	case "left":
		return cfg.Left
	case "join_req":
		return cfg.JoinRequests
	case "bot_add":
		return cfg.BotAdded
	case "punish":
		return cfg.Punishments
	case "media":
		return cfg.Media
	case "banmute":
		return cfg.BanMute
	case "warns":
		return cfg.Warns
	case "admin":
		return cfg.Admin
	case "settings":
		return cfg.Settings
	case "roles":
		return cfg.Roles
	case "tag":
		return cfg.TagEdited
	default:
		return false
	}
}

// ToggleLogFlag flips one toggle in GroupLogConfig.
func ToggleLogFlag(cfg store.GroupLogConfig, key string) (store.GroupLogConfig, bool) {
	if !cfg.Initialized {
		cfg = store.DefaultGroupLogConfig()
	}
	switch key {
	case "joins":
		cfg.Joins = !cfg.Joins
	case "left":
		cfg.Left = !cfg.Left
	case "join_req":
		cfg.JoinRequests = !cfg.JoinRequests
	case "bot_add":
		cfg.BotAdded = !cfg.BotAdded
	case "punish":
		cfg.Punishments = !cfg.Punishments
	case "media":
		cfg.Media = !cfg.Media
	case "banmute":
		cfg.BanMute = !cfg.BanMute
	case "warns":
		cfg.Warns = !cfg.Warns
	case "admin":
		cfg.Admin = !cfg.Admin
	case "settings":
		cfg.Settings = !cfg.Settings
	case "roles":
		cfg.Roles = !cfg.Roles
	case "tag":
		cfg.TagEdited = !cfg.TagEdited
	default:
		return cfg, false
	}
	return cfg, true
}

func (s *Service) sendGroupLog(rec store.ChatRecord, toggleKey, htmlText string, markup telegram.ReplyMarkup) {
	if rec.LogChannelID == 0 {
		return
	}
	if toggleKey != "" && !GetLogFlag(rec.EffectiveLogConfig(), toggleKey) {
		return
	}
	opts := &telegram.SendOptions{
		ParseMode:   "HTML",
		LinkPreview: false,
	}
	if markup != nil {
		opts.ReplyMarkup = markup
	}
	if _, err := s.client.SendMessage(rec.LogChannelID, htmlText, opts); err != nil {
		log.Printf("group log send failed (group=%d log_ch=%d): %v", rec.ID, rec.LogChannelID, err)
	}
}

// formatUserMention creates a clickable HTML user mention matching the reference log style.
func formatUserLink(name string, userID int64) string {
	n := html.EscapeString(firstNonEmpty(name, fmt.Sprintf("User %d", userID)))
	if userID == 0 {
		return n
	}
	return fmt.Sprintf(`<a href="tg://user?id=%d">%s</a> [<code>%d</code>]`, userID, n, userID)
}

func formatLogTime(loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return time.Now().In(loc).Format("Jan 02 15:04:05")
}

// logAction formats hashtag log messages matching the exact screenshot style.
func (s *Service) logGroupAction(rec store.ChatRecord, toggleKey, emoji, hashtag, actorName string, actorID int64, targetName string, targetID int64, extraLines []string, markup telegram.ReplyMarkup) {
	if rec.LogChannelID == 0 {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>%s</b>\n", emoji, hashtag)
	if actorID != 0 || actorName != "" {
		fmt.Fprintf(&b, "• <b>Of:</b> %s\n", formatUserLink(actorName, actorID))
	}
	if targetID != 0 || targetName != "" {
		fmt.Fprintf(&b, "• <b>To:</b> %s\n", formatUserLink(targetName, targetID))
	}
	fmt.Fprintf(&b, "• <b>Group:</b> %s [<code>%d</code>]\n", html.EscapeString(rec.Title), rec.ID)
	for _, line := range extraLines {
		b.WriteString(line)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "• <b>Date:</b> <code>%s</code>\n", formatLogTime(s.location))

	var tags []string
	if targetID != 0 {
		tags = append(tags, fmt.Sprintf("#id%d", targetID))
	} else if actorID != 0 {
		tags = append(tags, fmt.Sprintf("#id%d", actorID))
	}
	if len(tags) > 0 {
		b.WriteString(strings.Join(tags, " "))
	}

	s.sendGroupLog(rec, toggleKey, b.String(), markup)
}

func formatRightsBulletList(r store.AdminRightsConfig, chatType string) []string {
	var lines []string
	var granted []string
	for _, p := range PermListForType(chatType) {
		if GetPerm(r, p.Key) {
			granted = append(granted, p.Label)
		}
	}
	if len(granted) == 0 {
		return nil
	}
	lines = append(lines, "• <b>Permissions granted:</b>")
	for _, g := range granted {
		lines = append(lines, "  • "+html.EscapeString(g))
	}
	return lines
}

// SetLogChannel validates that the bot is admin AND user is owner of logChannelID, then saves it.
func (s *Service) SetLogChannel(groupID, userID, logChannelID int64) (string, error) {
	if !isChannelStyleID(logChannelID) {
		return "", fmt.Errorf("please forward a message from a channel (not a user or basic group)")
	}
	if logChannelID == groupID {
		return "", fmt.Errorf("log channel cannot be the same as the managed group")
	}

	logRec, ok := s.RefreshChat(logChannelID, "channel", "", "", 0)
	if !ok || !logRec.BotIsAdmin {
		return "", fmt.Errorf("I must be an Admin in that log channel first")
	}
	if logRec.OwnerID != userID {
		return "", fmt.Errorf("you must be the founder/owner of that log channel")
	}

	_, err := s.store.Update(groupID, func(cr *store.ChatRecord) {
		cr.LogChannelID = logChannelID
		cr.LogChannelTitle = logRec.Title
		if !cr.LogConfig.Initialized {
			cr.LogConfig = store.DefaultGroupLogConfig()
		}
	})
	if err != nil {
		return "", err
	}

	// Send confirmation test post inside the log channel.
	if grp, exists := s.store.Get(groupID); exists {
		s.sendGroupLog(grp, "", fmt.Sprintf(
			"✅ <b>Log Channel Connected</b>\n• <b>Group:</b> %s [<code>%d</code>]\n• <b>Date:</b> <code>%s</code>",
			html.EscapeString(grp.Title), grp.ID, formatLogTime(s.location),
		), nil)
	}
	return logRec.Title, nil
}
