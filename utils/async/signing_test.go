package async_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/testutils"
	asyncUtils "github.com/openkcm/cmk/utils/async"
	cryptoUtils "github.com/openkcm/cmk/utils/crypto"
)

func TestSignAndVerifyPayload(t *testing.T) {
	signingKey, trustedKey := testutils.NewMessageSigningKeys(t)
	signer, verifier, err := cryptoUtils.NewSignatureHandler(signingKey, []config.MessageKey{trustedKey})
	require.NoError(t, err)

	body := []byte(`{"tenantId":"t1"}`)

	t.Run("round trip returns original payload", func(t *testing.T) {
		signed, err := asyncUtils.SignPayload(t.Context(), signer, body)
		require.NoError(t, err)
		require.NotEqual(t, body, signed)

		got, err := asyncUtils.UnwrapAndVerify(t.Context(), verifier, signed)
		require.NoError(t, err)
		require.Equal(t, body, got)
	})

	t.Run("nil signer leaves payload unchanged", func(t *testing.T) {
		signed, err := asyncUtils.SignPayload(t.Context(), nil, body)
		require.NoError(t, err)
		require.Equal(t, body, signed)
	})

	t.Run("nil verifier returns payload unchanged", func(t *testing.T) {
		got, err := asyncUtils.UnwrapAndVerify(t.Context(), nil, body)
		require.NoError(t, err)
		require.Equal(t, body, got)
	})

	t.Run("tampered payload is rejected", func(t *testing.T) {
		signed, err := asyncUtils.SignPayload(t.Context(), signer, body)
		require.NoError(t, err)

		var env map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(signed, &env))
		env["payload"], err = json.Marshal([]byte(`{"tenantId":"evil"}`))
		require.NoError(t, err)
		tampered, err := json.Marshal(env)
		require.NoError(t, err)

		got, err := asyncUtils.UnwrapAndVerify(t.Context(), verifier, tampered)
		require.ErrorIs(t, err, asyncUtils.ErrInvalidSignature)
		require.Nil(t, got)
	})

	t.Run("unsigned payload is rejected when verification is enabled", func(t *testing.T) {
		got, err := asyncUtils.UnwrapAndVerify(t.Context(), verifier, body)
		require.ErrorIs(t, err, asyncUtils.ErrMissingSignature)
		require.Nil(t, got)
	})

	t.Run("malformed envelope is rejected when verification is enabled", func(t *testing.T) {
		got, err := asyncUtils.UnwrapAndVerify(t.Context(), verifier, []byte("{not json"))
		require.ErrorIs(t, err, asyncUtils.ErrMissingSignature)
		require.Nil(t, got)
	})
}
