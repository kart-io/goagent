package remote

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPrincipalTransportHandlesNilRequestHeader(t *testing.T) {
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "alice"}, interfaces.AuthorityScope{})
	require.NoError(t, err)

	var gotHeader string
	tr := principalTransport{
		base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotHeader = r.Header.Get(PrincipalHeader)
			return &http.Response{StatusCode: http.StatusOK}, nil
		}),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.invalid/a2a", nil)
	require.NoError(t, err)
	req.Header = nil

	resp, err := tr.RoundTrip(req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotEmpty(t, gotHeader)
}
