package codec

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConvertSkipsDashFieldForAnyMapShape(t *testing.T) {
	type target struct {
		Name   string `json:"name"`
		Secret string `json:"-"`
	}
	byPointer := map[string]any{"name": "客服", "-": "密钥"}
	pointer := &byPointer
	var held any = map[any]any{"name": "客服", "-": "密钥"}
	for _, in := range []any{&byPointer, &pointer, held, &held} {
		var out target
		require.NoError(t, Convert(in, &out))
		require.Equal(t, target{Name: "客服"}, out, "%T", in)
	}
	require.Equal(t, "密钥", byPointer["-"], "不改动输入")
}
