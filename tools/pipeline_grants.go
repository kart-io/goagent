package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// grantSet 按提出 Ask 的钩子名分别记录授权，一个钩子的授权不会满足另一个钩子的 Ask。
type grantSet struct {
	mu     sync.Mutex
	grants []hookGrant
}

type hookGrant struct {
	hook       string
	grant      SessionGrant
	digest     string // 空表示 Grant 无法持久化
	subject    string
	tenant     string
	delegation []string
	expiresAt  time.Time
}

// storedGrant 是持久化的会话授权。恢复后不调用 Matches：只有钩子新提出的 Grant 摘要相同才放行。
type storedGrant struct {
	Hook       string    `json:"hook"`
	Digest     string    `json:"digest"`
	Describe   string    `json:"describe"`
	Subject    string    `json:"subject"`
	Tenant     string    `json:"tenant,omitempty"`
	Delegation []string  `json:"delegation,omitempty"`
	ExpiresAt  time.Time `json:"expires_at,omitzero"`
}

const grantStoreVersion = "goagent-grants-v1"

func grantStorageID(tenantID, sessionID string) string {
	if tenantID == "" {
		return "goagent/grants/default/" + sessionID
	}
	sum := sha256.Sum256([]byte(tenantID))
	return "goagent/grants/tenant/" + hex.EncodeToString(sum[:16]) + "/" + sessionID
}

