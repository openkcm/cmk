package cmk

import (
	"context"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/api/cmk/transform/importparams"
	keyTransform "github.com/openkcm/cmk/internal/api/cmk/transform/key"
	"github.com/openkcm/cmk/internal/api/cmk/transform/key/keyshared"
	"github.com/openkcm/cmk/internal/api/cmk/transform/key/transformer"
	"github.com/openkcm/cmk/internal/apierrors"
	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/utils/odata"
	"github.com/openkcm/cmk/utils/ptr"
)

var getKeysOrderSchema = odata.OrderToRepoMap{
	"name":      {DBName: repo.NameField},
	"type":      {DBName: repo.KeyTypeField},
	"state":     {DBName: repo.StateField},
	"createdAt": {DBName: repo.CreatedField},
}

// PostKeys handles the creation of a new key
func (c *APIController) PostKeys(ctx context.Context,
	request cmkapi.PostKeysRequestObject,
) (cmkapi.PostKeysResponseObject, error) {
	if request.Body.Provider == nil {
		if request.Body.Type == cmkapi.KeyTypeHYOK {
			return nil, errs.Wrap(apierrors.ErrTransformKeyFromAPI, keyshared.ErrProviderIsRequired)
		}

		defaultProvider, err := c.Manager.Keys.GetDefaultKeystoreFromCatalog()
		if err != nil {
			return nil, errs.Wrap(apierrors.ErrDefaultKeystoreNotFound, err)
		}

		request.Body.Provider = &defaultProvider
	}

	providerTransformer, err := transformer.NewPluginProviderTransformer(c.pluginCatalog, *request.Body.Provider)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrTransformKeyFromAPI, err)
	}

	dbKey, err := keyTransform.FromAPI(ctx, *request.Body, *providerTransformer)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrTransformKeyFromAPI, err)
	}

	dbKey, err = c.Manager.Keys.Create(ctx, dbKey)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrCreateKey, err)
	}

	// Get the created key from the database
	dbKey, err = c.Manager.Keys.Get(ctx, dbKey.ID)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrCreateKey, err)
	}

	cmkAPIKey, err := keyTransform.ToAPI(*dbKey)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrTransformKeyToAPI, err)
	}

	return cmkapi.PostKeys201JSONResponse(*cmkAPIKey), nil
}

// GetKeys handles retrieving all keys
func (c *APIController) GetKeys(ctx context.Context,
	request cmkapi.GetKeysRequestObject,
) (cmkapi.GetKeysResponseObject, error) {
	keyConfigID := request.Params.KeyConfigurationID

	params := odata.New(
		odata.WithPagination(request.Params.Skip, request.Params.Top, request.Params.Count),
		odata.WithOrder(request.Params.Orderby, getKeysOrderSchema),
	)
	if _, _, err := params.GetOrder(); err != nil {
		return nil, errs.Wrap(apierrors.ErrBadOdataOrderby, err)
	}

	keys, total, err := c.Manager.Keys.GetKeys(ctx, keyConfigID, params)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrQueryKeyList, err)
	}

	// Convert each Key to its response format
	values := make([]cmkapi.Key, len(keys))

	for i, dbKey := range keys {
		cmkAPIKey, err := keyTransform.ToAPI(*dbKey)
		if err != nil {
			return nil, errs.Wrap(apierrors.ErrTransformKeyToAPI, err)
		}

		// cmkAPIKey is never nil at this point
		values[i] = *cmkAPIKey
	}

	response := cmkapi.KeyList{
		Value: values,
	}

	if params.GetPagination().Count {
		response.Count = new(total)
	}

	return cmkapi.GetKeys200JSONResponse(response), err
}

// DeleteKeysKeyID handles deleting a key by its ID
func (c *APIController) DeleteKeysKeyID(ctx context.Context,
	request cmkapi.DeleteKeysKeyIDRequestObject,
) (cmkapi.DeleteKeysKeyIDResponseObject, error) {
	isPrimaryKeyDeletion, err := c.isPrimaryKeyDeletion(ctx, request)
	if err != nil {
		return nil, err
	}
	if isPrimaryKeyDeletion {
		required, err := c.Manager.Workflow.IsWorkflowRequired(ctx)
		if err != nil {
			return nil, err
		}

		if required {
			return nil, apierrors.ErrActionRequireWorkflow
		}
	}
	err = c.Manager.Keys.Delete(ctx, request.KeyID)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrDeleteKey, err)
	}

	return cmkapi.DeleteKeysKeyID204Response(struct{}{}), nil
}

