package crypto_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/common-sdk/pkg/jwtsigning"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/testutils"
	cryptoUtils "github.com/openkcm/cmk/utils/crypto"
)

func TestGeneratePrivateKey(t *testing.T) {
	tests := []struct {
		name        string
		bitSize     int
		expectedErr bool
	}{
		{
			name:        "GeneratePrivateKey_SUCCESS",
			bitSize:     2048,
			expectedErr: false,
		},
		{
			name:        "GeneratePrivateKey_ERROR",
			bitSize:     1,
			expectedErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			privateKey, err := cryptoUtils.GeneratePrivateKey(tt.bitSize)
			if tt.expectedErr {
				assert.Error(t, err)
				assert.Nil(t, privateKey)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, privateKey)
			}
		})
	}
}

func TestSignatureHandler(t *testing.T) {
	signingKey, trustedKey := testutils.NewMessageSigningKeys(t)
	signer, verifier, err := cryptoUtils.NewSignatureHandler(signingKey, []config.MessageKey{trustedKey})
	require.NoError(t, err)
	body := []byte("message to sign")
	token, err := signer.Sign(t.Context(), body)
	require.NoError(t, err)

	t.Run("signed message and key metadata", func(t *testing.T) {
		require.NoError(t, verifier.Verify(t.Context(), token, body))
		publicKey, err := jwt.ParseRSAPublicKeyFromPEM([]byte(trustedKey.Key.Value))
		require.NoError(t, err)
		parsed, err := jwt.Parse(token, func(*jwt.Token) (any, error) { return publicKey, nil })
		require.NoError(t, err)
		require.Equal(t, jwt.SigningMethodPS256, parsed.Method)
		claims, ok := parsed.Claims.(jwt.MapClaims)
		require.True(t, ok)
		require.Equal(t, signingKey.Issuer, claims["iss"])
		require.Equal(t, signingKey.KeyID, claims["kid"])
	})

	t.Run("rejects modified message", func(t *testing.T) {
		require.ErrorIs(t, verifier.Verify(t.Context(), token, []byte("modified")), jwtsigning.ErrMessageHashMismatch)
	})

	t.Run("rejects unsigned message", func(t *testing.T) {
		require.ErrorIs(t, verifier.Verify(t.Context(), "", body), jwtsigning.ErrJWTParseFailed)
	})

	t.Run("rejects unknown key ID", func(t *testing.T) {
		unknownKey := signingKey
		unknownKey.KeyID = "unknown-key"
		unknownSigner, _, err := cryptoUtils.NewSignatureHandler(unknownKey, []config.MessageKey{trustedKey})
		require.NoError(t, err)
		unknownToken, err := unknownSigner.Sign(t.Context(), body)
		require.NoError(t, err)
		require.ErrorIs(t, verifier.Verify(t.Context(), unknownToken, body), jwtsigning.ErrKidNoPublicKeyFound)
	})

	t.Run("rejects untrusted issuer", func(t *testing.T) {
		untrustedKey := signingKey
		untrustedKey.Issuer = "untrusted"
		untrustedSigner, _, err := cryptoUtils.NewSignatureHandler(untrustedKey, []config.MessageKey{trustedKey})
		require.NoError(t, err)
		untrustedToken, err := untrustedSigner.Sign(t.Context(), body)
		require.NoError(t, err)
		require.ErrorIs(t, verifier.Verify(t.Context(), untrustedToken, body), jwtsigning.ErrUntrustedIssuer)
	})

	t.Run("multiple trusted keys and wrong private key", func(t *testing.T) {
		otherSigning, otherTrusted := testutils.NewMessageSigningKeys(t)
		otherSigning.KeyID, otherTrusted.KeyID = "other-key", "other-key"
		otherSigner, multiVerifier, err := cryptoUtils.NewSignatureHandler(otherSigning, []config.MessageKey{trustedKey, otherTrusted})
		require.NoError(t, err)
		otherToken, err := otherSigner.Sign(t.Context(), body)
		require.NoError(t, err)
		require.NoError(t, multiVerifier.Verify(t.Context(), token, body))
		require.NoError(t, multiVerifier.Verify(t.Context(), otherToken, body))

		// Claim a trusted identity but sign with a different private key.
		otherSigning.KeyID = signingKey.KeyID
		wrongSigner, _, err := cryptoUtils.NewSignatureHandler(otherSigning, []config.MessageKey{trustedKey})
		require.NoError(t, err)
		wrongToken, err := wrongSigner.Sign(t.Context(), body)
		require.NoError(t, err)
		require.ErrorIs(t, verifier.Verify(t.Context(), wrongToken, body), jwtsigning.ErrJWTParseFailed)
	})

	t.Run("loads mounted PEM files", func(t *testing.T) {
		dir := t.TempDir()
		privatePath, publicPath := filepath.Join(dir, "private.pem"), filepath.Join(dir, "public.pem")
		require.NoError(t, os.WriteFile(privatePath, []byte(signingKey.Key.Value), 0o600))
		require.NoError(t, os.WriteFile(publicPath, []byte(trustedKey.Key.Value), 0o600))
		private, public := signingKey, trustedKey
		private.Key = commoncfg.SourceRef{Source: commoncfg.FileSourceValue, File: commoncfg.CredentialFile{Path: privatePath, Format: commoncfg.BinaryFileFormat}}
		public.Key = commoncfg.SourceRef{Source: commoncfg.FileSourceValue, File: commoncfg.CredentialFile{Path: publicPath, Format: commoncfg.BinaryFileFormat}}
		fileSigner, fileVerifier, err := cryptoUtils.NewSignatureHandler(private, []config.MessageKey{public})
		require.NoError(t, err)
		fileToken, err := fileSigner.Sign(t.Context(), body)
		require.NoError(t, err)
		require.NoError(t, fileVerifier.Verify(t.Context(), fileToken, body))
	})
}

