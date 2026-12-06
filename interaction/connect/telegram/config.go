package telegram

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"nekocode/interaction/connect"
)

const pairingTTL = connect.DefaultPairingTTL

const section = "telegram"

// Serialize Telegram read/check/write transactions, including command writes.
// Snapshots reject stale commands instead of overwriting concurrent revocations.
var configMu sync.Mutex
var errConfigChanged = connect.ErrConfigChanged

type Config struct {
	snapshot      *connect.SectionVersion
	ActiveProfile string       `json:"active_profile,omitempty"`
	Profiles      []BotProfile `json:"profiles,omitempty"`
}

type BotProfile struct {
	Name         string  `json:"name"`
	BotToken     string  `json:"bot_token,omitempty"`
	BotUsername  string  `json:"bot_username,omitempty"`
	Owner        *Device `json:"owner,omitempty"`
	UpdateOffset int     `json:"update_offset,omitempty"`
	connect.Pairing
}

// Device is the paired telegram user; the lifecycle primitives live in the
// shared connector core (int64 user/chat IDs).
type Device = connect.Owner[int64]

func configPath() string {
	return connect.DefaultFileStore().Path()
}

func loadConfig() (Config, error) {
	configMu.Lock()
	defer configMu.Unlock()
	return loadConfigLocked()
}

func loadConfigLocked() (Config, error) {
	var cfg Config
	version, err := connect.DefaultFileStore().LoadVersioned(section, &cfg)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.normalize(); err != nil {
		return Config{}, err
	}
	cfg.snapshot = version
	return cfg, nil
}

func saveConfig(cfg Config) error {
	configMu.Lock()
	defer configMu.Unlock()
	return saveConfigLocked(cfg)
}

func saveConfigLocked(cfg Config) error {
	if err := cfg.normalize(); err != nil {
		return err
	}
	return connect.DefaultFileStore().SaveVersioned(section, cfg, cfg.snapshot)
}

func (c *Config) normalize() error {
	names := make(map[string]bool, len(c.Profiles))
	for i := range c.Profiles {
		c.Profiles[i].Name = normalizeProfileName(c.Profiles[i].Name)
		if c.Profiles[i].Name == "" {
			return fmt.Errorf("telegram profile %d requires a name", i+1)
		}
		if names[c.Profiles[i].Name] {
			return fmt.Errorf("duplicate telegram profile %q", c.Profiles[i].Name)
		}
		names[c.Profiles[i].Name] = true
		c.Profiles[i].BotToken = strings.TrimSpace(c.Profiles[i].BotToken)
		c.Profiles[i].BotUsername = strings.TrimPrefix(strings.TrimSpace(c.Profiles[i].BotUsername), "@")
	}
	c.ActiveProfile = normalizeProfileName(c.ActiveProfile)
	if c.ActiveProfile == "" && len(c.Profiles) > 0 {
		c.ActiveProfile = c.Profiles[0].Name
	}
	if c.ActiveProfile != "" && !names[c.ActiveProfile] {
		return fmt.Errorf("unknown telegram active_profile %q", c.ActiveProfile)
	}
	return nil
}

func normalizeProfileName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.TrimPrefix(name, "@")
	name = strings.TrimSpace(name)
	return name
}

func (c Config) profileIndex(name string) int {
	name = normalizeProfileName(name)
	for i := range c.Profiles {
		if normalizeProfileName(c.Profiles[i].Name) == name {
			return i
		}
	}
	return -1
}

func (c Config) activeIndex() int {
	return c.profileIndex(c.ActiveProfile)
}

func (c Config) activeProfile() (BotProfile, bool) {
	idx := c.activeIndex()
	if idx < 0 {
		return BotProfile{}, false
	}
	return c.Profiles[idx], true
}

func (p BotProfile) pairedChatIDs() []int64 {
	if p.Owner == nil || p.Owner.ChatID == 0 {
		return nil
	}
	return []int64{p.Owner.ChatID}
}

func (p BotProfile) isAllowed(userID int64) bool {
	return p.Owner.Matches(userID)
}

func (p *BotProfile) setOwner(userID int64, username string, chatID int64) {
	connect.SetOwner(&p.Owner, userID, username, chatID, time.Now())
}

func (p *BotProfile) touchOwner(userID int64, username string, chatID int64) {
	p.Owner.Touch(userID, username, chatID, time.Now())
}

func setupInstructions() string {
	return fmt.Sprintf(`Telegram is not configured.

1. Open @BotFather in Telegram.
2. Create a bot with /newbot.
3. Paste the token here:

/im connect telegram add <bot-token>

Config path: %s`, configPath())
}
