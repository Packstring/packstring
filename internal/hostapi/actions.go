package hostapi

import (
	"errors"
	"fmt"
)

// Device scopes, as the agent's device store records them.
const (
	ScopeView    = "view"
	ScopeControl = "control"
)

// CapabilityActions is in Info.Capabilities when the agent serves
// ActionsPath and SessionPath.
const CapabilityActions = "actions"
const CapabilityPower = "power"

// Model actions a control-scope device may request.
const (
	ActionLoad   = "load"
	ActionUnload = "unload"
	// ActionSwap unloads From, then loads Model.
	ActionSwap = "swap"
)

// Action results.
const (
	// ResultAccepted means llama-swap took the request and the model is
	// loading; the snapshots show when it is ready or failed.
	ResultAccepted = "accepted"
	ResultOK       = "ok"
	ResultRefused  = "refused"
	ResultFailed   = "failed"
)

// MaxActionBody bounds a POSTed ActionRequest.
const MaxActionBody = 4 << 10

// ErrAlreadyLoading is returned by a controller asked to load a model that
// is already loading; the request is then a no-op.
var ErrAlreadyLoading = errors.New("model is already loading")

// Session is the calling device's own pairing record, without secrets.
type Session struct {
	DeviceID string `json:"deviceId"`
	Label    string `json:"label"`
	Scope    string `json:"scope"`
	// Actions are the action names this device may call on this host; empty
	// for a view device or a host without a controller.
	Actions []string `json:"actions"`
}

// ActionRequest is the body of POST ActionsPath. Model and From are model IDs
// from the host's own config; there is no field for a URL, path or command.
type ActionRequest struct {
	RequestID string `json:"requestId"`
	Action    string `json:"action"`
	Model     string `json:"model"`
	From      string `json:"from,omitempty"`
}

// ActionResult answers an ActionRequest.
type ActionResult struct {
	RequestID string `json:"requestId"`
	Action    string `json:"action"`
	Model     string `json:"model"`
	From      string `json:"from,omitempty"`
	Result    string `json:"result"`
	Message   string `json:"message,omitempty"`
}

// Validate checks the shape of a request; whether its models exist is the
// agent's job.
func (r ActionRequest) Validate() error {
	if err := ValidateRequestID(r.RequestID); err != nil {
		return err
	}
	if err := validModelID(r.Model, "model"); err != nil {
		return err
	}
	switch r.Action {
	case ActionLoad, ActionUnload:
		if r.From != "" {
			return fmt.Errorf("%s takes no \"from\"", r.Action)
		}
	case ActionSwap:
		if err := validModelID(r.From, "from"); err != nil {
			return err
		}
		if r.From == r.Model {
			return errors.New("swap needs two different models")
		}
	default:
		return fmt.Errorf("unknown action %q", r.Action)
	}
	return nil
}

// ValidateRequestID accepts 1-64 characters of [A-Za-z0-9._-], so the ID is
// safe in logs and audit lines.
func ValidateRequestID(id string) error {
	if id == "" || len(id) > 64 {
		return errors.New("requestId must be 1-64 characters")
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return errors.New("requestId may only use letters, digits, '.', '_' and '-'")
		}
	}
	return nil
}

func validModelID(id, field string) error {
	if id == "" {
		return fmt.Errorf("%q is required", field)
	}
	if len(id) > 256 {
		return fmt.Errorf("%q is too long", field)
	}
	for _, c := range id {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("%q contains a control character", field)
		}
	}
	return nil
}
