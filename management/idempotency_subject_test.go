package management_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	mt "github.com/kart-io/goagent/management/internal/managementtest"
)

// 幂等记录归属于提交它的 Subject：同一 Subject 重试复用原响应，其他 Subject 即使同租户同键也不能取回或被它挡住。
func TestIdempotencyKeyScopedToSubject(t *testing.T) {
	first := mg.Actor{TenantID: "tenant-a", Subject: "alice"}
	tests := []struct {
		name         string
		firstKey     string
		actor        mg.Actor
		key, agent   string
		replay       bool
		wantConflict bool
	}{
		{"同 Subject 同内容重试复用原响应", "k", first, "k", "订单助手", true, false},
		{"同 Subject 换内容冲突", "k", first, "k", "另一个助手", false, true},
		{"同租户不同 Subject 同内容不复用", "k", mg.Actor{TenantID: "tenant-a", Subject: "bob"}, "k", "订单助手", false, false},
		{"同租户不同 Subject 换内容不冲突", "k", mg.Actor{TenantID: "tenant-a", Subject: "bob"}, "k", "另一个助手", false, false},
		{"不同租户同 Subject 不复用", "k", mg.Actor{TenantID: "tenant-b", Subject: "alice"}, "k", "订单助手", false, false},
		// 按 op\0subject\0key 拼接时这两组会得到同一个 id。
		{"Subject 与键的分界不可混淆", "y\x00k", mg.Actor{TenantID: "tenant-a", Subject: "alice\x00y"}, "k", "订单助手", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := mt.NewFixture(t)
			ctx := context.Background()
			original, err := f.Service.RegisterAgent(ctx, first, mg.RegisterAgentRequest{IdempotencyKey: tt.firstKey, Name: "订单助手"})
			require.NoError(t, err)

			got, err := f.Service.RegisterAgent(ctx, tt.actor, mg.RegisterAgentRequest{IdempotencyKey: tt.key, Name: tt.agent})
			if tt.wantConflict {
				require.ErrorIs(t, err, mg.ErrManagementConflict)
				return
			}
			require.NoError(t, err)
			if tt.replay {
				require.Equal(t, original, got)
				return
			}
			require.NotEqual(t, original.ID, got.ID, "不得取回其他 Subject 的响应")
			require.Equal(t, tt.agent, got.Name)

			// 第二个 Subject 的记录不覆盖第一个：双方各自重试仍取回自己的响应。
			again, err := f.Service.RegisterAgent(ctx, first, mg.RegisterAgentRequest{IdempotencyKey: tt.firstKey, Name: "订单助手"})
			require.NoError(t, err)
			require.Equal(t, original, again)
			again, err = f.Service.RegisterAgent(ctx, tt.actor, mg.RegisterAgentRequest{IdempotencyKey: tt.key, Name: tt.agent})
			require.NoError(t, err)
			require.Equal(t, got, again)
		})
	}
}

// 同租户授权下 bob 能向夹具主体的会话提交任务；同键时不论内容是否相同，都不能取回对方的任务或与之冲突，双方重试各自取回自己的任务。
func TestSubmitTaskIdempotencyKeyScopedToSubject(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"相同请求内容不复用", `{"q":1}`},
		{"不同请求内容不冲突", `{"q":2}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := mt.NewFixture(t)
			ctx := context.Background()
			se := f.ReadySession(t)
			bob := mg.Actor{TenantID: f.Actor.TenantID, Subject: "bob"}
			req := mg.SubmitTaskRequest{IdempotencyKey: "提交", SessionID: se.ID, Input: []byte(`{"q":1}`)}
			bobReq := mg.SubmitTaskRequest{IdempotencyKey: "提交", SessionID: se.ID, Input: []byte(tt.input)}

			mine, err := f.Service.SubmitTask(ctx, f.Actor, req)
			require.NoError(t, err)
			theirs, err := f.Service.SubmitTask(ctx, bob, bobReq)
			require.NoError(t, err)
			require.NotEqual(t, mine.ID, theirs.ID)
			require.Equal(t, bob, theirs.Actor)
			require.JSONEq(t, tt.input, string(theirs.Input))

			for _, c := range []struct {
				actor mg.Actor
				req   mg.SubmitTaskRequest
				want  mg.Task
			}{{f.Actor, req, mine}, {bob, bobReq, theirs}} {
				again, err := f.Service.SubmitTask(ctx, c.actor, c.req)
				require.NoError(t, err)
				require.Equal(t, c.want.ID, again.ID)
			}
		})
	}
}
