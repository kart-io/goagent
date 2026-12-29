package workflow

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// BranchResult is the outcome of one parallel branch. Index is the branch's
// registration position. Exactly one of Value or Err is meaningful: Err is nil
// for a successful branch, and Failure then is nil too. A branch that was
// canceled or never started because the outcome was already decided has an Err
// matching ErrBranchCanceled.
type BranchResult[T any] struct {
	Index   int
	Value   T
	Err     error
	Failure *core.FailureArtifact
}

// CompletionMode decides when a parallel node succeeds as a whole.
type CompletionMode int

const (
	// CompleteAll requires every branch to succeed.
	CompleteAll CompletionMode = iota
	// CompleteAny requires at least one successful branch.
	CompleteAny
	// CompleteQuorum requires at least Completion.N successful branches.
	CompleteQuorum
)

// BranchErrorPolicy decides what a branch failure does to its siblings.
type BranchErrorPolicy int

const (
	// BranchFailFast cancels the remaining branches as soon as the failures make
	// success unreachable.
	BranchFailFast BranchErrorPolicy = iota
	// BranchIsolate lets the remaining branches finish after a failure; Mode
	// alone decides overall success.
	BranchIsolate
)

// Completion is a parallel node's completion policy. The zero value is
// CompleteAll with BranchFailFast. Under every policy, once enough branches
// succeed the remaining ones are canceled.
type Completion struct {
	Mode          CompletionMode
	N             int
	OnBranchError BranchErrorPolicy
}

func (c Completion) validate(branches int) error {
	valid := c.OnBranchError == BranchFailFast || c.OnBranchError == BranchIsolate
	switch c.Mode {
	case CompleteAll, CompleteAny:
		valid = valid && c.N == 0
	case CompleteQuorum:
		valid = valid && c.N >= 1 && c.N <= branches
	default:
		valid = false
	}
	if !valid {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "并行完成策略无效：Mode=%d N=%d OnBranchError=%d（Quorum 要求 1 ≤ N ≤ 分支数，其余模式 N 必须为 0）", c.Mode, c.N, c.OnBranchError)
	}
	return nil
}

// tally 统计已定局的分支数；成败判定只看这里，派发与恢复共用。
type tally struct {
	need, total, ok, failed int
	policy                  BranchErrorPolicy
}

func newTally(c Completion, total int) *tally {
	need := total
	switch c.Mode {
	case CompleteAny:
		need = 1
	case CompleteQuorum:
		need = c.N
	}
	return &tally{need: need, total: total, policy: c.OnBranchError}
}

func (t *tally) succeeded() bool   { return t.ok >= t.need }
func (t *tally) unreachable() bool { return t.failed > t.total-t.need }
func (t *tally) decided() bool {
	return t.succeeded() || (t.policy == BranchFailFast && t.unreachable())
}

// errBranchUnreachable 是失败过多、目标不可达时取消其余分支的原因；它匹配 ErrBranchCanceled。
// 与已够数不同，此后必有新的尝试，已生效的分支结果须保留。
var errBranchUnreachable = fmt.Errorf("%w：完成条件已不可达", ErrBranchCanceled)

type branchKind int

const (
	branchSucceeded branchKind = iota
	branchFailed
	branchWaiting
	// branchAborted：分支因取消（结果已定、调用方取消或协调失败）而中止，不计入成败。
	branchAborted
)

