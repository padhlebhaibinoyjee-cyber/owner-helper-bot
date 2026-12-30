package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config holds runtime configuration for the Owner Helper MTProto bot.
type Config struct {
	APIID             int32
	APIHash           string
	BotToken          string
	BotOwnerID        int64
	LoggerChatID      int64
	DataPath          string
	WorkerCount       int
	QueueSize         int
	AutoLeaveOnNoPerm bool
	GroupURL          string
	ChannelURL        string
	SupportURL        string

	// Default anti-nuke settings (bot main owner can also override in /defaults).
	DefaultDailyBanLimit  int
	DefaultRevokeHours    int
	DefaultBurstWindowSec int
	DefaultBurstDemote    int
	DefaultBurstHardBan   int
	Timezone              string

	// Optional offline local NudeNet (+ optional weapon ONNX) scanner sidecar.
	LocalScannerURL string

	// Optional AI Content Guardian settings (nudity, guns, drugs detection).
	GeminiAPIKey      string
	ModerateThreshold float64
}

// Load reads optional .env file values (without overriding existing environment variables)
// and validates required configuration.
func Load(envFile string) (Config, error) {
	if envFile != "" {
		if err := loadDotEnv(envFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Config{}, fmt.Errorf("load %s: %w", envFile, err)
		}
	}

	rawAPIID := strings.TrimSpace(os.Getenv("API_ID"))
	if rawAPIID == "" {
		return Config{}, errors.New("API_ID is required (get it from https://my.telegram.org)")
	}
	apiID64, err := strconv.ParseInt(rawAPIID, 10, 32)
	if err != nil || apiID64 <= 0 {
		return Config{}, fmt.Errorf("invalid API_ID %q (must be a positive integer)", rawAPIID)
	}

	apiHash := strings.TrimSpace(os.Getenv("API_HASH"))
	if apiHash == "" {
		return Config{}, errors.New("API_HASH is required (get it from https://my.telegram.org)")
	}

	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		return Config{}, errors.New("BOT_TOKEN is required (get it from @BotFather)")
	}

	botOwnerID, err := parseOptionalInt64("BOT_OWNER_ID", 0)
	if err != nil {
		return Config{}, err
	}
	loggerChatID, err := parseOptionalInt64("LOGGER_CHAT_ID", 0)
	if err != nil {
		return Config{}, err
	}

	dataPath := strings.TrimSpace(os.Getenv("DATA_PATH"))
	if dataPath == "" {
		dataPath = "data/chats.json"
	}

	workerCount, err := parseIntRange("WORKER_COUNT", 8, 1, 64)
	if err != nil {
		return Config{}, err
	}
	queueSize, err := parseIntRange("QUEUE_SIZE", workerCount*32, 16, 10000)
	if err != nil {
		return Config{}, err
	}

	autoLeave := false
	if raw := strings.TrimSpace(os.Getenv("AUTO_LEAVE_ON_NO_PERM")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("invalid AUTO_LEAVE_ON_NO_PERM %q (must be true/false)", raw)
		}
		autoLeave = v
	}

	defaultBanLimit, err := parseIntRange("DEFAULT_DAILY_BAN_LIMIT", 10, 1, 500)
	if err != nil {
		return Config{}, err
	}
	defaultRevokeHours, err := parseIntRange("DEFAULT_REVOKE_HOURS", 24, 1, 720)
	if err != nil {
		return Config{}, err
	}
	defaultBurstWindow, err := parseIntRange("BURST_WINDOW_SEC", 60, 10, 600)
	if err != nil {
		return Config{}, err
	}
	defaultBurstDemote, err := parseIntRange("BURST_DEMOTE_COUNT", 5, 2, 100)
	if err != nil {
		return Config{}, err
	}
	defaultBurstHardBan, err := parseIntRange("BURST_HARD_BAN_COUNT", 30, 5, 500)
	if err != nil {
		return Config{}, err
	}

	tz := strings.TrimSpace(os.Getenv("TIMEZONE"))
	if tz == "" {
		tz = "Asia/Kolkata"
	}

	threshold := 0.60
	if raw := strings.TrimSpace(os.Getenv("MODERATE_THRESHOLD")); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v <= 0 || v > 1 {
			return Config{}, fmt.Errorf("invalid MODERATE_THRESHOLD %q (must be 0..1)", raw)
		}
		threshold = v
	}

	return Config{
		APIID:                 int32(apiID64),
		APIHash:               apiHash,
		BotToken:              token,
		BotOwnerID:            botOwnerID,
		LoggerChatID:          loggerChatID,
		DataPath:              dataPath,
		WorkerCount:           workerCount,
		QueueSize:             queueSize,
		AutoLeaveOnNoPerm:     autoLeave,
		GroupURL:              strings.TrimSpace(os.Getenv("GROUP_URL")),
		ChannelURL:            strings.TrimSpace(os.Getenv("CHANNEL_URL")),
		SupportURL:            strings.TrimSpace(os.Getenv("SUPPORT_URL")),
		DefaultDailyBanLimit:  defaultBanLimit,
		DefaultRevokeHours:    defaultRevokeHours,
		DefaultBurstWindowSec: defaultBurstWindow,
		DefaultBurstDemote:    defaultBurstDemote,
		DefaultBurstHardBan:   defaultBurstHardBan,
		Timezone:              tz,
		LocalScannerURL:       strings.TrimSpace(os.Getenv("LOCAL_SCANNER_URL")),
		GeminiAPIKey:          strings.TrimSpace(os.Getenv("GEMINI_API_KEY")),
		ModerateThreshold:     threshold,
	}, nil
}

func parseOptionalInt64(name string, def int64) (int64, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q (must be an integer)", name, raw)
	}
	return v, nil
}

func parseIntRange(name string, def, minVal, maxVal int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, fmt.Errorf("invalid %s %q (must be %d..%d)", name, raw, minVal, maxVal)
	}
	return v, nil
}

func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("line %d: expected KEY=VALUE", lineNo)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key == "" {
			return fmt.Errorf("line %d: empty key", lineNo)
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return scanner.Err()
}
