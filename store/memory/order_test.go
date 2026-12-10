package memory

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/store"
)

func TestStoreOutputsAreSorted(t *testing.T) {
	ctx := context.Background()
	s := New()
	ns := []string{"排序"}
	for _, key := range []string{"c", "a", "b"} {
		require.NoError(t, s.Put(ctx, ns, key, key))
	}
	require.NoError(t, s.Put(ctx, []string{"a:b"}, "k", 1))
	require.NoError(t, s.Put(ctx, []string{"a", "b"}, "k", 1))
	require.NoError(t, s.Put(ctx, nil, "k", 1))
	for i := 0; i < 20; i++ {
		keys, err := s.List(ctx, ns)
		require.NoError(t, err)
		require.Equal(t, []string{"a", "b", "c"}, keys)
		values, err := s.Search(ctx, ns, nil)
		require.NoError(t, err)
		require.Equal(t, []string{"a", "b", "c"}, valueKeys(values))
		require.Equal(t, [][]string{nil, {"a", "b"}, {"a:b"}, {"排序"}}, s.Namespaces())
	}
}

func TestStoreNamespacesAreOwnedCopies(t *testing.T) {
	ctx := context.Background()
	s := New()
	require.NoError(t, s.Put(ctx, []string{"users"}, "k", 1))
	namespaces := s.Namespaces()
	namespaces[0][0] = "篡改"
	require.Equal(t, [][]string{{"users"}}, s.Namespaces())
}

func valueKeys(values []*store.Value) []string {
	keys := make([]string, len(values))
	for i, value := range values {
		keys[i] = value.Key
	}
	return keys
}
