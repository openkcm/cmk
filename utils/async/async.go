package async

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"

	"github.com/openkcm/common-sdk/pkg/auth"
	"github.com/openkcm/common-sdk/pkg/jwtsigning"

	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/errs"
	ctxUtils "github.com/openkcm/cmk/utils/context"
)

var (
	ErrParsingPayload   = errors.New("could not parse task payload")
	ErrMissingSignature = errors.New("task payload is not signed")
	ErrInvalidSignature = errors.New("task payload signature is invalid")
)

// taskVerifier is nil until SetVerifier runs; a nil verifier skips verification,
// so an unconfigured deployment keeps working.
var taskVerifier atomic.Pointer[verifierHolder]

type verifierHolder struct{ verifier *jwtsigning.Verifier }

// SetVerifier installs the process-wide verifier applied by VerifyPayload.
// Call once at worker startup.
func SetVerifier(v *jwtsigning.Verifier) {
	if v == nil {
		taskVerifier.Store(nil)
	} else {
		taskVerifier.Store(&verifierHolder{verifier: v})
	}
}

func defaultVerifier() *jwtsigning.Verifier {
	if h := taskVerifier.Load(); h != nil {
		return h.verifier
	}
	return nil
}

// TaskPayload represents the payload for an async task, including tenant context.
type TaskPayload struct {
	TenantID     string
	BusinessData auth.ClientData
	Data         []byte
}

func NewTaskPayload(ctx context.Context, data []byte) TaskPayload {
	tenantID, err := ctxUtils.ExtractTenantID(ctx)
	if err != nil {
		tenantID = ""
	}

	businessUserData, err := ctxUtils.ExtractBusinessUserData(ctx)
	if err != nil {
		businessUserData = &auth.ClientData{}
	}

	return TaskPayload{
		TenantID:     tenantID,
		BusinessData: *businessUserData,
		Data:         data,
	}
}

func ParseTaskPayload(payload []byte) (TaskPayload, error) {
	var p TaskPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return TaskPayload{}, errs.Wrap(ErrParsingPayload, err)
	}

	return p, nil
}

func (p *TaskPayload) InjectContext(ctx context.Context) context.Context {
	if p.TenantID != "" {
		ctx = ctxUtils.CreateTenantContext(ctx, p.TenantID)
	}

	ctx = context.WithValue(ctx, constants.UserType, constants.InternalUser)
	return context.WithValue(ctx, constants.BusinessUserData, &p.BusinessData)
}

func (p *TaskPayload) ToBytes() ([]byte, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, errs.Wrap(ErrParsingPayload, err)
	}

	return data, nil
}

// SignPayload returns data wrapped in a signed envelope, or data unchanged when
// signer is nil (signing disabled).
func SignPayload(ctx context.Context, signer *jwtsigning.Signer, data []byte) ([]byte, error) {
	if signer == nil {
		return data, nil
	}

	token, err := signer.Sign(ctx, data)
	if err != nil {
		return nil, errs.Wrap(ErrParsingPayload, err)
	}

	return json.Marshal(signedEnvelope{Payload: data, Token: token})
}

// UnwrapAndVerify returns the inner payload only after its signature verifies;
// a nil verifier returns data unchanged (verification disabled). It never returns
// an unverified payload alongside an error.
func UnwrapAndVerify(ctx context.Context, verifier *jwtsigning.Verifier, data []byte) ([]byte, error) {
	if verifier == nil {
		return data, nil
	}

	env, ok := decodeEnvelope(data)
	if !ok {
		return nil, ErrMissingSignature
	}

	if err := verifier.Verify(ctx, env.Token, env.Payload); err != nil {
		return nil, errs.Wrap(ErrInvalidSignature, err)
	}

	return env.Payload, nil
}

func VerifyPayload(ctx context.Context, data []byte) ([]byte, error) {
	return UnwrapAndVerify(ctx, defaultVerifier(), data)
}

type signedEnvelope struct {
	Payload []byte `json:"payload"`
	Token   string `json:"token"`
}

func decodeEnvelope(data []byte) (signedEnvelope, bool) {
	var env signedEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return signedEnvelope{}, false
	}
	if env.Token == "" || len(env.Payload) == 0 {
		return signedEnvelope{}, false
	}
	return env, true
}

// TenantListPayload represents a payload containing a list of tenant IDs.
// Can be used to trigger multi-tenant tasks to process specific tenants.
type TenantListPayload struct {
	TenantIDs []string
}

func NewTenantListPayload(tenantIDs []string) TenantListPayload {
	return TenantListPayload{
		TenantIDs: tenantIDs,
	}
}

func ParseTenantListPayload(payload []byte) (TenantListPayload, error) {
	var p TenantListPayload

	err := json.Unmarshal(payload, &p)
	if err != nil {
		return TenantListPayload{}, errs.Wrap(ErrParsingPayload, err)
	}

	return p, nil
}

func (p *TenantListPayload) ToBytes() ([]byte, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, errs.Wrap(ErrParsingPayload, err)
	}

	return data, nil
}
