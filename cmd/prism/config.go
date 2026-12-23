package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/quota"
	"github.com/webvictim/prism/internal/scrub"
)

// configKeys is the set of keys `prism config set|unset` understands,
// used to build the usage strings.
var configKeys = []string{"proxy", "identity", "tbot.dir", "claude_forward_proxy_mode", "claude_auth", "model_discovery", "openai_chat_completions_shim", "anthropic_strip_fields", "anthropic_strip_tool_types", "openai_strip_fields", "openai_strip_tool_types", "router_allowed_hosts", "anthropic_max_effort", "circuit_breaker_tokens", "anthropic_test_model", "openai_test_model", "beam_mode", "auto_login", "beam_roles", "beam_scope", "beam_max", "skill_auto", "quota_limits", "statusline_auto", "statusline_beam", "auto_restart", "pi_route_own_models"}

// stripListField returns the config field behind a comma-separated
// comma-separated list key, or nil if key isn't one: the strip lists and
// router_allowed_hosts. Each adds to built-ins (internal/scrub's, the
// router's local names) and is read at daemon startup.
func stripListField(c *config.Config, key string) *[]string {
	switch key {
	case "anthropic_strip_fields":
		return &c.AnthropicStripFields
	case "anthropic_strip_tool_types":
		return &c.AnthropicStripToolTypes
	case "openai_strip_fields":
		return &c.OpenAIStripFields
	case "openai_strip_tool_types":
		return &c.OpenAIStripToolTypes
	case "router_allowed_hosts":
		return &c.RouterAllowedHosts
	}
	return nil
}

// splitList splits a comma-separated config value, dropping blanks.
func splitList(value string) []string {
	var items []string
	for s := range strings.SplitSeq(value, ",") {
		if s = strings.TrimSpace(s); s != "" {
			items = append(items, s)
		}
	}
	return items
}

// testModelField returns the config field behind a probe-model key.
func testModelField(c *config.Config, key string) *string {
	if key == "anthropic_test_model" {
		return &c.AnthropicTestModel
	}
	return &c.OpenAITestModel
}

// cmdConfig implements `prism config show | set <k> <v> | unset <k> | clear`.
//
// Keys currently understood: `proxy`, `identity`, `tbot.dir`,
// `claude_forward_proxy_mode`, `claude_auth`,
// `model_discovery`, `openai_chat_completions_shim`,
// the strip lists `{anthropic,openai}_strip_fields` (comma-separated
// top-level body fields) and `{anthropic,openai}_strip_tool_types`
// (comma-separated tool type prefixes), the effort cap
// `anthropic_max_effort`, the probe models
// `{anthropic,openai}_test_model`, `beam_mode`, and
// `pi_route_own_models`.
func cmdConfig(args []string) error {
	if wantsHelp(args) {
		return printCommandHelp("config")
	}
	if len(args) == 0 {
		args = []string{"show"}
	}
	switch args[0] {
	case "show":
		if err := noArgs("config show", args[1:]); err != nil {
			return err
		}
		return configShow()
	case "set":
		if len(args) != 3 {
			return fmt.Errorf("usage: prism config set <key> <value>  (keys: %s)", strings.Join(configKeys, ", "))
		}
		return configSet(args[1], args[2])
	case "unset":
		if len(args) != 2 {
			return fmt.Errorf("usage: prism config unset <key>  (keys: %s)", strings.Join(configKeys, ", "))
		}
		return configUnset(args[1])
	case "clear":
		if err := noArgs("config clear", args[1:]); err != nil {
			return err
		}
		return configClear()
	default:
		return fmt.Errorf("usage: prism config [show|set <k> <v>|unset <k>|clear]")
	}
}

func configShow() error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	p, _ := config.Path()
	fmt.Fprintf(os.Stderr, "config file: %s\n", p)
	b, _ := json.MarshalIndent(c, "", "  ")
	os.Stdout.Write(b)
	fmt.Println()
	return nil
}

