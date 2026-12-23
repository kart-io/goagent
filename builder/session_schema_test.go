package builder

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/tools"
)

// appendRecorder 记录每次 Append 写入的事件类型。
type appendRecorder struct {
	session.Store
	mu      sync.Mutex
	batches [][]string
}

func (r *appendRecorder) Append(ctx context.Context, id string, expected int64, events ...session.Event) (int64, error) {
	types := make([]string, len(events))
	for i, ev := range events {
		types[i] = ev.Type
	}
	r.mu.Lock()
	r.batches = append(r.batches, types)
	r.mu.Unlock()
	return r.Store.Append(ctx, id, expected, events...)
}

func schemaStores(t *testing.T) map[string]func() session.Store {
	return map[string]func() session.Store{
		"MemoryStore": func() session.Store { return session.NewMemoryStore() },
		"FileStore": func() session.Store {
			st, err := session.NewFileStore(t.TempDir())
			require.NoError(t, err)
			return st
		},
	}
}

func schemaAgent(t *testing.T, st session.Store, steps ...step) (*ConfigurableAgent, *scriptModel) {
	t.Helper()
	model := newScriptModel(steps...)
	dispatched, err := dispatcherTools(tools.DispatchConfig{}, plainTool())
	require.NoError(t, err)
	agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: dispatched, Identity: IdentityConfig{SessionID: "s", DurableScope: "schema"}, Context: ContextConfig{SessionLog: st}}))
	require.NoError(t, err)
	return agent, model
}

func seedEvents(t *testing.T, st session.Store, events ...session.Event) {
	t.Helper()
	_, err := st.Append(context.Background(), "s", 0, events...)
	require.NoError(t, err)
}

func readOldLog(t *testing.T, name string) []session.Event {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name + ".json")
	require.NoError(t, err)
	var events []session.Event
	require.NoError(t, json.Unmarshal(data, &events))
	return events
}

func TestSessionSchemaWrittenWithFirstTurnOnly(t *testing.T) {
	for name, open := range schemaStores(t) {
		t.Run(name, func(t *testing.T) {
			rec := &appendRecorder{Store: open()}
			agent, _ := schemaAgent(t, rec, answer("一"), answer("二"))
			_, err := agent.AsRunnable().Invoke(context.Background(), "第一轮")
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "第二轮")
			require.NoError(t, err)

			var withSchema int
			for i, batch := range rec.batches {
				for j, typ := range batch {
					if typ == constants.SessionEventSchema {
						withSchema++
						require.Equal(t, 0, i, "只有首次写入带版本记录")
						require.Equal(t, 0, j, "版本记录在同批事件之首")
						require.Equal(t, constants.SessionEventTurnStart, batch[1], "同一次 Append 紧跟 turn/start")
					}
				}
			}
			require.Equal(t, 1, withSchema)
			events := sessionEvents(t, rec.Store, "s")
			require.NoError(t, session.CheckSchema(events))
			require.Equal(t, constants.SessionEventSchema, events[0].Type)
			require.Equal(t, constants.SessionEventTurnStart, events[1].Type)
		})
	}
}

func TestSessionSchemaNewSessionWithManagementEventPasses(t *testing.T) {
	for name, open := range schemaStores(t) {
		t.Run(name, func(t *testing.T) {
			st := open()
			mgmt, err := session.NewEvent("management/session", map[string]string{"id": "s"})
			require.NoError(t, err)
			seedEvents(t, st, mgmt)
			agent, _ := schemaAgent(t, st, answer("好"))
			_, err = agent.AsRunnable().Invoke(context.Background(), "你好")
			require.NoError(t, err)
			require.Equal(t, []string{"management/session", constants.SessionEventSchema, constants.SessionEventTurnStart}, eventTypes(sessionEvents(t, st, "s"))[:3])
		})
	}
}

