package wecom

import (
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"time"

	"nekocode/interaction/connect"
)

const (
	section    = "wecom"
	pairingTTL = connect.DefaultPairingTTL
)

var configMu sync.Mutex

// Config is the persisted configuration for one WeCom intelligent robot.
type Config struct {
	snapshot  *connect.SectionVersion
	PairingID string                 `json:"pairing_id,omitempty"`
	BotID     string                 `json:"bot_id,omitempty"`
	Secret    string                 `json:"secret,omitempty"`
	Owner     *connect.Owner[string] `json:"owner,omitempty"`
	connect.Pairing
}

func (c Config) configured() bool {
	return strings.TrimSpace(c.BotID) != "" && strings.TrimSpace(c.Secret) != ""
}

func (c Config) isAllowed(userID string) bool { return c.Owner.Matches(userID) }

func (c *Config) finishPairing(userID, chatID string) {
	connect.SetOwner(&c.Owner, userID, "", chatID, time.Now())
	c.PairingID = rand.Text()
	c.Clear()
}

func (c *Config) unpair() {
	c.Owner = nil
	c.PairingID = ""
	c.Clear()
}

// Legacy paired configs have an empty pairing ID. Every new binding gets
// a distinct ID, including when the same owner pairs again in the same second.
type deliveryBinding struct{ bot, owner, pairing string }

func (c Config) deliveryBinding() deliveryBinding {
	if c.Owner.IsZero() {
		return deliveryBinding{}
	}
	return deliveryBinding{bot: c.BotID, owner: c.Owner.UserID, pairing: c.PairingID}
}

func (b deliveryBinding) current() (bool, error) {
	cfg, err := loadConfig()
	return err == nil && b.owner != "" && cfg.deliveryBinding() == b, err
}

func (c *Config) touchOwner(userID, chatID string) {
	c.Owner.Touch(userID, "", chatID, time.Now())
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
	cfg.BotID = strings.TrimSpace(cfg.BotID)
	cfg.Secret = strings.TrimSpace(cfg.Secret)
	cfg.snapshot = version
	return cfg, nil
}

// Save is a compare-and-swap: authorization and mutations share the same
// revision, so delayed messages and commands cannot overwrite revocations.
func saveConfig(cfg Config) error {
	configMu.Lock()
	defer configMu.Unlock()
	return saveConfigLocked(cfg)
}

func saveConfigLocked(cfg Config) error {
	return connect.DefaultFileStore().SaveVersioned(section, cfg, cfg.snapshot)
}

func setupInstructions() string {
	return fmt.Sprintf(`WeCom is not configured.

1. 在企业微信管理后台创建“智能机器人”，选择 API 模式和长连接。
2. 获取 Bot ID 和 Secret。
3. 在这里配置：

/im connect wecom add <bot-id> <secret>

Config path: %s`, connect.DefaultFileStore().Path())
}

// prepareMessage serializes authorization and owner metadata with config edits.
// Concurrent messages must not invalidate each other's authorization snapshots.
func prepareMessage(userID, chatID, text string) (Config, bool, error) {
	configMu.Lock()
	defer configMu.Unlock()
	cfg, err := loadConfigLocked()
	if err != nil {
		return Config{}, false, err
	}
	paired := false
	if cfg.isAllowed(userID) {
		cfg.touchOwner(userID, chatID)
	} else if cfg.Valid(text, time.Now().Unix()) {
		cfg.finishPairing(userID, chatID)
		paired = true
	} else {
		return cfg, false, nil
	}
	if err := saveConfigLocked(cfg); err != nil {
		return Config{}, false, err
	}
	return cfg, paired, nil
}
