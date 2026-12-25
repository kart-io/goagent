package errors_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/errors"
)

// E-06：MarkModelArgument 返回浅副本，不得原地修改共享哨兵错误。
func TestMarkModelArgumentDoesNotMutateSentinel(t *testing.T) {
	sentinel := errors.New(errors.KindInvalidInput, "shared sentinel")
	require.False(t, sentinel.ModelVisible)

	markedMethod := sentinel.MarkModelArgument()
	require.NotSame(t, sentinel, markedMethod)
	require.True(t, markedMethod.ModelVisible)
	require.False(t, sentinel.ModelVisible, "方法调用不得原地修改哨兵错误")

	markedFunc := errors.MarkModelArgument(sentinel)
	msg, ok := errors.ModelMessage(markedFunc)
	require.True(t, ok)
	require.Equal(t, "shared sentinel", msg)
	require.False(t, sentinel.ModelVisible, "包级函数调用不得原地修改哨兵错误")
}