func TestSessionSchemaRejectsUnsupportedLog(t *testing.T) {
	versioned := func(version int) []session.Event {
		schema, err := session.NewEvent(constants.SessionEventSchema, map[string]int{"version": version})
		require.NoError(t, err)
		start, err := session.NewEvent(constants.SessionEventTurnStart, session.TurnStart{Input: "旧"})
		require.NoError(t, err)
		return []session.Event{schema, start}
	}
	for _, tc := range []struct {
		name   string
		events func(t *testing.T) []session.Event
		key    string
	}{
		{"旧格式未完成轮次", func(t *testing.T) []session.Event { return readOldLog(t, "legacy_plain_interrupted") }, ""},
		{"旧格式已完成轮次重放", func(t *testing.T) []session.Event { return readOldLog(t, "legacy_plain_completed") }, "one"},
		{"旧格式 G0 持久运行", func(t *testing.T) []session.Event { return readOldLog(t, "g0_durable_recall_session") }, "run-1"},
		{"版本过低", func(*testing.T) []session.Event { return versioned(0) }, ""},
		{"版本过高", func(*testing.T) []session.Event { return versioned(2) }, ""},
	} {
		for name, open := range schemaStores(t) {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				st := open()
				events := tc.events(t)
				seedEvents(t, st, events...)
				agent, model := schemaAgent(t, st, answer("不应调用"))
				ctx := context.Background()
				if tc.key != "" {
					ctx = durable.WithJournal(durable.WithExecutionKey(ctx, tc.key), session.DurableStore(st, "s"))
				}
				_, err := agent.AsRunnable().Invoke(ctx, "推荐一杯咖啡")
				require.ErrorIs(t, err, session.ErrSessionSchema)
				require.Zero(t, model.count(), "被门禁拒绝时不请求模型")
				after, err := st.Read(context.Background(), "s", 0)
				require.NoError(t, err)
				require.Len(t, after, len(events), "不就地补写旧日志")
			})
		}
	}
}

// 退回到 0 屏蔽了版本记录，之后再开轮仍成功，且不重复写入版本记录。
func TestSessionSchemaSurvivesRewindToZero(t *testing.T) {
	for name, open := range schemaStores(t) {
		t.Run(name, func(t *testing.T) {
			st := open()
			agent, _ := schemaAgent(t, st, answer("一"), answer("二"))
			_, err := agent.AsRunnable().Invoke(context.Background(), "第一轮")
			require.NoError(t, err)
			_, err = session.Rewind(context.Background(), st, "s", 0, session.LastSeq(sessionEvents(t, st, "s")))
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "第二轮")
			require.NoError(t, err)

			events := sessionEvents(t, st, "s")
			var schemas int
			for _, ev := range events {
				if ev.Type == constants.SessionEventSchema {
					schemas++
				}
			}
			require.Equal(t, 1, schemas)
			require.NoError(t, session.CheckSchema(events))
		})
	}
}

// barrierStore 让前 n 次读取等齐后再返回，使并发调用方都看到同一份（空）日志。
type barrierStore struct {
	session.Store
	wg sync.WaitGroup
	mu sync.Mutex
	n  int
}

func (b *barrierStore) Read(ctx context.Context, id string, after int64) ([]session.Event, error) {
	events, err := b.Store.Read(ctx, id, after)
	b.mu.Lock()
	wait := b.n > 0
	if wait {
		b.n--
	}
	b.mu.Unlock()
	if wait {
		b.wg.Done()
		b.wg.Wait()
	}
	return events, err
}

// 两个调用方同时对空会话首写：恰一方成功，另一方得到 ErrSessionConflict，日志里只有一条版本记录。
func TestSessionSchemaConcurrentFirstWrite(t *testing.T) {
	for name, open := range schemaStores(t) {
		t.Run(name, func(t *testing.T) {
			st := &barrierStore{Store: open(), n: 2}
			st.wg.Add(2)
			agents := make([]*ConfigurableAgent, 2)
			for i := range agents {
				agents[i], _ = schemaAgent(t, st, answer("好"))
			}
			errs := make([]error, len(agents))
			var wg sync.WaitGroup
			for i, agent := range agents {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = agent.AsRunnable().Invoke(context.Background(), "首写")
				}()
			}
			wg.Wait()

			var failed int
			for _, err := range errs {
				if err != nil {
					failed++
					require.ErrorIs(t, err, session.ErrSessionConflict)
				}
			}
			require.Equal(t, 1, failed)
			var schemas int
			for _, ev := range sessionEvents(t, st.Store, "s") {
				if ev.Type == constants.SessionEventSchema {
					schemas++
				}
			}
			require.Equal(t, 1, schemas)
		})
	}
}
