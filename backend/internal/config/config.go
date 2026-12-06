package config

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/discord"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
	"github.com/UniPro-tech/proxmox-quota/backend/internal/proxmox"
)

type Config struct {
	DatabaseURL          string
	Listen               string
	InternalKey          string
	OIDCIssuer           string
	CollectInterval      time.Duration
	CollectTimeout       time.Duration
	StaleAfter           time.Duration
	Proxmox              *proxmox.Client
	PoolProvisioner      *proxmox.PoolProvisioner
	Webhook              *discord.Webhook
	DiscordEnabled       *bool
	DiscordReminderHours int
}

func Load() (Config, error) {
	cfg := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		Listen:      env("LISTEN_ADDR", ":8080"),
		InternalKey: os.Getenv("INTERNAL_API_KEY"),
		OIDCIssuer:  os.Getenv("UNIQUE_OIDC_ISSUER"),
	}
	if cfg.DatabaseURL == "" || len(cfg.InternalKey) < 32 {
		return cfg, errors.New("DATABASE_URL and an INTERNAL_API_KEY of at least 32 bytes are required")
	}
	var err error
	if cfg.CollectInterval, err = duration("COLLECT_INTERVAL", "15m", time.Second, 24*time.Hour); err != nil {
		return cfg, err
	}
	if cfg.CollectTimeout, err = duration("COLLECT_TIMEOUT", "5m", time.Second, time.Hour); err != nil {
		return cfg, err
	}
	if cfg.StaleAfter, err = duration("STALE_AFTER", "45m", cfg.CollectInterval, 7*24*time.Hour); err != nil {
		return cfg, err
	}
	parallel, err := strconv.Atoi(env("COLLECT_PARALLELISM", "8"))
	if err != nil || parallel < 1 || parallel > 64 {
		return cfg, errors.New("COLLECT_PARALLELISM must be an integer between 1 and 64")
	}
	allowHTTP := os.Getenv("QUOTA_DEV_HTTP") == "1"
	base, token := os.Getenv("PROXMOX_URL"), os.Getenv("PROXMOX_TOKEN")
	switch {
	case base != "" && !validEndpoint(base, allowHTTP, true):
		return cfg, errors.New("PROXMOX_URL must be an HTTPS origin")
	case (base == "") != (token == ""):
		return cfg, errors.New("set both PROXMOX_URL and PROXMOX_TOKEN")
	case cfg.OIDCIssuer != "" && !validEndpoint(cfg.OIDCIssuer, allowHTTP, false):
		return cfg, errors.New("UNIQUE_OIDC_ISSUER must be an HTTPS URL")
	}
	pveHTTP, err := client(os.Getenv("PROXMOX_CA_FILE"))
	if err != nil {
		return cfg, err
	}
	cfg.Proxmox = &proxmox.Client{BaseURL: base, Token: token, Parallel: parallel, HTTP: pveHTTP}
	provisionRealm := strings.TrimSpace(os.Getenv("PROXMOX_POOL_PROVISION_REALM"))
	writerToken := os.Getenv("PROXMOX_POOL_PROVISION_TOKEN")
	if writerToken == "" && provisionRealm != "" {
		writerToken = token
	}
	if writerToken != "" {
		if base == "" {
			return cfg, errors.New("configure Proxmox collection before enabling automatic pool provisioning")
		}
		limits, err := poolProvisionLimits(os.Getenv("PROXMOX_POOL_PROVISION_LIMITS"))
		if err != nil {
			return cfg, err
		}
		cfg.PoolProvisioner = &proxmox.PoolProvisioner{
			Writer:  &proxmox.Client{BaseURL: base, Token: writerToken, HTTP: pveHTTP},
			Realm:   provisionRealm,
			Parent:  env("PROXMOX_POOL_PROVISION_PARENT", "personal"),
			Roles:   splitList(os.Getenv("PROXMOX_POOL_PROVISION_ROLES")),
			Limits:  limits,
			Exclude: splitList(os.Getenv("PROXMOX_POOL_PROVISION_EXCLUDE")),
		}
		if err := cfg.PoolProvisioner.Validate(); err != nil {
			return cfg, err
		}
	}

	if value := strings.TrimSpace(os.Getenv("DISCORD_ENABLED")); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return cfg, errors.New("DISCORD_ENABLED must be true or false")
		}
		cfg.DiscordEnabled = &enabled
	}
	if value := strings.TrimSpace(os.Getenv("DISCORD_REMINDER_HOURS")); value != "" {
		hours, err := strconv.Atoi(value)
		if err != nil || hours < 1 || hours > 8760 {
			return cfg, errors.New("DISCORD_REMINDER_HOURS must be an integer between 1 and 8760")
		}
		cfg.DiscordReminderHours = hours
	}
	if address := os.Getenv("DISCORD_WEBHOOK_URL"); address != "" {
		webhookHTTP, err := client("")
		if err != nil {
			return cfg, err
		}
		cfg.Webhook, err = discord.New(address, webhookHTTP, allowHTTP)
		if err != nil {
			return cfg, err
		}
		if cfg.DiscordEnabled == nil {
			enabled := true
			cfg.DiscordEnabled = &enabled
		}
	}
	return cfg, nil
}

func splitList(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

func poolProvisionLimits(raw string) (domain.Resources, error) {
	message := errors.New("PROXMOX_POOL_PROVISION_LIMITS must be CPU, memory MiB, and VM count as comma-separated nonnegative integers")
	parts := strings.Split(raw, ",")
	if len(parts) != 3 {
		return domain.Resources{}, message
	}
	var limits [3]int64
	for i, part := range parts {
		value, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || value < 0 || value > domain.MaxSafeInteger {
			return domain.Resources{}, message
		}
		limits[i] = value
	}
	return domain.Resources{CPU: limits[0], MemoryMiB: limits[1], VMs: limits[2]}, nil
}

func validEndpoint(raw string, allowHTTP, originOnly bool) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
		(u.Scheme == "https" || (allowHTTP && u.Scheme == "http")) &&
		(!originOnly || ((u.Path == "" || u.Path == "/") && !strings.ContainsAny(raw, "?#")))
}

func client(caFile string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 64
	if caFile != "" {
		roots, err := x509.SystemCertPool()
		pem, readErr := os.ReadFile(caFile)
		if err != nil || readErr != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("failed to load the configured CA bundle")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{
		Timeout:       10 * time.Second,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func duration(key, fallback string, minimum, maximum time.Duration) (time.Duration, error) {
	d, err := time.ParseDuration(env(key, fallback))
	if err != nil || d < minimum || d > maximum || d%time.Second != 0 {
		return 0, fmt.Errorf("%s must be a duration between %s and %s in whole seconds", key, minimum, maximum)
	}
	return d, nil
}