// grantDigest 对 Grant 的类型、JSON 与描述取摘要；无法序列化或序列化后不含内容的 Grant 返回空串，只留在内存。
func grantDigest(g SessionGrant) string {
	data, err := json.Marshal(g)
	if err != nil || string(data) == "{}" || string(data) == "null" {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%T\x00%s\x00%s", g, data, g.Describe())))
	return hex.EncodeToString(sum[:])
}

func (g hookGrant) expired(now time.Time) bool {
	return !g.expiresAt.IsZero() && !now.Before(g.expiresAt)
}

func (g storedGrant) expired(now time.Time) bool {
	return !g.ExpiresAt.IsZero() && !now.Before(g.ExpiresAt)
}

// granted 报告每个提出 Ask 的钩子是否都已有本会话内匹配的授权：先查内存，再查 GrantStore 中同主体、同摘要的授权。
func (p *Pipeline) granted(ctx context.Context, call *Call, asks []hookAsk) (bool, error) {
	if call.SessionID == "" {
		return false, nil
	}
	principal, ok := grantPrincipal(ctx)
	grants := p.grantSnapshot(principal.TenantID, call.SessionID)
	now := execscope.Now(ctx)
	var stored []storedGrant
	loaded := false
	for _, a := range asks {
		if slices.ContainsFunc(grants, func(g hookGrant) bool {
			return !g.expired(now) && g.hook == a.hook && g.subject == principal.Subject && g.tenant == principal.TenantID && slices.Equal(g.delegation, principal.DelegationChain) && g.grant.Matches(call)
		}) {
			continue
		}
		digest := ""
		if a.decision.Grant != nil {
			digest = grantDigest(a.decision.Grant)
		}
		if !ok || digest == "" || p.GrantStore == nil {
			return false, nil
		}
		if !loaded {
			var err error
			if stored, err = p.loadGrants(ctx, principal.TenantID, call.SessionID); err != nil {
				return false, err
			}
			loaded = true
		}
		if !slices.ContainsFunc(stored, func(g storedGrant) bool {
			return !g.expired(now) && g.Hook == a.hook && g.Digest == digest && g.Subject == principal.Subject && g.Tenant == principal.TenantID && slices.Equal(g.Delegation, principal.DelegationChain)
		}) {
			return false, nil
		}
	}
	return len(asks) > 0, nil
}

// grantPrincipal 返回可以持有持久授权的主体；没有主体时授权只留在内存。
func grantPrincipal(ctx context.Context) (interfaces.Principal, bool) {
	principal, ok := interfaces.PrincipalFrom(ctx)
	return principal, ok && principal.Subject != ""
}

func (p *Pipeline) loadGrants(ctx context.Context, tenantID, sessionID string) ([]storedGrant, error) {
	snap, err := p.GrantStore.Load(ctx, grantStorageID(tenantID, sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if snap.Version != grantStoreVersion {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "unsupported grant record version %q", snap.Version)
	}
	var grants []storedGrant
	if err := json.Unmarshal(snap.Data, &grants); err != nil {
		return nil, err
	}
	return grants, nil
}

// updateGrants 在存储锁内读取、改写并保存会话的持久授权。
func (p *Pipeline) updateGrants(ctx context.Context, tenantID, sessionID string, update func([]storedGrant) []storedGrant) (err error) {
	id := grantStorageID(tenantID, sessionID)
	lockCtx, unlock, err := p.GrantStore.Lock(ctx, id)
	if err != nil {
		return err
	}
	ctx = lockCtx
	defer func() { err = errors.Join(err, unlock()) }()
	grants, err := p.loadGrants(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(update(grants))
	if err != nil {
		return err
	}
	return p.GrantStore.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersion, RunID: id, Data: data})
}

// 调用宿主 Matches/Describe 前取得快照，避免持锁执行宿主回调。
func (p *Pipeline) grantSnapshot(tenantID, sessionID string) []hookGrant {
	p.grantsMu.Lock()
	defer p.grantsMu.Unlock()
	v, ok := p.grants.Load(grantStorageID(tenantID, sessionID))
	if !ok {
		return nil
	}
	set := v.(*grantSet)
	set.mu.Lock()
	defer set.mu.Unlock()
	return slices.Clone(set.grants)
}

// addGrants 登记会话授权。按（钩子名, 摘要）幂等，先登记者为准、不延长有效期，回放的审批可以重复登记。
func (p *Pipeline) addGrants(ctx context.Context, sessionID string, asks []hookAsk) error {
	principal, ok := grantPrincipal(ctx)
	gen := p.revokeGeneration()
	var expiresAt time.Time
	if p.GrantTTL > 0 {
		expiresAt = execscope.Now(ctx).Add(p.GrantTTL)
	}
	delegation := slices.Clone(principal.DelegationChain)
	added := make([]hookGrant, len(asks))
	for i, a := range asks {
		added[i] = hookGrant{
			hook:       a.hook,
			grant:      a.decision.Grant,
			digest:     grantDigest(a.decision.Grant),
			subject:    principal.Subject,
			tenant:     principal.TenantID,
			delegation: delegation,
			expiresAt:  expiresAt,
		}
	}
	if ok && p.GrantStore != nil {
		now := execscope.Now(ctx)
		if err := p.updateGrants(ctx, principal.TenantID, sessionID, func(grants []storedGrant) []storedGrant {
			grants = slices.DeleteFunc(grants, func(g storedGrant) bool { return g.expired(now) })
			for _, g := range added {
				if g.digest == "" || slices.ContainsFunc(grants, func(s storedGrant) bool {
					return s.Hook == g.hook && s.Digest == g.digest && s.Subject == principal.Subject && s.Tenant == principal.TenantID && slices.Equal(s.Delegation, delegation)
				}) {
					continue
				}
				grants = append(grants, storedGrant{Hook: g.hook, Digest: g.digest, Describe: g.grant.Describe(), Subject: principal.Subject, Tenant: principal.TenantID, Delegation: delegation, ExpiresAt: g.expiresAt})
			}
			return grants
		}); err != nil {
			return err
		}
	}
	p.addMemoryGrants(ctx, principal.TenantID, sessionID, added, gen)
	return nil
}

func (p *Pipeline) revokeGeneration() uint64 {
	p.grantsMu.Lock()
	defer p.grantsMu.Unlock()
	return p.revokeGen
}

// addMemoryGrants 登记内存授权。gen 是 addGrants 开始时的撤销代际：写存储期间发生过撤销则放弃登记，
// 否则会留下已被撤销的内存授权；存储中的记录由撤销方的存储清理或之后的写入决定。
func (p *Pipeline) addMemoryGrants(ctx context.Context, tenantID, sessionID string, added []hookGrant, gen uint64) {
	p.grantsMu.Lock()
	defer p.grantsMu.Unlock()
	if p.revokeGen != gen {
		return
	}
	v, _ := p.grants.LoadOrStore(grantStorageID(tenantID, sessionID), &grantSet{})
	set := v.(*grantSet)
	set.mu.Lock()
	defer set.mu.Unlock()
	now := execscope.Now(ctx)
	for _, g := range added {
		if g.digest != "" && slices.ContainsFunc(set.grants, func(old hookGrant) bool {
			return !old.expired(now) && old.hook == g.hook && old.digest == g.digest && old.subject == g.subject && old.tenant == g.tenant && slices.Equal(old.delegation, g.delegation)
		}) {
			continue
		}
		set.grants = append(set.grants, g)
	}
}

func grantMatchesFilter(filter interfaces.Principal, hasFilter bool, tenant, subject string, delegation []string) bool {
	if !hasFilter {
		return tenant == ""
	}
	if tenant != filter.TenantID {
		return false
	}
	if filter.Subject != "" {
		return subject == filter.Subject && slices.Equal(delegation, filter.DelegationChain)
	}
	if len(filter.DelegationChain) > 0 && !slices.Equal(delegation, filter.DelegationChain) {
		return false
	}
	return true
}

func isCorruptGrantError(err error) bool {
	if agentErrors.KindOf(err) == agentErrors.KindInvalidInput {
		return true
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	return errors.As(err, &syntaxErr) || errors.As(err, &typeErr)
}

// Grants returns descriptions of the unexpired session-level grants of the
// session, from memory and from GrantStore, for the host to display or check
// before revoking. When ctx carries a Principal, results are scoped to that
// principal's tenant, subject, and delegation chain; otherwise only un-tenanted
// grants of the session are returned.
func (p *Pipeline) Grants(ctx context.Context, sessionID string) ([]string, error) {
	now := execscope.Now(ctx)
	principal, ok := interfaces.PrincipalFrom(ctx)
	hasFilter := ok && (principal.TenantID != "" || principal.Subject != "" || len(principal.DelegationChain) > 0)
	var out []string
	seen := map[[4]string]bool{}
	dedupKey := func(hook, digest, subject string, delegation []string) [4]string {
		return [4]string{hook, digest, subject, strings.Join(delegation, "\x00")}
	}
	for _, g := range p.grantSnapshot(principal.TenantID, sessionID) {
		if g.expired(now) || !grantMatchesFilter(principal, hasFilter, g.tenant, g.subject, g.delegation) {
			continue
		}
		if g.digest != "" {
			seen[dedupKey(g.hook, g.digest, g.subject, g.delegation)] = true
		}
		out = append(out, g.grant.Describe())
	}
	if p.GrantStore == nil {
		return out, nil
	}
	stored, err := p.loadGrants(ctx, principal.TenantID, sessionID)
	if err != nil {
		return nil, err
	}
	for _, g := range stored {
		if !grantMatchesFilter(principal, hasFilter, g.Tenant, g.Subject, g.Delegation) {
			continue
		}
		key := dedupKey(g.Hook, g.Digest, g.Subject, g.Delegation)
		if !g.expired(now) && !seen[key] {
			seen[key] = true
			out = append(out, g.Describe)
		}
	}
	return out, nil
}

// RevokeGrants clears session-level grants of the session, in memory and
// in GrantStore. When ctx carries a Principal, revocation is scoped to that
// principal's tenant, subject, and delegation chain; otherwise only un-tenanted
// grants of the session are cleared. A stored record that cannot be read is
// cleared whole: none of its grants could be honored anyway.
func (p *Pipeline) RevokeGrants(ctx context.Context, sessionID string) (err error) {
	principal, ok := interfaces.PrincipalFrom(ctx)
	hasFilter := ok && (principal.TenantID != "" || principal.Subject != "" || len(principal.DelegationChain) > 0)
	id := grantStorageID(principal.TenantID, sessionID)
	p.grantsMu.Lock()
	p.revokeGen++
	if !hasFilter {
		p.grants.Delete(id)
	} else if v, exists := p.grants.Load(id); exists {
		set := v.(*grantSet)
		set.mu.Lock()
		set.grants = slices.DeleteFunc(set.grants, func(g hookGrant) bool {
			return grantMatchesFilter(principal, true, g.tenant, g.subject, g.delegation)
		})
		empty := len(set.grants) == 0
		set.mu.Unlock()
		if empty {
			p.grants.Delete(id)
		}
	}
	p.grantsMu.Unlock()
	if p.GrantStore == nil {
		return nil
	}
	if _, err := p.GrantStore.Load(ctx, id); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if hasFilter && (principal.Subject != "" || len(principal.DelegationChain) > 0) {
		lockCtx, unlock, err := p.GrantStore.Lock(ctx, id)
		if err != nil {
			return err
		}
		ctx = lockCtx
		defer func() { err = errors.Join(err, unlock()) }()
		grants, loadErr := p.loadGrants(ctx, principal.TenantID, sessionID)
		if loadErr != nil {
			if !isCorruptGrantError(loadErr) {
				// 瞬态存储 I/O 错误直接向上返回，避免误清整租户持久授权。
				return loadErr
			}
			// 版本不符或已损坏的记录无法按主体局部过滤，直接清空该租户会话记录。
			return p.GrantStore.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersion, RunID: id, Data: []byte("[]")})
		}
		filtered := slices.DeleteFunc(grants, func(g storedGrant) bool {
			return grantMatchesFilter(principal, true, g.Tenant, g.Subject, g.Delegation)
		})
		data, err := json.Marshal(filtered)
		if err != nil {
			return err
		}
		return p.GrantStore.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersion, RunID: id, Data: data})
	}
	// 不解析旧记录：版本不符或已损坏的记录也能被清除，否则该会话会一直报错。
	lockCtx, unlock, err := p.GrantStore.Lock(ctx, id)
	if err != nil {
		return err
	}
	ctx = lockCtx
	defer func() { err = errors.Join(err, unlock()) }()
	return p.GrantStore.Save(ctx, id, &durable.Snapshot{Version: grantStoreVersion, RunID: id, Data: []byte("[]")})
}

