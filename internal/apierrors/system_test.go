package apierrors_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/openkcm/cmk/internal/apierrors"
	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/manager"
)

func TestAPIErrorMapper_SystemKeyNotEnabled(t *testing.T) {
	for _, err := range []error{
		manager.ErrKeyIsNotEnabled,
		errs.Wrap(manager.ErrUpdateSystem, manager.ErrKeyIsNotEnabled),
	} {
		result := apierrors.APIErrorMapper.Transform(t.Context(), err)
		assert.Equal(t, "KEY_IS_NOT_ENABLED", result.Code)
		assert.Equal(t, "key is not enabled", result.Message)
		assert.Equal(t, http.StatusConflict, result.Status)
	}
}
