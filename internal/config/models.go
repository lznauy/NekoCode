package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode"

	"nekocode/protocol"
	modelcatalog "nekocode/provider/catalog"
)

type ProviderConfig protocol.ProviderConfig

type ModelDefinition = protocol.ModelDefinition

func (c *Config) UnmarshalJSON(data []byte) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("configuration must be a JSON object")
	}
	type plain Config
	next := plain(*c)
	fields, err := configFields(data)
	if err != nil {
		return err
	}
	if _, supplied := fields["providers"]; supplied {
		// Provider entries are complete connection definitions. JSON slice
		// decoding otherwise reuses previous elements and their omitted fields.
		next.Providers = nil
		if _, activeSupplied := fields["active"]; !activeSupplied {
			next.Active = ""
		}
	}
	if fields["image_gen_models"] {
		next.ImageGenModels = nil
	}
	// Supplied sections replace their old values. Starting them fresh also
	// prevents a rejected decode from modifying the receiver through aliases.
	if fields["image_understand_models"] {
		next.ImageUnderstandModels = nil
	}
	if fields["workspaces"] {
		next.Workspaces = nil
	}
	if fields["permissions"] {
		next.Permissions = nil
	}
	if fields["jev"] {
		next.Jev = nil
	}
	if err := decodeConfigJSON(data, &next); err != nil {
		return err
	}
	*c = Config(next)
	return nil
}