// PruneGrants removes expired in-memory grants and empty session entries and
// returns the number of grant entries removed; GrantStore drops expired
// entries whenever it is written. It does not modify or cancel in-flight
// approvals; expired grants cannot allow calls even before they are pruned.
// Expiry is judged by the execution-scope clock of ctx, as on the grant paths.
func (p *Pipeline) PruneGrants(ctx context.Context) int {
	p.grantsMu.Lock()
	defer p.grantsMu.Unlock()
	now := execscope.Now(ctx)
	removed := 0
	p.grants.Range(func(key, value any) bool {
		set := value.(*grantSet)
		set.mu.Lock()
		before := len(set.grants)
		set.grants = slices.DeleteFunc(set.grants, func(g hookGrant) bool { return g.expired(now) })
		removed += before - len(set.grants)
		if len(set.grants) == 0 {
			p.grants.Delete(key)
		}
		set.mu.Unlock()
		return true
	})
	return removed
}

// combinedGrant 是多个钩子的 Grant 的组合，全部匹配才算匹配。
type combinedGrant []SessionGrant

func (g combinedGrant) Describe() string {
	parts := make([]string, len(g))
	for i, x := range g {
		parts[i] = x.Describe()
	}
	return strings.Join(parts, "；")
}

func (g combinedGrant) Matches(call *Call) bool {
	for _, x := range g {
		if !x.Matches(call) {
			return false
		}
	}
	return true
}
