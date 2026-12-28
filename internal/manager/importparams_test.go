package manager_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/testutils"
)

func TestBuildImportParamsFromAPI(t *testing.T) {
	t.Parallel()

	validTime := time.Now().Add(24 * time.Hour)
	validTimeStr := validTime.Format(time.RFC3339)
	publicKey := "-----BEGIN PUBLIC KEY-----\nMIIBIjANBgkqhkiG9w0B..."
	wrappingAlgorithm := string(cmkapi.WrappingAlgorithmNameCKMRSAAESKEYWRAP)
	hashFunction := string(cmkapi.WrappingAlgorithmHashFunctionSHA256)
	providerParams := "example-import-token"

	key := testutils.NewKey(func(k *model.Key) {
		k.Provider = providerTest
	})

	t.Run("AWS_ValidParams", func(t *testing.T) {
		fields := map[string]any{
			"publicKey":         publicKey,
			"wrappingAlgorithm": wrappingAlgorithm,
			"hashFunction":      hashFunction,
			"providerParams":    providerParams,
			"validTo":           validTimeStr,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, key.ID, result.KeyID)
		assert.NotEqual(t, uuid.Nil, result.ID)
		assert.Nil(t, result.ReplicaKeyID)
		assert.Equal(t, publicKey, result.PublicKeyPEM)
		assert.Equal(t, cmkapi.WrappingAlgorithmName(wrappingAlgorithm), result.WrappingAlg)
		assert.Equal(t, cmkapi.WrappingAlgorithmHashFunction(hashFunction), result.HashFunction)
		assert.NotNil(t, result.Expires)
		assert.WithinDuration(t, validTime, *result.Expires, time.Second)

		var providerParamsResult map[string]any

		err = json.Unmarshal(result.ProviderParameters, &providerParamsResult)
		assert.NoError(t, err)
		assert.Equal(t, providerParams, providerParamsResult["providerParams"])
	})

	t.Run("AWS_MissingPublicKey", func(t *testing.T) {
		fields := map[string]any{
			"wrappingAlgorithm": wrappingAlgorithm,
			"hashFunction":      hashFunction,
			"providerParams":    providerParams,
			"validTo":           validTimeStr,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("AWS_MissingWrappingAlgorithm", func(t *testing.T) {
		fields := map[string]any{
			"publicKey":      publicKey,
			"hashFunction":   hashFunction,
			"providerParams": providerParams,
			"validTo":        validTimeStr,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("AWS_MissingHashFunction", func(t *testing.T) {
		fields := map[string]any{
			"publicKey":         publicKey,
			"wrappingAlgorithm": wrappingAlgorithm,
			"providerParams":    providerParams,
			"validTo":           validTimeStr,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("AWS_MissingImportToken", func(t *testing.T) {
		fields := map[string]any{
			"publicKey":         publicKey,
			"wrappingAlgorithm": wrappingAlgorithm,
			"hashFunction":      hashFunction,
			"validTo":           validTimeStr,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("AWS_MissingValidTo", func(t *testing.T) {
		fields := map[string]any{
			"publicKey":         publicKey,
			"wrappingAlgorithm": wrappingAlgorithm,
			"hashFunction":      hashFunction,
			"providerParams":    providerParams,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Nil(t, result.Expires)
	})

	t.Run("AWS_InvalidValidToFormat", func(t *testing.T) {
		fields := map[string]any{
			"publicKey":         publicKey,
			"wrappingAlgorithm": wrappingAlgorithm,
			"hashFunction":      hashFunction,
			"providerParams":    providerParams,
			"validTo":           "invalid-date-format",
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("UnsupportedProvider", func(t *testing.T) {
		keyUnknownProvider := testutils.NewKey(func(k *model.Key) {
			k.Provider = "UNKNOWN_PROVIDER"
		})
		fields := map[string]any{
			"publicKey":         publicKey,
			"wrappingAlgorithm": wrappingAlgorithm,
			"hashFunction":      hashFunction,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(keyUnknownProvider, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("AWS_NilImportParameters", func(t *testing.T) {
		response := &keymanagement.GetImportParametersResponse{ImportParameters: nil}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("AWSEmptyFields", func(t *testing.T) {
		key := testutils.NewKey(func(k *model.Key) {
			k.Provider = providerTest
		})
		fields := map[string]any{
			"publicKey":         "",
			"wrappingAlgorithm": wrappingAlgorithm,
			"hashFunction":      hashFunction,
			"providerParams":    providerParams,
			"validTo":           validTimeStr,
		}
		// fields is already map[string]any
		response := &keymanagement.GetImportParametersResponse{ImportParameters: fields}

		result, err := manager.BuildImportParamsFromAPI(key, response)
		assert.Error(t, err)
		assert.Nil(t, result)
	})
}

func TestBuildReplicaImportParamsFromAPI(t *testing.T) {
	t.Parallel()

	replica := &model.ReplicaKey{ID: uuid.New(), KeyID: uuid.New()}
	response := &keymanagement.GetImportParametersResponse{ImportParameters: map[string]any{
		"publicKey":         "replica-public-key",
		"wrappingAlgorithm": string(cmkapi.WrappingAlgorithmNameCKMRSAAESKEYWRAP),
		"hashFunction":      string(cmkapi.WrappingAlgorithmHashFunctionSHA256),
		"providerParams":    "replica-token",
	}}
	params, err := manager.BuildReplicaImportParamsFromAPI(replica, response)
	require.NoError(t, err)
	assert.NotEqual(t, uuid.Nil, params.ID)
	assert.Equal(t, replica.KeyID, params.KeyID)
	assert.Equal(t, &replica.ID, params.ReplicaKeyID)
}
