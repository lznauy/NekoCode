package a2a

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// Read the routing fields and authentication alternatives used for outbound calls.
// An OAuth-only alternative stays in the requirements even when the client uses
// a different scheme; its provider-specific flow details are not needed here.
func readAgentCard(r io.Reader) (*a2a.AgentCard, error) {
	var fields struct {
		Description          string                       `json:"description"`
		Name                 string                       `json:"name"`
		Capabilities         a2a.AgentCapabilities        `json:"capabilities"`
		Interfaces           []*a2a.AgentInterface        `json:"supportedInterfaces"`
		DefaultOutputModes   []string                     `json:"defaultOutputModes"`
		DefaultInputModes    []string                     `json:"defaultInputModes"`
		Skills               []a2a.AgentSkill             `json:"skills"`
		SecurityRequirements []map[string]json.RawMessage `json:"securityRequirements"`
		Security             json.RawMessage              `json:"security"`
		Schemes              map[a2a.SecuritySchemeName]struct {
			MTLS   *struct{}                   `json:"mtlsSecurityScheme"`
			OAuth2 *struct{}                   `json:"oauth2SecurityScheme"`
			Type   json.RawMessage             `json:"type"`
			Key    *a2a.APIKeySecurityScheme   `json:"apiKeySecurityScheme"`
			HTTP   *a2a.HTTPAuthSecurityScheme `json:"httpAuthSecurityScheme"`
		} `json:"securitySchemes"`
	}
	data, err := io.ReadAll(r) // discoveryClient bounds the response body
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	card := &a2a.AgentCard{
		Name:                fields.Name,
		Description:         fields.Description,
		DefaultInputModes:   fields.DefaultInputModes,
		DefaultOutputModes:  fields.DefaultOutputModes,
		Skills:              fields.Skills,
		Capabilities:        fields.Capabilities,
		SupportedInterfaces: fields.Interfaces,
		SecuritySchemes:     make(a2a.NamedSecuritySchemes),
	}
	for name, scheme := range fields.Schemes {
		switch {
		case scheme.Type != nil:
			return nil, fmt.Errorf("invalid securitySchemes entry %q: expected an A2A 1.0 security scheme", name)
		case scheme.HTTP != nil:
			card.SecuritySchemes[name] = *scheme.HTTP
		case scheme.Key != nil:
			card.SecuritySchemes[name] = *scheme.Key
		case scheme.OAuth2 != nil:
			card.SecuritySchemes[name] = a2a.OAuth2SecurityScheme{}
		case scheme.MTLS != nil:
			card.SecuritySchemes[name] = a2a.MutualTLSSecurityScheme{}
		}
	}
	if fields.Security != nil {
		return nil, fmt.Errorf("unsupported Agent Card field security; expected securityRequirements")
	}
	// Each v1 alternative wraps its required schemes. Never turn a malformed entry into anonymous access.
	for _, opt := range fields.SecurityRequirements {
		if opt != nil && len(opt) == 0 {
			card.SecurityRequirements = append(card.SecurityRequirements, a2a.SecurityRequirements{})
			continue // Explicit anonymous alternative.
		}
		if len(opt) != 1 || opt["schemes"] == nil || string(opt["schemes"]) == "null" {
			return nil, fmt.Errorf("invalid securityRequirements entry (expected a schemes map)")
		}
		schemes, err := decodeSchemes(opt["schemes"])
		if err != nil {
			return nil, fmt.Errorf("invalid securityRequirements schemes: %w", err)
		}
		card.SecurityRequirements = append(card.SecurityRequirements, schemes)
	}
	if len(fields.Interfaces) == 0 {
		return nil, fmt.Errorf("expected supportedInterfaces for A2A 1.0")
	}
	return card, nil
}

// In v1 each named scheme carries a StringList. ProtoJSON omits an empty list.
func decodeSchemes(raw json.RawMessage) (a2a.SecurityRequirements, error) {
	var entries map[a2a.SecuritySchemeName]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	schemes := make(a2a.SecurityRequirements, len(entries))
	for name, fields := range entries {
		var scopes []string
		if fields == nil {
			return nil, fmt.Errorf("expected a scope list for %q", name)
		}
		if len(fields) > 0 && (len(fields) != 1 || json.Unmarshal(fields["list"], &scopes) != nil || scopes == nil) {
			return nil, fmt.Errorf("invalid scope list for %q", name)
		}
		schemes[name] = scopes
	}
	return schemes, nil
}

// Only enforce a format when every skill explicitly uses the same basic input
// type (by override or inheritance). Other MIME types and wildcards may have
// peer-specific mappings to A2A parts.
func soleInputMode(card *a2a.AgentCard) string {
	basicMode := func(modes []string) string {
		var mode string
		for _, raw := range modes {
			m, _, err := mime.ParseMediaType(raw)
			if err != nil || (m != "text/plain" && m != "application/json") || (mode != "" && mode != m) {
				return ""
			}
			mode = m
		}
		return mode
	}
	fallback := basicMode(card.DefaultInputModes)
	if len(card.Skills) == 0 {
		return fallback
	}
	var common string
	for _, skill := range card.Skills {
		mode := fallback
		if len(skill.InputModes) > 0 {
			mode = basicMode(skill.InputModes)
		}
		if mode == "" || (common != "" && common != mode) {
			return ""
		}
		common = mode
	}
	return common
}
