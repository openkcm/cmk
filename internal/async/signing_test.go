package async_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/testutils"
	asyncUtils "github.com/openkcm/cmk/utils/async"
	cryptoUtils "github.com/openkcm/cmk/utils/crypto"
)

func TestVerifyMiddleware(t *testing.T) {
	signingKey, trustedKey := testutils.NewMessageSigningKeys(t)
	signer, verifier, err := cryptoUtils.NewSignatureHandler(signingKey, []config.MessageKey{trustedKey})
	require.NoError(t, err)

	plain := []byte(`{"TenantID":"t1"}`)
	signed, err := asyncUtils.SignPayload(t.Context(), signer, plain)
	require.NoError(t, err)

	run := func(taskPayload []byte) ([]byte, error) {
		var seen []byte
		h := func(_ context.Context, task *asynq.Task) error {
			seen = task.Payload()
			return nil
		}
		err := async.VerifyMiddleware(h)(t.Context(), asynq.NewTask("t", taskPayload))
		return seen, err
	}

	t.Run("no verifier passes payload through untouched", func(t *testing.T) {
		asyncUtils.SetVerifier(nil)
		seen, err := run(plain)
		require.NoError(t, err)
		require.Equal(t, plain, seen)
	})

	t.Run("empty payload passes through", func(t *testing.T) {
		asyncUtils.SetVerifier(verifier)
		t.Cleanup(func() { asyncUtils.SetVerifier(nil) })
		seen, err := run(nil)
		require.NoError(t, err)
		require.Nil(t, seen)
	})

	t.Run("handler receives verified inner payload", func(t *testing.T) {
		asyncUtils.SetVerifier(verifier)
		t.Cleanup(func() { asyncUtils.SetVerifier(nil) })
		seen, err := run(signed)
		require.NoError(t, err)
		require.Equal(t, plain, seen)
	})

	t.Run("unsigned payload is rejected", func(t *testing.T) {
		asyncUtils.SetVerifier(verifier)
		t.Cleanup(func() { asyncUtils.SetVerifier(nil) })
		_, err := run(plain)
		require.ErrorIs(t, err, asyncUtils.ErrMissingSignature)
	})

	t.Run("tampered payload is rejected", func(t *testing.T) {
		asyncUtils.SetVerifier(verifier)
		t.Cleanup(func() { asyncUtils.SetVerifier(nil) })

		var env map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(signed, &env))
		env["payload"], err = json.Marshal([]byte(`{"TenantID":"victim"}`))
		require.NoError(t, err)
		tampered, err := json.Marshal(env)
		require.NoError(t, err)

		_, err = run(tampered)
		require.ErrorIs(t, err, asyncUtils.ErrInvalidSignature)
	})
}
