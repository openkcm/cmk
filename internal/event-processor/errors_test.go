package eventprocessor_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/openkcm/cmk/internal/constants"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
)

var errEmpty = errors.New("empty error")

func TestParseOrbitalError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected eventprocessor.OrbitalError
	}{
		{
			name:  "Should get error code and message",
			input: "TEST_CODE:TestMessage",
			expected: eventprocessor.OrbitalError{
				Code:    "TEST_CODE",
				Message: "TestMessage",
			},
		},
		{
			name:  "Should get message and default error code on non-existing code",
			input: "TestMessage",
			expected: eventprocessor.OrbitalError{
				Code:    constants.DefaultErrorCode,
				Message: "TestMessage",
			},
		},
		{
			name:  "Should have default code on non screaming snake case code",
			input: "test_code:TestMessage",
			expected: eventprocessor.OrbitalError{
				Code:    constants.DefaultErrorCode,
				Message: "test_code:TestMessage",
			},
		},
		{
			name:  "Should have default code on code with invalid characters",
			input: "TEST-CODE:TestMessage",
			expected: eventprocessor.OrbitalError{
				Code:    constants.DefaultErrorCode,
				Message: "TEST-CODE:TestMessage",
			},
		},
		{
			name:  "Should handle code and message containing the separator",
			input: "TEST_CODE:Test message : with the separator",
			expected: eventprocessor.OrbitalError{
				Code:    "TEST_CODE",
				Message: "Test message : with the separator",
			},
		},
		{
			name:  "Should handle no code and message containing the separator",
			input: "Test message : with the separator",
			expected: eventprocessor.OrbitalError{
				Code:    constants.DefaultErrorCode,
				Message: "Test message : with the separator",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := eventprocessor.ParseOrbitalError(tt.input)
			assert.Equal(t, tt.expected, res)
		})
	}
}

func TestGetOrbitalError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected string
	}{
		{
			name:     "should get error in orbital error format",
			err:      eventprocessor.ErrKeyAccessMetadataNotFound,
			expected: "UNSUPPORTED_REGION:key does not support system region",
		},
		{
			name:     "should error without orbital error format if not matched",
			err:      errEmpty,
			expected: errEmpty.Error(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := eventprocessor.GetOrbitalError(t.Context(), tt.err)
			assert.Equal(t, tt.expected, res)
		})
	}
}

func TestIsVersionMismatchError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		errorMessage string
		expected     bool
	}{
		{
			name:         "Should detect version mismatch error with correct code",
			errorMessage: "KEY_VERSION_MISMATCH:Key version does not match current version",
			expected:     true,
		},
		{
			name:         "Should detect version mismatch error with different message",
			errorMessage: "KEY_VERSION_MISMATCH:Version conflict detected",
			expected:     true,
		},
		{
			name:         "Should not detect version mismatch for different error code",
			errorMessage: "UNSUPPORTED_REGION:Region not supported",
			expected:     false,
		},
		{
			name:         "Should not detect version mismatch for message without code",
			errorMessage: "Some generic error message",
			expected:     false,
		},
		{
			name:         "Should not detect version mismatch for empty message",
			errorMessage: "",
			expected:     false,
		},
		{
			name:         "Should not detect version mismatch for similar but different code",
			errorMessage: "KEY_MISMATCH:Different error",
			expected:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := eventprocessor.IsVersionMismatchError(tt.errorMessage)
			assert.Equal(t, tt.expected, res)
		})
	}
}
