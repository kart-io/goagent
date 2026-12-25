package llm

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// K-19：零值与 nil ProviderError 调用 Error / Unwrap 不得 panic。
func TestProviderErrorZeroAndNilDoNotPanic(t *testing.T) {
	var nilErr *ProviderError
	require.NotPanics(t, func() {
		require.NotEmpty(t, nilErr.Error())
		require.Nil(t, nilErr.Unwrap())
	})

	zeroErr := &ProviderError{}
	require.NotPanics(t, func() {
		require.NotEmpty(t, zeroErr.Error())
		require.Nil(t, zeroErr.Unwrap())
	})
}