func TestSignatureHandlerConfigurationErrors(t *testing.T) {
	signingKey, trustedKey := testutils.NewMessageSigningKeys(t)
	missingFile := commoncfg.SourceRef{
		Source: commoncfg.FileSourceValue,
		File:   commoncfg.CredentialFile{Path: filepath.Join(t.TempDir(), "missing.pem"), Format: commoncfg.BinaryFileFormat},
	}
	invalidPEM := commoncfg.SourceRef{Source: commoncfg.EmbeddedSourceValue, Value: "invalid PEM"}
	withSource := func(key config.MessageKey, source commoncfg.SourceRef) config.MessageKey {
		key.Key = source
		return key
	}
	tests := []struct {
		name    string
		signing config.MessageKey
		trusted []config.MessageKey
		cause   error
	}{
		{"missing private file", withSource(signingKey, missingFile), []config.MessageKey{trustedKey}, os.ErrNotExist},
		{"invalid private source", withSource(signingKey, commoncfg.SourceRef{}), []config.MessageKey{trustedKey}, nil},
		{"invalid private PEM", withSource(signingKey, invalidPEM), []config.MessageKey{trustedKey}, nil},
		{"public PEM used as private", withSource(signingKey, trustedKey.Key), []config.MessageKey{trustedKey}, nil},
		{"missing public file", signingKey, []config.MessageKey{withSource(trustedKey, missingFile)}, os.ErrNotExist},
		{"invalid public source", signingKey, []config.MessageKey{withSource(trustedKey, commoncfg.SourceRef{})}, nil},
		{"invalid public PEM", signingKey, []config.MessageKey{withSource(trustedKey, invalidPEM)}, nil},
		{"private PEM used as public", signingKey, []config.MessageKey{withSource(trustedKey, signingKey.Key)}, nil},
		{"duplicate trusted identity", signingKey, []config.MessageKey{trustedKey, trustedKey}, cryptoUtils.ErrDuplicatedTrustedKey},
		{"no trusted keys", signingKey, nil, jwtsigning.ErrNoTrustedIssuers},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signer, verifier, err := cryptoUtils.NewSignatureHandler(tt.signing, tt.trusted)
			require.ErrorIs(t, err, cryptoUtils.ErrNewSignatureHandler)
			if tt.cause != nil {
				require.ErrorIs(t, err, tt.cause)
			}
			require.Nil(t, signer)
			require.Nil(t, verifier)
		})
	}
}
