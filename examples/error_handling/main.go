package main

import (
	"errors"
	"fmt"

	agentErrors "github.com/kart-io/goagent/errors"
)

// DomainError demonstrates an idiomatic Go error implementing behavioral
// interfaces without depending on *errors.Error.
type DomainError struct {
	OrderID string
	Reason  string
}

func (e *DomainError) Error() string {
	return fmt.Sprintf("order %s declined: %s", e.OrderID, e.Reason)
}
func (e *DomainError) ErrorKind() agentErrors.Kind { return agentErrors.KindRejected }
func (e *DomainError) IsFault() bool               { return false }
func (e *DomainError) PublicMessage() string       { return "订单被拒绝: " + e.Reason }

func main() {
	// 1. 预期业务结果：不上报为系统故障，且 PublicMessage 剥离外层调试上下文。
	expected := fmt.Errorf("handling tenant=acme: %w", &DomainError{OrderID: "A-1", Reason: "余额不足"})
	fmt.Printf("Expected -> isFault=%v code=%s public=%q log=%q\n",
		agentErrors.IsFault(expected),
		agentErrors.KindOf(expected),
		agentErrors.PublicMessage(expected),
		expected.Error(),
	)

	// 2. 系统故障：自动归类为 Fault，PublicMessage 屏蔽内部连接细节。
	fault := fmt.Errorf("loading order A-1: %w", errors.New("dial tcp 10.0.0.9:5432: connection refused"))
	fmt.Printf("Fault    -> isFault=%v code=%s type=%s public=%q log=%q\n",
		agentErrors.IsFault(fault),
		agentErrors.KindOf(fault),
		agentErrors.ErrorType(fault),
		agentErrors.PublicMessage(fault),
		fault.Error(),
	)
}
