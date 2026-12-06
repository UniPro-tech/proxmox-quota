package config

import "testing"

func TestOriginDelimiters(t *testing.T) {
	for _, tc := range []struct {
		origin string
		valid  bool
	}{
		{"https://pve.example.invalid", true},
		{"https://pve.example.invalid/", true},
		{"https://pve.example.invalid?", false},
		{"https://pve.example.invalid/#", false},
		{"https://pve.example.invalid/?#", false},
	} {
		if got := validEndpoint(tc.origin, false, true); got != tc.valid {
			t.Errorf("validEndpoint(%q) = %v, want %v", tc.origin, got, tc.valid)
		}
	}
}

func TestPoolProvisioningToken(t *testing.T) {
	setConfigTestDefaults(t)
	t.Setenv("PROXMOX_POOL_PROVISION_PARENT", "personal")
	t.Setenv("PROXMOX_POOL_PROVISION_ROLES", "PVEVMAdmin,PVEPoolUser")
	t.Setenv("PROXMOX_POOL_PROVISION_LIMITS", "4,8192,10")
	const reader = "monitor@pve!read=fixture"
	const writer = "automation@pve!write=fixture"
	for _, test := range []struct {
		name, realm, readToken, writeToken, want string
	}{
		{"example before configuring Proxmox", "pve", "", "", ""},
		{"configured realm uses the monitoring token", "pve", reader, "", reader},
		{"empty realm allows monitoring alone", "", reader, "", ""},
		{"dedicated token overrides the monitoring token", "pve", reader, writer, writer},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.readToken != "" {
				t.Setenv("PROXMOX_URL", "https://pve.example.invalid")
			}
			t.Setenv("PROXMOX_TOKEN", test.readToken)
			t.Setenv("PROXMOX_POOL_PROVISION_TOKEN", test.writeToken)
			t.Setenv("PROXMOX_POOL_PROVISION_REALM", test.realm)
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if test.want == "" {
				if cfg.PoolProvisioner != nil {
					t.Fatal("provisioning is enabled")
				}
				return
			}
			if cfg.PoolProvisioner == nil || cfg.PoolProvisioner.Writer.Token != test.want {
				t.Fatal("provisioner did not use the expected token")
			}
		})
	}
}

func TestDiscordEnabledWithWebhook(t *testing.T) {
	setConfigTestDefaults(t)
	const webhook = "https://discord.com/api/webhooks/999/fixture"
	enabled, disabled := true, false
	for _, test := range []struct {
		name, webhook, override string
		want                    *bool
	}{
		{"unconfigured", "", "", nil},
		{"webhook enables delivery", webhook, "", &enabled},
		{"explicit override disables delivery", webhook, "false", &disabled},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DISCORD_WEBHOOK_URL", test.webhook)
			t.Setenv("DISCORD_ENABLED", test.override)
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if test.want == nil {
				if cfg.DiscordEnabled != nil {
					t.Fatal("missing webhook should leave the stored enablement unchanged")
				}
				return
			}
			if cfg.Webhook == nil || cfg.DiscordEnabled == nil || *cfg.DiscordEnabled != *test.want {
				t.Fatal("Discord did not load the expected webhook and enablement")
			}
		})
	}
}

func setConfigTestDefaults(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://quota@localhost/quota")
	t.Setenv("INTERNAL_API_KEY", "01234567890123456789012345678901")
	for _, name := range []string{
		"UNIQUE_OIDC_ISSUER", "PROXMOX_URL", "PROXMOX_TOKEN", "PROXMOX_CA_FILE",
		"PROXMOX_POOL_PROVISION_REALM", "PROXMOX_POOL_PROVISION_TOKEN",
		"COLLECT_INTERVAL", "COLLECT_TIMEOUT", "COLLECT_PARALLELISM", "STALE_AFTER",
		"DISCORD_WEBHOOK_URL", "DISCORD_ENABLED", "DISCORD_REMINDER_HOURS",
	} {
		t.Setenv(name, "")
	}
}