func configSet(key, value string) error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	if key == "beam_roles" {
		roles := splitList(value)
		if len(roles) == 0 {
			return fmt.Errorf("beam_roles needs at least one comma-separated role; use unset for all your standing roles")
		}
		c.BeamRoles = roles
		if err := config.Save(c); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "prism: beam_roles=%s — beams prism starts from now on get only these roles; "+
			"one already running keeps its own. `prism beam test` checks they're enough for inference.\n", strings.Join(roles, ","))
		return nil
	}
	if field := stripListField(c, key); field != nil {
		// Replaces the configured list; the built-in lists in
		// internal/scrub always apply on top of it.
		var items []string
		for s := range strings.SplitSeq(value, ",") {
			if s = strings.TrimSpace(s); s != "" {
				items = append(items, s)
			}
		}
		if len(items) == 0 {
			return fmt.Errorf("%s needs at least one comma-separated entry; use unset to clear", key)
		}
		*field = items
		if err := config.Save(c); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "prism: %s=%s (restart the daemon to apply)\n", key, strings.Join(items, ","))
		return nil
	}
	switch key {
	case "proxy":
		c.Proxy = value
	case "identity":
		switch value {
		case "tsh", "tbot":
			c.Identity = value
		default:
			return fmt.Errorf("invalid identity %q (must be \"tsh\" or \"tbot\")", value)
		}
	case "tbot.dir":
		expanded, err := expandHome(value)
		if err != nil {
			return err
		}
		c.TbotDir = expanded
	case "claude_forward_proxy_mode":
		switch value {
		case "true", "1", "on":
			c.ClaudeForwardProxyMode = true
		case "false", "0", "off":
			c.ClaudeForwardProxyMode = false
		default:
			return fmt.Errorf("invalid value %q for claude_forward_proxy_mode (use true/false)", value)
		}
	case "claude_auth":
		if !slices.Contains(claudeAuthModes, value) {
			return fmt.Errorf("invalid value %q for claude_auth (use %s)", value, strings.Join(claudeAuthModes, "/"))
		}
		c.ClaudeAuth = value
	case "model_discovery":
		switch value {
		case "true", "1", "on":
			on := true
			c.ModelDiscovery = &on
		case "false", "0", "off":
			off := false
			c.ModelDiscovery = &off
		default:
			return fmt.Errorf("invalid value %q for model_discovery (use true/false)", value)
		}
	case "openai_chat_completions_shim":
		switch value {
		case "true", "1", "on":
			on := true
			c.OpenAIChatCompletionsShim = &on
		case "false", "0", "off":
			off := false
			c.OpenAIChatCompletionsShim = &off
		default:
			return fmt.Errorf("invalid value %q for openai_chat_completions_shim (use true/false)", value)
		}
	case "beam_mode":
		if !slices.Contains(config.BeamModes, value) {
			return fmt.Errorf("invalid value %q for beam_mode (use %s)", value, strings.Join(config.BeamModes, "/"))
		}
		c.BeamMode = value
		if err := config.Save(c); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "prism: beam_mode=%s — %s (a running daemon picks it up within a few seconds)\n", value, beamModeMeaning(value))
		return nil
	case "skill_auto":
		switch value {
		case "true", "1", "on":
			c.SkillAuto = nil
		case "false", "0", "off":
			off := false
			c.SkillAuto = &off
		default:
			return fmt.Errorf("invalid value %q for skill_auto (use true/false)", value)
		}
	case "beam_scope":
		switch value {
		case "session", "repo":
			c.BeamScope = value
		default:
			return fmt.Errorf("invalid value %q for beam_scope (use session/repo)", value)
		}
	case "beam_max":
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return fmt.Errorf("invalid value %q for beam_max (a number of beams, at least 1)", value)
		}
		c.BeamMax = n
	case "auto_login", "beam_auto_login": // the old name, from when only beams logged in
		switch value {
		case "true", "1", "on":
			c.AutoLogin = true
		case "false", "0", "off":
			c.AutoLogin = false
		default:
			return fmt.Errorf("invalid value %q for auto_login (use true/false)", value)
		}
	case "quota_limits":
		if _, err := quota.ParseLimits(value); err != nil {
			return fmt.Errorf("invalid value %q for quota_limits: %w", value, err)
		}
		c.QuotaLimits = strings.TrimSpace(value)
	case "statusline_auto":
		switch value {
		case "true", "1", "on":
			on := true
			c.StatuslineAuto = &on
		case "false", "0", "off":
			off := false
			c.StatuslineAuto = &off
		default:
			return fmt.Errorf("invalid value %q for statusline_auto (use true/false)", value)
		}
	case "statusline_beam":
		switch value {
		case "true", "1", "on":
			c.StatuslineBeam = "" // the default
		case "false", "0", "off":
			c.StatuslineBeam = config.StatuslineBeamOff
		case config.StatuslineBeamCluster:
			c.StatuslineBeam = value
		default:
			return fmt.Errorf("invalid value %q for statusline_beam (use %s)", value, strings.Join(config.StatuslineBeams, ", "))
		}
	case "auto_restart":
		switch value {
		case "true", "1", "on":
			on := true
			c.AutoRestart = &on
		case "false", "0", "off":
			off := false
			c.AutoRestart = &off
		default:
			return fmt.Errorf("invalid value %q for auto_restart (use true/false)", value)
		}
	case "circuit_breaker_tokens":
		if value == "off" {
			c.CircuitBreakerTokens = -1
			break
		}
		n, err := quota.ParseTokens(value)
		if err != nil {
			return fmt.Errorf("invalid value %q for circuit_breaker_tokens (a token count such as 500k, or off; unset for the default)", value)
		}
		c.CircuitBreakerTokens = int64(n)
	case "anthropic_max_effort":
		if !slices.Contains(scrub.EffortLevels, value) {
			return fmt.Errorf("invalid value %q for anthropic_max_effort (use one of %s; unset for no cap)", value, strings.Join(scrub.EffortLevels, ", "))
		}
		c.AnthropicMaxEffort = value
		if err := config.Save(c); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "prism: %s=%s (restart the daemon to apply)\n", key, value)
		return nil
	case "pi_route_own_models":
		switch value {
		case "true", "1", "on":
			c.PiRouteOwnModels = true
		case "false", "0", "off":
			c.PiRouteOwnModels = false
		default:
			return fmt.Errorf("invalid value %q for pi_route_own_models (use true/false)", value)
		}
	case "anthropic_test_model", "openai_test_model":
		// No validation beyond non-empty: which names the gateway serves
		// is its configuration, and prism test reports a refused one.
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s needs a model id; use unset to restore the default", key)
		}
		*testModelField(c, key) = strings.TrimSpace(value)
	default:
		return fmt.Errorf("unknown config key %q (known: %s)", key, strings.Join(configKeys, ", "))
	}
	if err := config.Save(c); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "prism: %s=%s\n", key, value)
	if key == "proxy" || key == "identity" {
		fmt.Fprintln(os.Stderr, "prism: a running daemon keeps the old one until restarted: `prism down && prism up`")
	}
	return nil
}

