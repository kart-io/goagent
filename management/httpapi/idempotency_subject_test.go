package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/httpapi"
	"github.com/kart-io/goagent/management/internal/managementtest"
)

// 经真实路由，同租户两个 Subject 共用一个 Idempotency-Key：互不复用、互不冲突；各自重试取回自己的响应，换请求体才冲突。
func TestIdempotencyKeyScopedToSubjectOverHTTP(t *testing.T) {
	tests := []struct {
		name               string
		aliceBody, bobBody string
	}{
		{"相同请求体不复用", `{"name":"订单助手"}`, `{"name":"订单助手"}`},
		{"不同请求体不冲突", `{"name":"订单助手"}`, `{"name":"另一个助手"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := managementtest.NewFixture(t)
			h, err := httpapi.New(f.Service, httpapi.Config{ActorFromRequest: func(r *http.Request) (mg.Actor, error) {
				return mg.Actor{TenantID: f.Actor.TenantID, Subject: r.Header.Get("X-Subject")}, nil
			}})
			require.NoError(t, err)
			send := func(subject, body string, status int) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/v1/agents", strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Idempotency-Key", "同一个键")
				r.Header.Set("X-Subject", subject)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				require.Equal(t, status, w.Code, "%s：%s", subject, w.Body.String())
				require.NotEmpty(t, w.Header().Get("X-Request-ID"))
				return w
			}
			alice := send("alice", tt.aliceBody, 201)
			bob := send("bob", tt.bobBody, 201)
			aliceAgent := offlineDecode[mg.Agent](t, alice)
			bobAgent := offlineDecode[mg.Agent](t, bob)
			require.NotEqual(t, aliceAgent.ID, bobAgent.ID, "不得取回其他 Subject 的响应")
			require.Equal(t, "/v1/agents/"+bobAgent.ID, bob.Header().Get("Location"))

			for _, c := range []struct {
				subject, body string
				first         *httptest.ResponseRecorder
			}{{"alice", tt.aliceBody, alice}, {"bob", tt.bobBody, bob}} {
				again := send(c.subject, c.body, 201)
				require.JSONEq(t, c.first.Body.String(), again.Body.String())
				require.Equal(t, c.first.Header().Get("Location"), again.Header().Get("Location"))
				require.NotEmpty(t, again.Header().Get("Location"))
				offlineProblem(t, send(c.subject, `{"name":"第三个助手"}`, 409), "conflict")
			}
		})
	}
}
