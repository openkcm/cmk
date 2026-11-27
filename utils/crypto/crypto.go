package crypto

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"

	"github.com/golang-jwt/jwt/v5"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/common-sdk/pkg/jwtsigning"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/errs"
)

const (
	PEMArmorPKCS1RSAPrivateKey = "RSA PRIVATE KEY"
)

var (
	ErrGeneratePrivateKey   = errors.New("generate private key error")
	ErrNewSignatureHandler  = errors.New("failed to create signature handler")
	ErrDuplicatedTrustedKey = errors.New("cannot have duplicated trusted message keys")
)

type SignatureHandler struct {
	privateKey *rsa.PrivateKey
	metadata   jwtsigning.KeyMetadata
	public     map[jwtsigning.KeyMetadata]*rsa.PublicKey
}

func GeneratePrivateKey(bitSize int) (*rsa.PrivateKey, error) {
	// generate CA private key
	key, err := rsa.GenerateKey(rand.Reader, bitSize)
	if err != nil {
		return nil, errs.Wrap(ErrGeneratePrivateKey, err)
	}

	return key, err
}

func NewSignatureHandler(
	signerKey config.MessageKey,
	trustedKeys []config.MessageKey,
) (*jwtsigning.Signer, *jwtsigning.Verifier, error) {
	data, err := commoncfg.LoadValueFromSourceRef(signerKey.Key)
	if err != nil {
		return nil, nil, errs.Wrap(ErrNewSignatureHandler, err)
	}
	privateKey, err := jwt.ParseRSAPrivateKeyFromPEM(data)
	if err != nil {
		return nil, nil, errs.Wrap(ErrNewSignatureHandler, err)
	}
	err = privateKey.Validate()
	if err != nil {
		return nil, nil, errs.Wrap(ErrNewSignatureHandler, err)
	}
	provider := &SignatureHandler{
		privateKey: privateKey,
		metadata:   jwtsigning.KeyMetadata{Iss: signerKey.Issuer, Kid: signerKey.KeyID},
		public:     make(map[jwtsigning.KeyMetadata]*rsa.PublicKey, len(trustedKeys)),
	}
	issuers := make(map[string]struct{}, len(trustedKeys))
	for _, key := range trustedKeys {
		metadata := jwtsigning.KeyMetadata{Iss: key.Issuer, Kid: key.KeyID}
		_, ok := provider.public[metadata]
		if ok {
			return nil, nil, errs.Wrap(ErrNewSignatureHandler, ErrDuplicatedTrustedKey)
		}
		data, err := commoncfg.LoadValueFromSourceRef(key.Key)
		if err != nil {
			return nil, nil, errs.Wrap(ErrNewSignatureHandler, err)
		}
		publicKey, err := jwt.ParseRSAPublicKeyFromPEM(data)
		if err != nil {
			return nil, nil, errs.Wrap(ErrNewSignatureHandler, err)
		}
		provider.public[metadata] = publicKey
		issuers[key.Issuer] = struct{}{}
	}

	signer, err := jwtsigning.NewSigner(provider, nil)
	if err != nil {
		return nil, nil, errs.Wrap(ErrNewSignatureHandler, err)
	}
	verifier, err := jwtsigning.NewVerifier(provider, nil, issuers)
	if err != nil {
		return nil, nil, errs.Wrap(ErrNewSignatureHandler, err)
	}
	return signer, verifier, nil
}

func (s *SignatureHandler) CurrentSigningKey(context.Context) (*rsa.PrivateKey, jwtsigning.KeyMetadata, error) {
	return s.privateKey, s.metadata, nil
}

func (s *SignatureHandler) VerificationKey(_ context.Context, issuer, keyID string) (*rsa.PublicKey, error) {
	key, ok := s.public[jwtsigning.KeyMetadata{Iss: issuer, Kid: keyID}]
	if !ok {
		return nil, fmt.Errorf("%w: issuer %q, key ID %q", jwtsigning.ErrKidNoPublicKeyFound, issuer, keyID)
	}
	return key, nil
}
