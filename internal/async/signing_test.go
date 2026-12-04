package async_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/testutils"
	asyncUtils "github.com/openkcm/cmk/utils/async"
	cryptoUtils "github.com/openkcm/cmk/utils/crypto"
)

func TestVerifyTaskPayload(t *testing.T) {
	signingKey, trustedKey := testutils.NewMessageSigningKeys(t)
	signer, verifier, err := cryptoUtils.NewSinatureHandler(signingKey, []config.MessageKey{trustedKey})
	require.NoError(t, err)

	body := []byte(`{"tenantId":"t1"}`)
	signed, err := asyncUtils.SignPayload(t.Context(), signer, body)
	require.NoError(t, err)

	t.Run("nil verifier passes payload through", func(t *testing.T) {
		async.SetAsyncVerifier(nil)
		got, err := async.VerifyTaskPayload(t.Context(), body)
		require.NoError(t, err)
		require.Equal(t, body, got)
	})

	t.Run("installed verifier accepts a signed payload", func(t *testing.T) {
		async.SetAsyncVerifier(verifier)
		t.Cleanup(func() { async.SetAsyncVerifier(nil) })

		got, err := async.VerifyTaskPayload(t.Context(), signed)
		require.NoError(t, err)
		require.Equal(t, body, got)
	})

	t.Run("installed verifier rejects an unsigned payload", func(t *testing.T) {
		async.SetAsyncVerifier(verifier)
		t.Cleanup(func() { async.SetAsyncVerifier(nil) })

		got, err := async.VerifyTaskPayload(t.Context(), body)
		require.ErrorIs(t, err, asyncUtils.ErrMissingSignature)
		require.Nil(t, got)
	})

	t.Run("client signs a payload the verifier accepts", func(t *testing.T) {
		async.SetAsyncVerifier(verifier)
		t.Cleanup(func() { async.SetAsyncVerifier(nil) })

		client := async.NewSigningClient(signer)
		clientSigned, err := client.Sign(t.Context(), body)
		require.NoError(t, err)

		got, err := async.VerifyTaskPayload(t.Context(), clientSigned)
		require.NoError(t, err)
		require.Equal(t, body, got)
	})
}
