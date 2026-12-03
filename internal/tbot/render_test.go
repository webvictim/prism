package tbot

import (
	"strings"
	"testing"
)

func TestRenderTbotYAML(t *testing.T) {
	got := string(RenderTbotYAML(TbotYAMLOpts{
		TokenName:          "prism-bot",
		RegistrationSecret: "deadbeef",
		StoragePath:        "/Users/gus/.config/prism/tbot/storage",
		Services: []AppTunnelService{
			{Name: AppTunnelServiceName, AppName: "agile-grid-72ae", Port: 7331},
		},
		ProxyServer: "odd-firefly.beams.sh:443",
	}))
	mustContainAll(t, got, []string{
		"version: v2",
		"token: prism-bot",
		"join_method: bound_keypair",
		"registration_secret: deadbeef",
		"path: /Users/gus/.config/prism/tbot/storage",
		"type: application-tunnel",
		"name: " + AppTunnelServiceName,
		"app_name: agile-grid-72ae",
		"listen: tcp://127.0.0.1:7331",
		"proxy_server: odd-firefly.beams.sh:443",
	})
}

func TestRenderTbotYAMLMultiService(t *testing.T) {
	got := string(RenderTbotYAML(TbotYAMLOpts{
		TokenName:          "prism-bot",
		RegistrationSecret: "deadbeef",
		StoragePath:        "/tmp/storage",
		Services: []AppTunnelService{
			{Name: AppTunnelServiceName, AppName: "agile-grid-72ae", Port: 7334},
			{Name: OpenAITunnelServiceName, AppName: "openai", Port: 7335},
		},
		ProxyServer: "odd-firefly.beams.sh:443",
	}))
	mustContainAll(t, got, []string{
		"name: " + AppTunnelServiceName,
		"app_name: agile-grid-72ae",
		"listen: tcp://127.0.0.1:7334",
		"name: " + OpenAITunnelServiceName,
		"app_name: openai",
		"listen: tcp://127.0.0.1:7335",
	})
}

func TestRenderRoleYAML(t *testing.T) {
	got := string(RenderRoleYAML(RoleYAMLOpts{
		RoleName: "prism-bot-role-athena",
	}))
	mustContainAll(t, got, []string{
		"kind: role",
		"name: prism-bot-role-athena",
		`"teleport.internal/beams/app-type": "llm"`,
	})
}

func TestRenderTokenYAML(t *testing.T) {
	got := string(RenderTokenYAML(TokenYAMLOpts{
		TokenName: "prism-bot-token",
		BotName:   "prism-bot",
	}))
	mustContainAll(t, got, []string{
		"kind: token",
		"name: prism-bot-token",
		"bot_name: prism-bot",
		"join_method: bound_keypair",
		"roles: [Bot]",
	})
}

func TestRenderBotYAML(t *testing.T) {
	got := string(RenderBotYAML(BotYAMLOpts{
		BotName:  "prism-bot",
		RoleName: "prism-bot-role",
	}))
	mustContainAll(t, got, []string{
		"kind: bot",
		"name: prism-bot",
		"roles: ['prism-bot-role']",
	})
	if strings.Contains(got, "labels:") {
		t.Errorf("labels rendered with no machine:\n%s", got)
	}

	// Quoted, or YAML reads an all-digit hash as a number.
	got = string(RenderBotYAML(BotYAMLOpts{BotName: "prism-bot", RoleName: "r", Machine: "0123456789012345"}))
	mustContainAll(t, got, []string{"  labels:\n    " + MachineLabel + `: "0123456789012345"` + "\n"})
}

// The label is public to anyone who can list the cluster's bots, so it
// must not carry the machine id itself.
func TestMachineHash(t *testing.T) {
	id := "b7bef358f2eb4182bdd777bf7f9b5908"
	h := MachineHash(id)
	if len(h) != 16 || strings.Contains(id, h) || h != MachineHash(id) || h == MachineHash(id+"x") {
		t.Errorf("MachineHash(%q) = %q", id, h)
	}
	if MachineHash("") != "" {
		t.Error("an unreadable machine id got a hash")
	}
}

func mustContainAll(t *testing.T, got string, wants []string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("rendered output missing %q\nfull output:\n%s", w, got)
		}
	}
}

// The identity output is what lets prism list the cluster's models with no
// tsh login. Its lifetime is its own and short, because unlike the tunnel
// ports the file works from another machine too.
func TestRenderTbotYAMLIdentityOutput(t *testing.T) {
	opts := TbotYAMLOpts{
		TokenName:   "prism-bot",
		StoragePath: "/tmp/storage",
		Services:    []AppTunnelService{{Name: AppTunnelServiceName, AppName: "anthropic", Port: 7333}},
		ProxyServer: "odd-firefly.beams.sh:443",
	}
	if got := string(RenderTbotYAML(opts)); strings.Contains(got, "type: identity") {
		t.Errorf("an identity output was rendered without being asked for:\n%s", got)
	}

	opts.IdentityOutput = "/tmp/tbot/tsh-identity"
	got := string(RenderTbotYAML(opts))
	mustContainAll(t, got, []string{
		"  - type: identity\n    name: " + IdentityServiceName + "\n",
		"    destination:\n      type: directory\n      path: /tmp/tbot/tsh-identity\n",
		`    ssh_config: "off"`,
		"    credential_ttl: 20m0s\n",
		"    renewal_interval: 10m0s\n",
		// The bot's own lifetime is untouched.
		"\ncredential_ttl: 12h0m0s\n",
	})
}
