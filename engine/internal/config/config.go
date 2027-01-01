package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	RuleAtMostOnce  = "at_most_once"
	RuleExactlyOnce = "exactly_once"
	RuleFinalState  = "final_state"

	EventPaymentSucceeded = "payment.succeeded"
	EventPaymentRefunded  = "payment.refunded"
)

type Config struct {
	Target       string `yaml:"target"`
	SecretEnv    string `yaml:"secret_env"`
	Reset        string `yaml:"reset"`
	State        string `yaml:"state"`
	Health       string `yaml:"health"`
	Sink         string `yaml:"sink"`
	CrashService string `yaml:"crash_service"`
	Events       string `yaml:"events"`
	Rules        []Rule `yaml:"rules"`
}

type Rule struct {
	Type   string   `yaml:"type"`
	Effect string   `yaml:"effect"`
	Key    string   `yaml:"key"`
	Only   []string `yaml:"only"`
	Path   string   `yaml:"path"`
	Equals any      `yaml:"equals"`
}

type EventData struct {
	OrderID     string `json:"order_id"`
	AmountCents int64  `json:"amount_cents"`
}

type Event struct {
	ID   string          `json:"id"`
	Type string          `json:"type"`
	Data EventData       `json:"data"`
	Raw  json.RawMessage `json:"-"`
}

// LoadConfig reads, strictly parses, and validates a redeliver.yaml file.
// Relative event file paths are resolved relative to the config file directory.
func LoadConfig(path string) (*Config, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("config path is empty")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}

	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("parse config %q: file is empty", path)
		}
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}

	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("parse config %q: unexpected second YAML document", path)
		}
		return nil, fmt.Errorf("parse config %q: trailing content: %w", path, err)
	}

	if err := validateConfig(&cfg, path); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func validateConfig(cfg *Config, configPath string) error {
	urls := []struct {
		field string
		value string
	}{
		{"target", cfg.Target},
		{"reset", cfg.Reset},
		{"state", cfg.State},
		{"health", cfg.Health},
	}
	for _, u := range urls {
		if err := validateHTTPURL(u.field, u.value); err != nil {
			return err
		}
	}

	if err := validateEnvName("secret_env", cfg.SecretEnv); err != nil {
		return err
	}

	if err := validateSinkAddress("sink", cfg.Sink); err != nil {
		return err
	}

	if strings.TrimSpace(cfg.CrashService) == "" {
		return errors.New("field \"crash_service\" is required")
	}

	if strings.TrimSpace(cfg.Events) == "" {
		return errors.New("field \"events\" is required")
	}
	if !filepath.IsAbs(cfg.Events) {
		cfg.Events = filepath.Join(filepath.Dir(configPath), cfg.Events)
	}
	cfg.Events = filepath.Clean(cfg.Events)

	if len(cfg.Rules) == 0 {
		return errors.New("field \"rules\" must contain at least one rule")
	}
	for i, r := range cfg.Rules {
		if err := validateRule(i, r); err != nil {
			return err
		}
	}

	return nil
}

func validateHTTPURL(field, raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("field %q is required", field)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("field %q is not a valid URL %q: %w", field, raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("field %q must use http or https scheme, got %q", field, u.Scheme)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return fmt.Errorf("field %q must include a host: %q", field, raw)
	}
	if strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("field %q has empty port in %q", field, raw)
	}
	if portStr := u.Port(); portStr != "" {
		if err := validatePort(field, portStr); err != nil {
			return err
		}
	}
	return nil
}

func validateEnvName(field, name string) error {
	if name == "" {
		return fmt.Errorf("field %q is required", field)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return fmt.Errorf("field %q must be a valid environment variable name, got %q", field, name)
		}
		if !isLetter && !isDigit {
			return fmt.Errorf("field %q must be a valid environment variable name, got %q", field, name)
		}
	}
	return nil
}

func validateSinkAddress(field, addr string) error {
	if strings.TrimSpace(addr) == "" {
		return fmt.Errorf("field %q is required", field)
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("field %q must be host:port, got %q: %w", field, addr, err)
	}
	if strings.TrimSpace(host) == "" {
		return fmt.Errorf("field %q must include a host in %q", field, addr)
	}
	if err := validatePort(field, portStr); err != nil {
		return err
	}
	return nil
}

func validatePort(field, portStr string) error {
	if portStr == "" {
		return fmt.Errorf("field %q has invalid port %q (expected 1-65535)", field, portStr)
	}
	for i := 0; i < len(portStr); i++ {
		if portStr[i] < '0' || portStr[i] > '9' {
			return fmt.Errorf("field %q has invalid port %q (expected 1-65535)", field, portStr)
		}
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("field %q has invalid port %q (expected 1-65535)", field, portStr)
	}
	return nil
}