// coordinate 以至多 limit 个 worker 运行 pending 中的分支。派发与完成处理都在调用方协程上，
// started/finished 串行执行；结果已定时以匹配 ErrBranchCanceled 的原因取消其余分支（不可达时为 errBranchUnreachable），
// 回调出错或调用方取消时停止派发。
// 已启动的 worker 全部结束后才返回（含 panic），返回第一个回调错误。
func coordinate[R any](ctx context.Context, limit int, pending []int, t *tally,
	run func(context.Context, int) (R, error),
	started func(int) error,
	finished func(index int, out R, err error, kind branchKind) error,
) error {
	workCtx, cancel := context.WithCancelCause(ctx)
	type done struct {
		index int
		out   R
		err   error
	}
	jobs := make(chan int)
	results := make(chan done, len(pending))
	var workers sync.WaitGroup
	for range min(limit, len(pending)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				out, err := func() (res R, runErr error) {
					// 只负责把分支 panic 转成该分支的错误，使 worker 存活并继续排空 jobs；调用方不再各自兜底。
					defer func() {
						if p := recover(); p != nil {
							runErr = execscope.RecoverPanicError(workCtx, "workflow", "workflow.branch", p)
						}
					}()
					return run(workCtx, i)
				}()
				results <- done{index: i, out: out, err: err}
			}
		}()
	}
	jobsClosed := false
	closeJobs := func() {
		if !jobsClosed {
			close(jobs)
			jobsClosed = true
		}
	}
	// 观测、存储或序列化回调 panic 时，先取消并等 worker 结束，再交给外层节点转换为错误。
	defer func() { cancel(nil); closeJobs(); workers.Wait() }()
	var first error
	fail := func(err error) {
		if first == nil {
			first = err
			cancel(err)
		}
	}
	settle := func() {
		switch {
		case t.succeeded():
			cancel(ErrBranchCanceled)
		case t.decided():
			cancel(errBranchUnreachable)
		}
	}
	settle()
	canceled := workCtx.Done()
	sent, received := 0, 0
	for {
		var dispatch chan int
		index := 0
		if workCtx.Err() == nil && sent < len(pending) && sent-received < limit {
			dispatch, index = jobs, pending[sent]
		}
		if dispatch == nil && received == sent {
			break
		}
		select {
		case dispatch <- index:
			sent++
			if err := started(index); err != nil {
				fail(err)
			}
		case d := <-results:
			received++
			kind := classify(d.err, workCtx)
			switch kind {
			case branchSucceeded:
				t.ok++
			case branchFailed:
				t.failed++
			}
			if err := finished(d.index, d.out, d.err, kind); err != nil {
				fail(err)
			}
			if workCtx.Err() == nil {
				settle()
			}
		case <-canceled:
			// 只用于唤醒循环停止派发；之后不再选择，避免空转。
			canceled = nil
		}
	}
	return first
}

func classify(err error, workCtx context.Context) branchKind {
	switch {
	case err == nil:
		return branchSucceeded
	case durable.Waits(err) != nil:
		return branchWaiting
	// 只有由取消引起的错误才算中止；结果已定后才返回的真实错误仍计为失败。
	case context.Cause(workCtx) != nil && (errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrBranchCanceled)):
		return branchAborted
	default:
		return branchFailed
	}
}

func branchError(name string, err error) error {
	return fmt.Errorf("parallel branch %q: %w", name, err)
}

// canceledResult 描述被取消或未启动的分支。
func canceledResult[T any](index int, name string, attempt int) BranchResult[T] {
	err := branchError(name, ErrBranchCanceled)
	failure := core.NewFailureArtifact(name, ErrBranchCanceled, attempt)
	return BranchResult[T]{Index: index, Err: err, Failure: &failure}
}

func failedResult[T any](index int, name string, err error, attempt int) BranchResult[T] {
	failure := core.NewFailureArtifact(name, err, attempt)
	return BranchResult[T]{Index: index, Err: branchError(name, err), Failure: &failure}
}

// failureError 汇总失败分支的错误，按登记顺序；live 中有本进程原始错误的分支优先用它，保留哨兵身份。
func failureError[T any](results []BranchResult[T], live map[int]error) error {
	var errs []error
	for i, r := range results {
		if r.Failure == nil || errors.Is(r.Err, ErrBranchCanceled) || errors.Is(live[i], ErrBranchCanceled) {
			continue
		}
		if e, ok := live[i]; ok {
			errs = append(errs, e)
		} else {
			errs = append(errs, r.Err)
		}
	}
	if len(errs) == 0 {
		return agentErrors.Newf(agentErrors.KindInternal, "并行节点未达成完成条件")
	}
	return errors.Join(errs...)
}

// stickyEmit 在第一次发送失败后不再调用 emit，之后一律返回同一错误。
func stickyEmit(emit func(*core.StreamEvent) error) func(*core.StreamEvent) error {
	var failed error
	return func(e *core.StreamEvent) error {
		if failed == nil {
			failed = emit(e)
		}
		return failed
	}
}

// endEvent 构造 branch_end 事件；失败或被取消的分支带 Failure。
func endEvent[T any](name string, r BranchResult[T]) *core.StreamEvent {
	return &core.StreamEvent{Type: "branch_end", Step: name, Failure: r.Failure}
}
