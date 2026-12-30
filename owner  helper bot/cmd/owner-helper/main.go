package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/amarnathcjd/gogram/telegram"

	"owner-helper/internal/bot"
	"owner-helper/internal/config"
	"owner-helper/internal/dispatcher"
	"owner-helper/internal/logger"
	"owner-helper/internal/moderator"
	"owner-helper/internal/store"
)

var dcMigrateRe = regexp.MustCompile(`associated with DC (\d+)`)

func newMTProtoClient(cfg config.Config, sessionPath string, dc int) (*telegram.Client, error) {
	return telegram.NewClient(telegram.ClientConfig{
		AppID:      cfg.APIID,
		AppHash:    cfg.APIHash,
		Session:    sessionPath,
		ParseMode:  "HTML",
		DataCenter: dc,
		LogLevel:   telegram.LogError,
	})
}

func main() {
	cfg, err := config.Load(".env")
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	dataDir := filepath.Dir(cfg.DataPath)
	if dataDir != "" && dataDir != "." {
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			log.Fatalf("create data dir error: %v", err)
		}
	}

	st, err := store.Open(cfg.DataPath)
	if err != nil {
		log.Fatalf("store error: %v", err)
	}
	nsfwStore, err := store.OpenNSFWPackStore(filepath.Join(dataDir, "nsfw_packs.json"))
	if err != nil {
		log.Fatalf("nsfw store error: %v", err)
	}
	hashStore, err := store.OpenHashBlockStore(filepath.Join(dataDir, "blocked_hashes.json"))
	if err != nil {
		log.Fatalf("hash block store error: %v", err)
	}
	emojiStore, err := store.OpenEmojiBlockStore(filepath.Join(dataDir, "blocked_emojis.json"))
	if err != nil {
		log.Fatalf("emoji block store error: %v", err)
	}
	caseStore, err := store.OpenCaseStore(filepath.Join(dataDir, "cases.json"))
	if err != nil {
		log.Fatalf("case store error: %v", err)
	}
	mediaCache, err := store.OpenMediaCacheStore(filepath.Join(dataDir, "media_cache.json"))
	if err != nil {
		log.Fatalf("media cache store error: %v", err)
	}
	defaultsStore, err := store.OpenGlobalDefaultsStore(filepath.Join(dataDir, "global_defaults.json"), store.GlobalDefaults{
		DailyBanLimit:   cfg.DefaultDailyBanLimit,
		RevokeHours:     cfg.DefaultRevokeHours,
		BurstWindowSec:  cfg.DefaultBurstWindowSec,
		BurstDemoteTrig: cfg.DefaultBurstDemote,
		BurstDemoteMax:  cfg.DefaultBurstHardBan,
	})
	if err != nil {
		log.Fatalf("defaults store error: %v", err)
	}
	autoDMStore, err := store.OpenGlobalAutoDMStore(filepath.Join(dataDir, "join_autodm.json"))
	if err != nil {
		log.Fatalf("auto-dm store error: %v", err)
	}
	joinReqStore, err := store.OpenJoinRequestStore(filepath.Join(dataDir, "join_requests.json"))
	if err != nil {
		log.Fatalf("join request store error: %v", err)
	}

	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		log.Printf("warning: invalid TIMEZONE %q, falling back to IST (+05:30): %v", cfg.Timezone, err)
		loc = time.FixedZone("IST", 5*3600+30*60)
	}

	sessionPath := filepath.Join(dataDir, "bot.session")
	client, err := newMTProtoClient(cfg, sessionPath, 0)
	if err != nil {
		log.Fatalf("failed to init MTProto client: %v", err)
	}

	if err := client.LoginBot(cfg.BotToken); err != nil {
		if strings.Contains(err.Error(), "ACCESS_TOKEN_EXPIRED") {
			log.Fatal("bot token has been revoked or expired")
		}
		if matches := dcMigrateRe.FindStringSubmatch(err.Error()); len(matches) == 2 {
			dc, _ := strconv.Atoi(matches[1])
			_ = client.Disconnect()
			_ = os.Remove(sessionPath)
			_ = os.Remove(sessionPath + "-journal")
			log.Printf("migrating MTProto bot session to DC %d...", dc)
			client, err = newMTProtoClient(cfg, sessionPath, dc)
			if err != nil {
				log.Fatalf("failed to init MTProto client on DC %d: %v", dc, err)
			}
			if err := client.LoginBot(cfg.BotToken); err != nil {
				log.Fatalf("MTProto login failed on DC %d: %v", dc, err)
			}
		} else {
			log.Fatalf("MTProto login failed: %v", err)
		}
	}

	me, err := client.GetMe()
	if err != nil {
		log.Fatalf("getMe failed: %v", err)
	}
	if _, err := client.UpdatesGetState(); err != nil {
		log.Printf("warning: UpdatesGetState failed: %v", err)
	}

	_, _ = client.BotsSetBotCommands(&telegram.BotCommandScopeDefault{}, "", []*telegram.BotCommand{
		{Command: "start", Description: "Open Owner Helper menu"},
		{Command: "help", Description: "Show all commands and usage"},
		{Command: "reload", Description: "Sync group/channel permissions & owner"},
		{Command: "settings", Description: "Open owner settings in private chat"},
		{Command: "promote", Description: "Owner: promote user to admin"},
		{Command: "demote", Description: "Owner: demote an admin"},
		{Command: "ban", Description: "Ban a member"},
		{Command: "dban", Description: "Delete message and ban member"},
		{Command: "unban", Description: "Unban a member"},
		{Command: "mute", Description: "Mute a member"},
		{Command: "dmute", Description: "Delete message and mute member"},
		{Command: "unmute", Description: "Unmute a member"},
		{Command: "nsfw", Description: "Block replied sticker pack globally"},
		{Command: "defaults", Description: "Bot owner: set anti-nuke defaults"},
		{Command: "autodm", Description: "Bot owner: configure join-request Auto-DM"},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var scanner moderator.Scanner
	switch {
	case cfg.LocalScannerURL != "":
		scanner = moderator.NewLocalScanner(cfg.LocalScannerURL, cfg.ModerateThreshold)
		log.Printf("Offline Content Guardian enabled: %s -> %s (threshold=%.2f)", scanner.Name(), cfg.LocalScannerURL, cfg.ModerateThreshold)
	case cfg.GeminiAPIKey != "":
		scanner = moderator.NewGeminiScanner(cfg.GeminiAPIKey, cfg.ModerateThreshold)
		log.Printf("AI Content Guardian enabled: %s (threshold=%.2f)", scanner.Name(), cfg.ModerateThreshold)
	default:
		scanner = moderator.NewGeminiScanner("", cfg.ModerateThreshold)
		log.Println("Content Guardian scanner disabled (set LOCAL_SCANNER_URL or GEMINI_API_KEY in .env to enable)")
	}

	pool := dispatcher.New(ctx, cfg.WorkerCount, cfg.QueueSize)
	evtLogger := logger.New(client, cfg.LoggerChatID)
	service := bot.NewService(client, bot.ServiceDeps{
		Store:      st,
		NSFW:       nsfwStore,
		Hashes:     hashStore,
		Emojis:     emojiStore,
		Cases:      caseStore,
		MediaCache:  mediaCache,
		Defaults:    defaultsStore,
		AutoDM:      autoDMStore,
		JoinReqs:    joinReqStore,
		Logger:      evtLogger,
		Scanner:     scanner,
		Location:    loc,
		BotID:       me.ID,
		BotOwnerID:  cfg.BotOwnerID,
		BotUsername: me.Username,
		AutoLeave:   cfg.AutoLeaveOnNoPerm,
	})
	handler := bot.NewHandler(client, service, pool, me.Username, bot.MenuLinks{
		GroupURL:   cfg.GroupURL,
		ChannelURL: cfg.ChannelURL,
		SupportURL: cfg.SupportURL,
	})
	handler.Register()

	// Repair any stale/misclassified supergroup metadata on startup.
	go func() {
		for _, rec := range st.List() {
			service.RefreshChat(rec.ID, rec.Type, rec.Title, rec.Username, rec.MemberCount)
		}
	}()

	// Background ticker to auto-restore revoked admin Ban rights after cooldown expires.
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				service.RestoreExpiredBanRights()
			case <-ctx.Done():
				return
			}
		}
	}()

	evtLogger.Startup(me, cfg.WorkerCount, len(st.List()))

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	idleDone := make(chan struct{})
	go func() {
		client.Idle()
		close(idleDone)
	}()

	select {
	case sig := <-sigCh:
		log.Printf("received signal %v, draining worker pool and shutting down...", sig)
	case <-idleDone:
		log.Println("MTProto idle loop exited, draining worker pool...")
	}

	cancel()
	pool.Close()
	log.Println("Owner Helper stopped cleanly.")
}
