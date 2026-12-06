package proxmox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/domain"
)

var (
	ErrPoolNameInUse = errors.New("同じ Pool ID の既存 Pool があります。")
	realmPattern     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]+$`)
	rolePattern      = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	poolNameInvalid  = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// PoolProvisioner writes only to its configured pool subtree.
type PoolProvisioner struct {
	Writer  *Client
	Realm   string
	Parent  string
	Roles   []string
	Limits  domain.Resources
	Exclude []string
}

func (p PoolProvisioner) Validate() error {
	if !realmPattern.MatchString(p.Realm) {
		return errors.New("PROXMOX_POOL_PROVISION_REALM must be a Proxmox realm ID")
	}
	if !domain.ValidPoolID(p.Parent) || strings.Count(p.Parent, "/") > 1 ||
		len(p.PoolID(strings.Repeat("a", 32)+"@"+p.Realm)) > 255 || !startsWithLetter(p.Parent) {
		return errors.New("PROXMOX_POOL_PROVISION_PARENT must be a valid pool ID with one or two levels")
	}
	if len(p.Roles) == 0 {
		return errors.New("set PROXMOX_POOL_PROVISION_ROLES to the owner roles")
	}
	for _, role := range p.Roles {
		if !rolePattern.MatchString(role) || role == "NoAccess" {
			return errors.New("PROXMOX_POOL_PROVISION_ROLES contains an invalid owner role")
		}
	}
	return (domain.PoolConfig{ID: p.PoolID("user@" + p.Realm), ProxmoxUser: "user@" + p.Realm, Limit: p.Limits}).Validate()
}

func startsWithLetter(id string) bool {
	segment := id[strings.LastIndexByte(id, '/')+1:]
	return segment != "" && (segment[0] >= 'a' && segment[0] <= 'z' || segment[0] >= 'A' && segment[0] <= 'Z')
}

func (p PoolProvisioner) PoolID(user string) string {
	name, _ := userRealm(user)
	slug := strings.Trim(poolNameInvalid.ReplaceAllString(name, "-"), "._-")
	if slug == "" {
		slug = "user"
	}
	digest := sha256.Sum256([]byte(user))
	return p.Parent + "/u-" + slug[:min(32, len(slug))] + "-" + hex.EncodeToString(digest[:8])
}

func userRealm(id string) (name, realm string) {
	if i := strings.LastIndexByte(id, '@'); i >= 0 {
		return id[:i], id[i+1:]
	}
	return id, ""
}

func (p PoolProvisioner) Accounts(ctx context.Context, reader *Client, now time.Time) ([]string, error) {
	type realmInfo struct {
		ID string `json:"realm"`
	}
	var realms []realmInfo
	if err := reader.get(ctx, "/access/domains", &realms); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(realms, func(realm realmInfo) bool { return realm.ID == p.Realm }) {
		return nil, fmt.Errorf("自動登録対象の Realm %s が Proxmox に存在しません。", p.Realm)
	}
	if err := reader.permission(ctx, "/access/groups", "Sys.Audit"); err != nil {
		return nil, err
	}
	var users []struct {
		ID     string `json:"userid"`
		Enable Bool   `json:"enable"`
		Expire int64  `json:"expire"`
	}
	if err := reader.get(ctx, "/access/users?enabled=1", &users); err != nil {
		return nil, err
	}
	readerOwner, _, _ := strings.Cut(reader.Token, "!")
	writerOwner, _, _ := strings.Cut(p.Writer.Token, "!")
	var accounts []string
	var invalid int
	for _, user := range users {
		_, realm := userRealm(user.ID)
		if realm != p.Realm || !bool(user.Enable) || (user.Expire > 0 && user.Expire <= now.Unix()) ||
			user.ID == "root@pam" || user.ID == readerOwner || user.ID == writerOwner || slices.Contains(p.Exclude, user.ID) {
			continue
		}
		if err := validateACLUser(user.ID); err != nil {
			invalid++
			continue
		}
		accounts = append(accounts, user.ID)
	}
	if invalid > 0 {
		return accounts, fmt.Errorf("Realm %s に自動付与で扱えないユーザー ID が %d 件あります。", p.Realm, invalid)
	}
	return accounts, nil
}

func validateACLUser(id string) error {
	// Proxmox accepts a list in the users field, so reject list delimiters on account IDs.
	if strings.ContainsAny(id, ",;:/") || (domain.PoolConfig{ID: "personal", ProxmoxUser: id}).Validate() != nil {
		return errors.New("自動付与で扱えない Proxmox ユーザー ID が含まれています。")
	}
	return nil
}

func (c *Client) AvailableRoles(ctx context.Context) (map[string]bool, error) {
	type roleInfo struct {
		ID string `json:"roleid"`
	}
	var availableRoles []roleInfo
	if err := c.get(ctx, "/access/roles", &availableRoles); err != nil {
		return nil, err
	}
	roles := make(map[string]bool, len(availableRoles))
	for _, role := range availableRoles {
		roles[role.ID] = true
	}
	return roles, nil
}

func (p PoolProvisioner) Prepare(ctx context.Context, reader *Client) (map[string]string, error) {
	var pools []struct {
		ID      string `json:"poolid"`
		Comment string `json:"comment"`
	}
	if err := reader.get(ctx, "/pools", &pools); err != nil {
		return nil, err
	}
	poolComments := make(map[string]string, len(pools))
	for _, pool := range pools {
		poolComments[pool.ID] = pool.Comment
	}
	if _, exists := poolComments[p.Parent]; !exists {
		if err := p.Writer.createPool(ctx, p.Parent, "Personal pools managed by Proxmox Quota Monitor"); err != nil {
			return nil, fmt.Errorf("親 Pool %s の作成: %w", p.Parent, err)
		}
	}
	return poolComments, nil
}

func (p PoolProvisioner) EnsurePool(ctx context.Context, poolID, owner, marker string, roles []string, comments map[string]string) error {
	leaf, child := strings.CutPrefix(poolID, p.Parent+"/")
	if !child || strings.Contains(leaf, "/") || !domain.ValidPoolID(poolID) || marker == "" {
		return errors.New("自動作成する Pool ID が設定された親 Pool の配下にありません。")
	}
	if err := validateACLUser(owner); err != nil {
		return err
	}
	if comment, exists := comments[poolID]; exists {
		if comment != marker {
			return ErrPoolNameInUse
		}
	} else {
		if err := p.Writer.createPool(ctx, poolID, marker); err != nil {
			return fmt.Errorf("Pool の作成: %w", err)
		}
		comments[poolID] = marker
	}
	if err := p.Writer.request(ctx, http.MethodPut, "/access/acl", url.Values{
		"path": {"/pool/" + poolID}, "users": {owner}, "roles": {strings.Join(roles, ",")}, "propagate": {"1"},
	}, nil); err != nil {
		return fmt.Errorf("所有者へのロール付与: %w", err)
	}
	return nil
}

func (c *Client) createPool(ctx context.Context, id, comment string) error {
	return c.request(ctx, http.MethodPost, "/pools", url.Values{"poolid": {id}, "comment": {comment}}, nil)
}