func validateRule(index int, r Rule) error {
	switch r.Type {
	case RuleAtMostOnce:
		if strings.TrimSpace(r.Effect) == "" {
			return fmt.Errorf("rules[%d] (%s): field \"effect\" is required", index, r.Type)
		}
		if strings.TrimSpace(r.Key) == "" {
			return fmt.Errorf("rules[%d] (%s): field \"key\" is required", index, r.Type)
		}
		if r.Path != "" || r.Equals != nil || r.Only != nil {
			return fmt.Errorf("rules[%d] (%s): only fields effect and key are allowed", index, r.Type)
		}
	case RuleExactlyOnce:
		if strings.TrimSpace(r.Effect) == "" {
			return fmt.Errorf("rules[%d] (%s): field \"effect\" is required", index, r.Type)
		}
		if strings.TrimSpace(r.Key) == "" {
			return fmt.Errorf("rules[%d] (%s): field \"key\" is required", index, r.Type)
		}
		for j, id := range r.Only {
			if strings.TrimSpace(id) == "" {
				return fmt.Errorf("rules[%d] (%s): only[%d] must be non-empty", index, r.Type, j)
			}
		}
		if r.Path != "" || r.Equals != nil {
			return fmt.Errorf("rules[%d] (%s): fields path and equals are not allowed", index, r.Type)
		}
	case RuleFinalState:
		if strings.TrimSpace(r.Path) == "" {
			return fmt.Errorf("rules[%d] (%s): field \"path\" is required", index, r.Type)
		}
		if r.Equals == nil {
			return fmt.Errorf("rules[%d] (%s): field \"equals\" is required", index, r.Type)
		}
		if r.Effect != "" || r.Key != "" || r.Only != nil {
			return fmt.Errorf("rules[%d] (%s): only fields path and equals are allowed", index, r.Type)
		}
	case "":
		return fmt.Errorf("rules[%d]: field \"type\" is required", index)
	default:
		return fmt.Errorf("rules[%d]: unknown rule type %q", index, r.Type)
	}
	return nil
}

type rawEventData struct {
	OrderID     string `json:"order_id"`
	AmountCents *int64 `json:"amount_cents"`
}

type rawEvent struct {
	ID   string        `json:"id"`
	Type string        `json:"type"`
	Data *rawEventData `json:"data"`
}

// LoadEvents reads and validates a JSONL events file in deterministic line order.
// Each returned Event preserves its original trimmed JSON bytes in Raw.
func LoadEvents(path string) ([]Event, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("events path is empty")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read events %q: %w", path, err)
	}

	lines := bytes.Split(data, []byte("\n"))
	events := make([]Event, 0, len(lines))
	seenIDs := make(map[string]int, len(lines))

	for i, rawLine := range lines {
		lineNum := i + 1
		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) == 0 {
			continue
		}

		ev, err := parseEventLine(trimmed, path, lineNum)
		if err != nil {
			return nil, err
		}
		if prevLine, exists := seenIDs[ev.ID]; exists {
			return nil, fmt.Errorf("events %q line %d: duplicate event id %q (first seen on line %d)", path, lineNum, ev.ID, prevLine)
		}
		seenIDs[ev.ID] = lineNum
		events = append(events, ev)
	}

	if len(events) == 0 {
		return nil, fmt.Errorf("events %q: file contains no events", path)
	}

	return events, nil
}

func parseEventLine(line []byte, path string, lineNum int) (Event, error) {
	var parsed rawEvent
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil {
		return Event{}, fmt.Errorf("events %q line %d: invalid JSON: %w", path, lineNum, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return Event{}, fmt.Errorf("events %q line %d: unexpected trailing JSON value", path, lineNum)
		}
		return Event{}, fmt.Errorf("events %q line %d: invalid trailing content: %w", path, lineNum, err)
	}

	if strings.TrimSpace(parsed.ID) == "" {
		return Event{}, fmt.Errorf("events %q line %d: field \"id\" is required", path, lineNum)
	}
	if parsed.Type != EventPaymentSucceeded && parsed.Type != EventPaymentRefunded {
		return Event{}, fmt.Errorf("events %q line %d: unknown event type %q", path, lineNum, parsed.Type)
	}
	if parsed.Data == nil {
		return Event{}, fmt.Errorf("events %q line %d: field \"data\" is required", path, lineNum)
	}
	if strings.TrimSpace(parsed.Data.OrderID) == "" {
		return Event{}, fmt.Errorf("events %q line %d: field \"data.order_id\" is required", path, lineNum)
	}
	if parsed.Data.AmountCents == nil {
		return Event{}, fmt.Errorf("events %q line %d: field \"data.amount_cents\" is required", path, lineNum)
	}
	if *parsed.Data.AmountCents <= 0 {
		return Event{}, fmt.Errorf("events %q line %d: field \"data.amount_cents\" must be positive, got %d", path, lineNum, *parsed.Data.AmountCents)
	}

	rawCopy := make([]byte, len(line))
	copy(rawCopy, line)

	return Event{
		ID:   parsed.ID,
		Type: parsed.Type,
		Data: EventData{
			OrderID:     parsed.Data.OrderID,
			AmountCents: *parsed.Data.AmountCents,
		},
		Raw: json.RawMessage(rawCopy),
	}, nil
}