// Match field names exactly before decoding: encoding/json otherwise accepts
// case variants and silently applies duplicate fields in sequence.
var configFieldNames = func() map[string]bool {
	allowed := make(map[string]bool)
	typ := reflect.TypeOf(Config{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		allowed[name] = true
	}
	return allowed
}()

func configFields(data []byte) (map[string]bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	fields := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok || !configFieldNames[name] {
			return nil, fmt.Errorf("unknown field %q", token)
		}
		if _, duplicate := fields[name]; duplicate {
			return nil, fmt.Errorf("duplicate configuration field %q", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields[name] = true
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return fields, nil
}

// Resolve returns an independent runtime configuration with a qualified name.
func (p ProviderConfig) Resolve(m ModelDefinition) ModelConfig {
	protocol := m.Protocol
	if protocol == "" {
		protocol = p.Protocol
	}
	var vision *bool
	if m.Vision != nil {
		value := *m.Vision
		vision = &value
	}
	return ModelConfig{
		Name: p.Name + "/" + m.LocalName(), Provider: p.Name,
		APIKey: p.APIKey, BaseURL: p.BaseURL, Protocol: protocol,
		Model: m.Model, BaseModel: m.BaseModel, ReasoningEffort: m.ReasoningEffort,
		ContextWindow: m.ContextWindow, MaxTokens: m.MaxTokens, Vision: vision,
	}
}

// Provider names cannot contain slashes. A model's local name can.
func (c *Config) findModel(name string) (*ProviderConfig, *ModelDefinition) {
	provider, local, qualified := strings.Cut(name, "/")
	if !qualified {
		return nil, nil
	}
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Name != provider {
			continue
		}
		for j := range p.Models {
			if p.Models[j].LocalName() == local {
				return p, &p.Models[j]
			}
		}
	}
	return nil, nil
}

func (c *Config) resolveProfile(p ProviderConfig, m ModelDefinition) ModelConfig {
	model := p.Resolve(m)
	model.catalog = c.Catalog
	if model.catalog == nil {
		model.catalog = modelcatalog.Bundled()
	}
	return model
}

func (c *Config) modelCount() int {
	n := 0
	for i := range c.Providers {
		n += len(c.Providers[i].Models)
	}
	return n
}

func (c Config) AllModels() []ModelConfig {
	count := c.modelCount()
	if count == 0 {
		return nil
	}
	models := make([]ModelConfig, 0, count)
	for _, p := range c.Providers {
		for _, m := range p.Models {
			models = append(models, c.resolveProfile(p, m))
		}
	}
	return models
}

func (c *Config) AllModelNames() []string {
	names := make([]string, 0, c.modelCount())
	for _, p := range c.Providers {
		for _, m := range p.Models {
			names = append(names, p.Name+"/"+m.LocalName())
		}
	}
	return names
}

// ActiveModelConfig uses the first available model when no selection resolves.
func (c *Config) ActiveModelConfig() ModelConfig {
	if model, ok := c.LookupModelConfig(c.Active); ok {
		return model
	}
	for _, p := range c.Providers {
		if len(p.Models) > 0 {
			return c.resolveProfile(p, p.Models[0])
		}
	}
	return ModelConfig{}
}

func (c *Config) LookupModelConfig(name string) (ModelConfig, bool) {
	p, m := c.findModel(name)
	if m == nil {
		return ModelConfig{}, false
	}
	return c.resolveProfile(*p, *m), true
}

func (c *Config) SwitchModel(name string) bool {
	if _, model := c.findModel(name); model == nil {
		return false
	}
	c.Active = name
	return true
}

func (c *Config) SetModelReasoning(name, effort string) bool {
	_, model := c.findModel(name)
	if model == nil {
		return false
	}
	model.ReasoningEffort = effort
	return true
}

func validModelName(name string) bool {
	return name != "" && strings.IndexFunc(name, unicode.IsSpace) < 0
}

func validProtocol(protocol string) bool {
	return protocol == "" || protocol == "openai" || protocol == "openai-responses" || protocol == "anthropic"
}

// validateProviders has already normalized each provider and required at
// least one model per provider. Only the two selected names need resolving.
func (c *Config) validateSelection() error {
	c.Active = strings.TrimSpace(c.Active)
	if c.Active == "" {
		first := &c.Providers[0]
		c.Active = first.Name + "/" + first.Models[0].LocalName()
	} else if _, model := c.findModel(c.Active); model == nil {
		return fmt.Errorf("active model %q does not exist; use provider/model", c.Active)
	}
	c.CompactionModel = strings.TrimSpace(c.CompactionModel)
	if c.CompactionModel != "" {
		if _, model := c.findModel(c.CompactionModel); model == nil {
			return fmt.Errorf("compaction model %q does not exist; use provider/model", c.CompactionModel)
		}
	}
	return nil
}

func (c *Config) validateProviders() error {
	if len(c.Providers) == 0 {
		return fmt.Errorf("at least one provider with a model is required")
	}
	seen := make(map[string]bool, len(c.Providers))
	for i := range c.Providers {
		p := &c.Providers[i]
		p.Name = strings.TrimSpace(p.Name)
		p.BaseURL = strings.TrimSpace(p.BaseURL)
		p.APIKey = strings.TrimSpace(p.APIKey)
		p.Protocol = strings.TrimSpace(p.Protocol)
		if !validModelName(p.Name) || strings.Contains(p.Name, "/") {
			return fmt.Errorf("provider #%d name must be nonempty and contain no whitespace or slash", i+1)
		}
		if seen[p.Name] {
			return fmt.Errorf("duplicate provider name %q", p.Name)
		}
		seen[p.Name] = true
		if !validProtocol(p.Protocol) {
			return fmt.Errorf("provider %q protocol must be openai, openai-responses, or anthropic", p.Name)
		}
		if len(p.Models) == 0 {
			return fmt.Errorf("provider %q must contain at least one model", p.Name)
		}
		if err := c.validateProviderModels(p); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validateProviderModels(p *ProviderConfig) error {
	models := make(map[string]bool, len(p.Models))
	for j := range p.Models {
		m := &p.Models[j]
		m.Name = strings.TrimSpace(m.Name)
		m.Model = strings.TrimSpace(m.Model)
		m.BaseModel = strings.TrimSpace(m.BaseModel)
		m.Protocol = strings.TrimSpace(m.Protocol)
		m.ReasoningEffort = strings.ToLower(strings.TrimSpace(m.ReasoningEffort))
		if !validModelName(m.Model) {
			return fmt.Errorf("provider %q model #%d requires a model ID without whitespace", p.Name, j+1)
		}
		if m.BaseModel != "" && !validModelName(m.BaseModel) {
			return fmt.Errorf("provider %q model #%d base_model must not contain whitespace", p.Name, j+1)
		}
		name := m.LocalName()
		if !validModelName(name) {
			return fmt.Errorf("provider %q model #%d has an invalid name", p.Name, j+1)
		}
		if models[name] {
			return fmt.Errorf("duplicate model name %q in provider %q", name, p.Name)
		}
		models[name] = true
		if !validProtocol(m.Protocol) {
			return fmt.Errorf("model %q protocol must be openai, openai-responses, or anthropic", p.Name+"/"+name)
		}
		if m.ContextWindow < 0 {
			return fmt.Errorf("model %q context_window must not be negative", p.Name+"/"+name)
		}
		if m.MaxTokens < 0 {
			return fmt.Errorf("model %q max_tokens must not be negative", p.Name+"/"+name)
		}
		// Auto is accepted for every model and needs no catalog lookup.
		if automaticEffort(m.ReasoningEffort) {
			continue
		}
		resolved := c.resolveProfile(*p, *m)
		capability := ReasoningCapabilityFor(resolved)
		if !capability.Supports(m.ReasoningEffort) {
			return fmt.Errorf("model %q reasoning_effort must be one of %s", resolved.Name, strings.Join(capability.Values(), ", "))
		}
	}
	return nil
}

func decodeConfigJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON value")
	}
	return nil
}
