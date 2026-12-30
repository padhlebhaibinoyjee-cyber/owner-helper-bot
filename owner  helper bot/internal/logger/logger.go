package logger

import (
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	"github.com/amarnathcjd/gogram/telegram"
)

// EventLogger sends structured HTML events to a configured Telegram logger channel/group
// and always mirrors a concise summary to stdout logs.
type EventLogger struct {
	client       *telegram.Client
	loggerChatID int64
}

// New creates an EventLogger. If loggerChatID is 0, events are only logged to the console.
func New(client *telegram.Client, loggerChatID int64) *EventLogger {
	return &EventLogger{
		client:       client,
		loggerChatID: loggerChatID,
	}
}

// Enabled reports whether a Telegram logger channel/group is configured.
func (l *EventLogger) Enabled() bool {
	return l != nil && l.client != nil && l.loggerChatID != 0
}

// Send posts an HTML message to the logger chat (non-fatal on error).
func (l *EventLogger) Send(htmlText string) {
	if !l.Enabled() {
		return
	}
	_, err := l.client.SendMessage(l.loggerChatID, htmlText, &telegram.SendOptions{
		ParseMode:   "HTML",
		LinkPreview: false,
	})
	if err != nil {
		log.Printf("logger channel send failed (chat_id=%d): %v", l.loggerChatID, err)
	}
}

// Startup logs bot startup info.
func (l *EventLogger) Startup(bot *telegram.UserObj, workers, trackedChats int) {
	username := "N/A"
	if bot != nil && bot.Username != "" {
		username = "@" + html.EscapeString(bot.Username)
	}
	var id int64
	if bot != nil {
		id = bot.ID
	}
	log.Printf("Owner Helper started (MTProto): %s (id=%d, workers=%d, tracked_chats=%d)", username, id, workers, trackedChats)
	l.Send(fmt.Sprintf(
		"🚀 <b>Owner Helper Started (MTProto)</b>\n"+
			"━━━━━━━━━━━━━━━━━\n"+
			"🤖 <b>Bot:</b> %s (<code>%d</code>)\n"+
			"⚙️ <b>Workers:</b> %d\n"+
			"💾 <b>Tracked Chats:</b> %d\n"+
			"🕒 <b>Time:</b> %s\n"+
			"━━━━━━━━━━━━━━━━━",
		username, id, workers, trackedChats, nowUTC(),
	))
}

// BotAddedOrPromoted logs when the bot is added or promoted in a group/channel.
func (l *EventLogger) BotAddedOrPromoted(action, title string, chatID int64, username, chatType string, members int, actor *telegram.UserObj, missingPerms []string, left bool) {
	icon := "✅"
	statusNote := "Ready"
	if len(missingPerms) > 0 {
		icon = "⚠️"
		statusNote = "Missing: " + html.EscapeString(strings.Join(missingPerms, ", "))
		if left {
			statusNote += " (Auto-left)"
		}
	}
	log.Printf("%s bot %s in %d (%s, type=%s): %s", icon, action, chatID, title, chatType, statusNote)

	uname := "N/A"
	if username != "" {
		uname = "@" + html.EscapeString(username)
	}
	l.Send(fmt.Sprintf(
		"%s <b>Bot <u>%s</u></b>\n"+
			"━━━━━━━━━━━━━━━━━\n"+
			"📌 <b>Title:</b> %s\n"+
			"🆔 <b>Chat ID:</b> <code>%d</code>\n"+
			"🏷 <b>Type:</b> %s\n"+
			"🔗 <b>Username:</b> %s\n"+
			"👤 <b>By:</b> %s\n"+
			"👥 <b>Members:</b> %d\n"+
			"🔐 <b>Permissions:</b> %s\n"+
			"🕒 <b>Time:</b> %s\n"+
			"━━━━━━━━━━━━━━━━━",
		icon, html.EscapeString(strings.ToUpper(action)),
		html.EscapeString(title),
		chatID,
		html.EscapeString(chatType),
		uname,
		formatActor(actor),
		members,
		statusNote,
		nowUTC(),
	))
}

// BotRemovedOrDemoted logs when the bot is demoted, kicked, banned, or removed.
func (l *EventLogger) BotRemovedOrDemoted(action, title string, chatID int64, username, chatType string, actor *telegram.UserObj) {
	log.Printf("❌ bot %s in %d (%s, type=%s)", action, chatID, title, chatType)

	uname := "N/A"
	if username != "" {
		uname = "@" + html.EscapeString(username)
	}
	l.Send(fmt.Sprintf(
		"❌ <b>Bot <u>%s</u></b>\n"+
			"━━━━━━━━━━━━━━━━━\n"+
			"📌 <b>Title:</b> %s\n"+
			"🆔 <b>Chat ID:</b> <code>%d</code>\n"+
			"🏷 <b>Type:</b> %s\n"+
			"🔗 <b>Username:</b> %s\n"+
			"👤 <b>By:</b> %s\n"+
			"🕒 <b>Time:</b> %s\n"+
			"━━━━━━━━━━━━━━━━━",
		html.EscapeString(strings.ToUpper(action)),
		html.EscapeString(title),
		chatID,
		html.EscapeString(chatType),
		uname,
		formatActor(actor),
		nowUTC(),
	))
}

// Error logs a runtime error to both console and logger chat.
func (l *EventLogger) Error(context string, err error) {
	if err == nil {
		return
	}
	log.Printf("[ERROR] %s: %v", context, err)
	l.Send(fmt.Sprintf(
		"⚠️ <b>Error Occurred</b>\n"+
			"• <b>Context:</b> <code>%s</code>\n"+
			"• <b>Error:</b> <code>%s</code>",
		html.EscapeString(context),
		html.EscapeString(err.Error()),
	))
}

func formatActor(u *telegram.UserObj) string {
	if u == nil {
		return "N/A"
	}
	if u.Username != "" {
		return "@" + html.EscapeString(u.Username)
	}
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if name == "" {
		name = fmt.Sprintf("User %d", u.ID)
	}
	return fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, u.ID, html.EscapeString(name))
}

func nowUTC() string {
	return time.Now().UTC().Format("02 Jan 2006 15:04:05 UTC")
}
