package testutils

import (
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/utils/crypto"
)

func NewMessageSigningKeys(t *testing.T) (config.MessageKey, config.MessageKey) {
	t.Helper()
	privateKey, err := crypto.GeneratePrivateKey(3072)
	require.NoError(t, err)
	publicKey, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	require.NoError(t, err)
	signingKey := config.MessageKey{
		Issuer: "test-cmk", KeyID: "test-key",
		Key: commoncfg.SourceRef{Source: commoncfg.EmbeddedSourceValue, Value: string(pem.EncodeToMemory(&pem.Block{
			Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
		}))},
	}
	trustedKey := signingKey
	trustedKey.Key.Value = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicKey}))
	return signingKey, trustedKey
}