// GetKeysKeyID handles retrieving a key by its ID
func (c *APIController) GetKeysKeyID(ctx context.Context,
	request cmkapi.GetKeysKeyIDRequestObject,
) (cmkapi.GetKeysKeyIDResponseObject, error) {
	dbKey, err := c.Manager.Keys.Get(ctx, request.KeyID)
	if err != nil {
		return nil, err
	}

	cmkAPIKey, err := keyTransform.ToAPI(*dbKey)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrTransformKeyToAPI, err)
	}

	return cmkapi.GetKeysKeyID200JSONResponse(*cmkAPIKey), nil
}

// UpdateKey handles updating an existing key
func (c *APIController) UpdateKey(ctx context.Context,
	request cmkapi.UpdateKeyRequestObject,
) (cmkapi.UpdateKeyResponseObject, error) {
	isPrimaryKeyStateUpdate, err := c.isPrimaryKeyStateUpdate(ctx, request)
	if err != nil {
		return nil, err
	}

	if ptr.GetSafeDeref(request.Body.IsPrimary) || isPrimaryKeyStateUpdate {
		required, err := c.Manager.Workflow.IsWorkflowRequired(ctx)
		if err != nil {
			return nil, err
		}

		if required {
			return nil, apierrors.ErrActionRequireWorkflow
		}
	}
	dbKey, err := c.Manager.Keys.UpdateKey(ctx, request.KeyID, *request.Body)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrUpdateKey, err)
	}

	cmkAPIKey, err := keyTransform.ToAPI(*dbKey)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrTransformKeyToAPI, err)
	}

	return cmkapi.UpdateKey200JSONResponse(*cmkAPIKey), nil
}

func (c *APIController) GetKeyImportParams(ctx context.Context,
	request cmkapi.GetKeyImportParamsRequestObject,
) (cmkapi.GetKeyImportParamsResponseObject, error) {
	importParams, err := c.Manager.Keys.GetImportParams(
		ctx,
		request.KeyID,
		ptr.GetSafeDeref(request.Params.Region),
	)
	if err != nil {
		return nil, err
	}

	importParamsAPI, err := importparams.ToAPI(*importParams)
	if err != nil {
		return nil, err
	}

	return cmkapi.GetKeyImportParams200JSONResponse(*importParamsAPI), nil
}

func (c *APIController) ImportKeyMaterial(ctx context.Context,
	request cmkapi.ImportKeyMaterialRequestObject,
) (cmkapi.ImportKeyMaterialResponseObject, error) {
	dbKey, err := c.Manager.Keys.ImportKeyMaterial(ctx, request.KeyID, request.Body.WrappedKeyMaterial,
		ptr.GetSafeDeref(request.Body.Region))
	if err != nil {
		return nil, err
	}

	cmkAPIKey, err := keyTransform.ToAPI(*dbKey)
	if err != nil {
		return nil, errs.Wrap(apierrors.ErrTransformKeyToAPI, err)
	}

	return cmkapi.ImportKeyMaterial201JSONResponse(*cmkAPIKey), nil
}

func (c *APIController) isPrimaryKeyStateUpdate(
	ctx context.Context,
	req cmkapi.UpdateKeyRequestObject,
) (bool, error) {
	if req.Body.Enabled == nil {
		return false, nil
	}

	key, err := c.Manager.Keys.Get(ctx, req.KeyID)
	if err != nil {
		return false, err
	}

	if key.KeyType != cmkapi.KeyTypeBYOK {
		return true, manager.ErrUpdateNonBYOKKeyStatus
	}

	// A PENDING_IMPORT BYOK key cannot be enabled/disabled, so it never needs a workflow.
	if manager.IsPendingImportBYOK(key) {
		return false, nil
	}

	if key.IsPrimary {
		return true, nil
	}

	return false, nil
}

func (c *APIController) isPrimaryKeyDeletion(
	ctx context.Context,
	req cmkapi.DeleteKeysKeyIDRequestObject,
) (bool, error) {
	key, err := c.Manager.Keys.Get(ctx, req.KeyID)
	if err != nil {
		return false, err
	}

	// Deletable BYOK states never require the delete workflow.
	if manager.IsBYOKDeletable(key) {
		return false, nil
	}

	if key.IsPrimary {
		return true, nil
	}

	return false, nil
}