func configUnset(key string) error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	switch key {
	case "proxy":
		c.Proxy = ""
	case "identity":
		c.Identity = ""
	case "tbot.dir":
		c.TbotDir = ""
	case "claude_forward_proxy_mode":
		c.ClaudeForwardProxyMode = false
	case "claude_auth":
		// Empty restores the default (auto).
		c.ClaudeAuth = ""
	case "model_discovery":
		c.ModelDiscovery = nil
	case "openai_chat_completions_shim":
		// nil restores the default (enabled).
		c.OpenAIChatCompletionsShim = nil
	case "beam_mode":
		// Empty restores the default: required, or off on an unmigrated
		// tbot machine.
		c.BeamMode = ""
	case "auto_login", "beam_auto_login":
		c.AutoLogin = false
	case "beam_roles":
		// nil restores tsh's default: all the user's standing roles.
		c.BeamRoles = nil
	case "beam_scope":
		c.BeamScope = ""
	case "skill_auto":
		c.SkillAuto = nil
	case "beam_max":
		c.BeamMax = 0
	case "quota_limits":
		// Empty restores the defaults (internal/quota).
		c.QuotaLimits = ""
	case "statusline_auto":
		// nil restores the default (on).
		c.StatuslineAuto = nil
	case "statusline_beam":
		c.StatuslineBeam = ""
	case "auto_restart":
		// nil restores the default (on).
		c.AutoRestart = nil
	case "circuit_breaker_tokens":
		// Zero is the default.
		c.CircuitBreakerTokens = 0
	case "anthropic_max_effort":
		// Empty is no cap.
		c.AnthropicMaxEffort = ""
	case "pi_route_own_models":
		c.PiRouteOwnModels = false
	case "anthropic_test_model", "openai_test_model":
		// Empty restores the built-in default.
		*testModelField(c, key) = ""
	default:
		field := stripListField(c, key)
		if field == nil {
			return fmt.Errorf("unknown config key %q (known: %s)", key, strings.Join(configKeys, ", "))
		}
		*field = nil
	}
	if err := config.Save(c); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "prism: unset %s\n", key)
	return nil
}

func configClear() error {
	p, err := config.Path()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	fmt.Fprintln(os.Stderr, "prism: config cleared")
	return nil
}
