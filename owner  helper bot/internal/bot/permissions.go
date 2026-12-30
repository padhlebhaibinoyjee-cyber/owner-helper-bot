package bot

import (
	"fmt"
	"html"
	"strings"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/store"
)

// PermissionReport summarizes missing required admin rights for a chat.
type PermissionReport struct {
	IsAdmin bool
	Missing []string
}

// HasRequired reports whether the bot is admin and holds all required permissions.
func (r PermissionReport) HasRequired() bool {
	return r.IsAdmin && len(r.Missing) == 0
}

// PermMeta describes a single toggleable admin permission button.
type PermMeta struct {
	Key   string
	Label string
}

// GroupPermList lists all toggleable admin permissions for groups/supergroups.
var GroupPermList = []PermMeta{
	{Key: "del", Label: "Delete Messages"},
	{Key: "ban", Label: "Ban Users"},
	{Key: "inv", Label: "Invite Users"},
	{Key: "pin", Label: "Pin Messages"},
	{Key: "info", Label: "Change Info"},
	{Key: "call", Label: "Manage Calls"},
	{Key: "topic", Label: "Manage Topics"},
	{Key: "add", Label: "Add Admins"},
	{Key: "anon", Label: "Anonymous"},
}

// ChannelPermList lists all toggleable admin permissions for channels.
var ChannelPermList = []PermMeta{
	{Key: "post", Label: "Post Messages"},
	{Key: "edit", Label: "Edit Messages"},
	{Key: "del", Label: "Delete Messages"},
	{Key: "inv", Label: "Invite Users"},
	{Key: "info", Label: "Change Info"},
	{Key: "ban", Label: "Ban Users"},
	{Key: "add", Label: "Add Admins"},
}

// PermListForType returns the relevant permission buttons for a chat type.
func PermListForType(chatType string) []PermMeta {
	if chatType == "channel" {
		return ChannelPermList
	}
	return GroupPermList
}

// GetPerm returns the boolean state of a single permission key.
func GetPerm(r store.AdminRightsConfig, key string) bool {
	switch key {
	case "info":
		return r.ChangeInfo
	case "post":
		return r.PostMessages
	case "edit":
		return r.EditMessages
	case "del":
		return r.DeleteMessages
	case "ban":
		return r.BanUsers
	case "inv":
		return r.InviteUsers
	case "pin":
		return r.PinMessages
	case "call":
		return r.ManageCall
	case "topic":
		return r.ManageTopics
	case "add":
		return r.AddAdmins
	case "anon":
		return r.Anonymous
	default:
		return false
	}
}

// TogglePerm flips a single permission key and returns the updated config.
func TogglePerm(r store.AdminRightsConfig, key string) (store.AdminRightsConfig, bool) {
	switch key {
	case "info":
		r.ChangeInfo = !r.ChangeInfo
	case "post":
		r.PostMessages = !r.PostMessages
	case "edit":
		r.EditMessages = !r.EditMessages
	case "del":
		r.DeleteMessages = !r.DeleteMessages
	case "ban":
		r.BanUsers = !r.BanUsers
	case "inv":
		r.InviteUsers = !r.InviteUsers
	case "pin":
		r.PinMessages = !r.PinMessages
	case "call":
		r.ManageCall = !r.ManageCall
	case "topic":
		r.ManageTopics = !r.ManageTopics
	case "add":
		r.AddAdmins = !r.AddAdmins
	case "anon":
		r.Anonymous = !r.Anonymous
	default:
		return r, false
	}
	return r, true
}

// ToTelegramRights converts AdminRightsConfig to gogram's ChatAdminRights.
func ToTelegramRights(r store.AdminRightsConfig, chatType string) *telegram.ChatAdminRights {
	rights := &telegram.ChatAdminRights{
		ChangeInfo:     r.ChangeInfo,
		DeleteMessages: r.DeleteMessages,
		BanUsers:       r.BanUsers,
		InviteUsers:    r.InviteUsers,
		AddAdmins:      r.AddAdmins,
	}
	if chatType == "channel" {
		rights.PostMessages = r.PostMessages
		rights.EditMessages = r.EditMessages
	} else {
		rights.PinMessages = r.PinMessages
		rights.ManageCall = r.ManageCall
		rights.ManageTopics = r.ManageTopics
		rights.Anonymous = r.Anonymous
	}
	return rights
}

// FromTelegramRights converts gogram's ChatAdminRights to AdminRightsConfig.
func FromTelegramRights(r *telegram.ChatAdminRights) store.AdminRightsConfig {
	if r == nil {
		return store.AdminRightsConfig{}
	}
	return store.AdminRightsConfig{
		ChangeInfo:     r.ChangeInfo,
		PostMessages:   r.PostMessages,
		EditMessages:   r.EditMessages,
		DeleteMessages: r.DeleteMessages,
		BanUsers:       r.BanUsers,
		InviteUsers:    r.InviteUsers,
		PinMessages:    r.PinMessages,
		ManageCall:     r.ManageCall,
		ManageTopics:   r.ManageTopics,
		AddAdmins:      r.AddAdmins,
		Anonymous:      r.Anonymous,
	}
}

// HasAnyRight reports whether at least one admin permission is enabled.
func HasAnyRight(r store.AdminRightsConfig) bool {
	return r.ChangeInfo || r.PostMessages || r.EditMessages || r.DeleteMessages ||
		r.BanUsers || r.InviteUsers || r.PinMessages || r.ManageCall ||
		r.ManageTopics || r.AddAdmins || r.Anonymous
}

// CheckAdminRights checks whether the bot's ChatAdminRights cover the required permissions
// for the given chatType ("group", "supergroup", or "channel").
func CheckAdminRights(chatType string, rights *telegram.ChatAdminRights) PermissionReport {
	if rights == nil {
		return PermissionReport{
			IsAdmin: true,
			Missing: requiredPermLabels(chatType),
		}
	}

	var missing []string
	if chatType == "channel" {
		if !rights.PostMessages {
			missing = append(missing, "Post messages")
		}
		if !rights.EditMessages {
			missing = append(missing, "Edit messages")
		}
		if !rights.DeleteMessages {
			missing = append(missing, "Delete messages")
		}
		return PermissionReport{IsAdmin: true, Missing: missing}
	}

	// Supergroup / Group core management rights.
	if !rights.DeleteMessages {
		missing = append(missing, "Delete messages")
	}
	if !rights.BanUsers {
		missing = append(missing, "Ban users")
	}
	if !rights.InviteUsers {
		missing = append(missing, "Invite users")
	}
	return PermissionReport{IsAdmin: true, Missing: missing}
}

func requiredPermLabels(chatType string) []string {
	if chatType == "channel" {
		return []string{"Post messages", "Edit messages", "Delete messages"}
	}
	return []string{"Delete messages", "Ban users", "Invite users"}
}

func formatMissingPermsWarning(chatType string, missing []string, autoLeaving bool) string {
	kind := "group"
	if chatType == "channel" {
		kind = "channel"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "⚠️ <b>Bot ko is %s me required admin permissions nahi mili hain!</b>\n\n", kind)
	b.WriteString("<b>Missing permissions:</b>\n")
	for _, p := range missing {
		fmt.Fprintf(&b, "• <code>%s</code>\n", html.EscapeString(p))
	}
	if autoLeaving {
		b.WriteString("\nAuto-leave enabled hai — main ab is chat se leave kar raha hoon. 👋")
	} else {
		b.WriteString("\nPlease bot ko yeh permissions dekar /reload bhejein.")
	}
	return b.String()
}
