package builder

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBuildContextRejectsInvalidContextBeforeInitialization(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"nil", nil, nil}, {"canceled", canceled, context.Canceled}, {"expired", expired, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent, err := Build(tc.ctx, Spec{Client: NewMockLLMClient()})
			if agent != nil || err == nil {
				t.Fatalf("应拒绝上下文，agent=%v err=%v", agent, err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("取消原因丢失：%v", err)
			}
			if tc.ctx == nil && !strings.Contains(err.Error(), "context") {
				t.Fatalf("应明确说明 context 为空：%v", err)
			}
		})
	}
}

func TestBuildKeepsBackgroundInitialization(t *testing.T) {
	agent, err := Build(context.Background(), Spec{Client: NewMockLLMClient()})
	if agent == nil || err != nil {
		t.Fatalf("旧 Build 不兼容：%v %v", agent, err)
	}
}
