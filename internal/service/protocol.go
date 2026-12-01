// Package service contains the small control protocol used by the optional
// Windows llama-swap service. The wire format is platform independent so it
// can be tested without a Windows machine.
package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/langateway"
	"github.com/packstring/packstring/internal/power"
	"github.com/packstring/packstring/internal/supervisor"
)

const (
	ProtocolVersion = 1
	maxMessageSize  = 1024 * 1024
)

// Action is one request the GUI can send to the service.
type Action string

const (
	ActionStart          Action = "start"
	ActionStop           Action = "stop"
	ActionRestart        Action = "restart"
	ActionStatus         Action = "status"
	ActionLogs           Action = "logs"
	ActionReload         Action = "reload"
	ActionSyncRunning    Action = "sync-running"
	ActionLinesSince     Action = "lines-since"
	ActionListDevices    Action = "list-devices"
	ActionListProcesses  Action = "list-processes"
	ActionGateway        Action = "gateway"
	ActionAdminEnroll    Action = "admin-enroll"
	ActionAdminDevices   Action = "admin-devices"
	ActionAdminRevoke    Action = "admin-revoke"
	ActionGaming         Action = "gaming"
	ActionPowerStatus    Action = "power-status"
	ActionPowerSet       Action = "power-set"
	ActionPowerRestore   Action = "power-restore"
	ActionPowerEnergy    Action = "power-energy"
	ActionPowerAutomatic Action = "power-automatic"
)

// AppVersion is Packstring's own version, set by main before the service
// starts; the host contract reports it as the agent version.
var AppVersion = "dev"

// Config is the service-owned launch configuration. These are resolved paths,
// not environment-relative defaults: the service account has its own profile.
type Config struct {
	Binary               string `json:"binary"`
	Config               string `json:"config"`
	Listen               string `json:"listen"`
	UserSID              string `json:"userSid"`
	RestoreLastModels    bool   `json:"restoreLastModels"`
	PowerProfilesEnabled bool   `json:"powerProfilesEnabled"`
	AdminListen          string `json:"adminListen,omitempty"`
}

// Request is a single newline-delimited JSON message.
type Request struct {
	Version        int               `json:"version"`
	ID             string            `json:"id"`
	Action         Action            `json:"action"`
	Lines          int               `json:"lines,omitempty"`
	Config         *Config           `json:"config,omitempty"`
	Binary         string            `json:"binary,omitempty"`
	Env            []string          `json:"env,omitempty"`
	Gateway        *GatewayConfig    `json:"gateway,omitempty"`
	Gaming         *GamingConfig     `json:"gaming,omitempty"`
	AdminLabel     string            `json:"adminLabel,omitempty"`
	AdminCSR       []byte            `json:"adminCsr,omitempty"`
	AdminPublicKey []byte            `json:"adminPublicKey,omitempty"`
	AdminDeviceID  string            `json:"adminDeviceId,omitempty"`
	PowerRequest   *power.SetRequest `json:"powerRequest,omitempty"`
	PowerIdentity  gpu.Identity      `json:"powerIdentity,omitempty"`
	PowerAutomatic *bool             `json:"powerAutomatic,omitempty"`
}

// GatewayConfig contains only the service-safe LAN gateway settings. Key
// plaintext never crosses the pipe.
type GatewayConfig struct {
	Enabled             bool                 `json:"enabled"`
	Listen              string               `json:"listen"`
	KeyHashes           []langateway.KeyHash `json:"keyHashes,omitempty"`
	BatchSwaps          bool                 `json:"batchSwaps"`
	SwapDwellSeconds    int                  `json:"swapDwellSeconds,omitempty"`
	QueueTimeoutSeconds int                  `json:"queueTimeoutSeconds,omitempty"`
}

// GatewayHit is label-only request history used by the GUI to keep activity
// history useful while the service owns the listener.
type GatewayHit struct {
	ClientIP string    `json:"clientIp"`
	Label    string    `json:"label"`
	At       time.Time `json:"at"`
}

type GatewayStatus struct {
	Running         bool                    `json:"running"`
	URL             string                  `json:"url,omitempty"`
	Error           string                  `json:"error,omitempty"`
	Hits            []GatewayHit            `json:"hits,omitempty"`
	Queue           []langateway.QueueEntry `json:"queue,omitempty"`
	Usage           []langateway.KeyUsage   `json:"usage,omitempty"`
	Gaming          bool                    `json:"gaming"`
	ChangingGaming  bool                    `json:"changingGaming,omitempty"`
	RestoringGaming bool                    `json:"restoringGaming,omitempty"`
	GamingModels    []string                `json:"gamingModels,omitempty"`
	GamingMessage   string                  `json:"gamingMessage,omitempty"`
}

type GamingConfig struct {
	Enabled bool `json:"enabled"`
}

// LlamaServerProcess is the small process view calibration needs. CommandLine
// is redacted before it crosses the service boundary.
type LlamaServerProcess struct {
	PID         int    `json:"pid"`
	CommandLine string `json:"commandLine"`
}

// Response is the matching reply. Only fields needed by the action are set.
type Response struct {
	Version        int                `json:"version"`
	ID             string             `json:"id"`
	OK             bool               `json:"ok"`
	Error          string             `json:"error,omitempty"`
	Status         *supervisor.Status `json:"status,omitempty"`
	Binary         string             `json:"binary,omitempty"`
	ServiceVersion string             `json:"serviceVersion,omitempty"`
	// PackstringVersion is the version of the Packstring.exe process that
	// owns this pipe. ServiceVersion remains llama-swap's version.
	PackstringVersion  string               `json:"packstringVersion,omitempty"`
	Logs               []string             `json:"logs,omitempty"`
	DeviceOutput       string               `json:"deviceOutput,omitempty"`
	Lines              []LogLine            `json:"lines,omitempty"`
	NextSeq            int64                `json:"nextSeq,omitempty"`
	Gateway            *GatewayStatus       `json:"gateway,omitempty"`
	Processes          []LlamaServerProcess `json:"processes,omitempty"`
	RestoreState       string               `json:"restoreState,omitempty"`
	RestoreMessage     string               `json:"restoreMessage,omitempty"`
	RestoreCount       int                  `json:"restoreCount,omitempty"`
	AdminCertificate   []byte               `json:"adminCertificate,omitempty"`
	AdminCACertificate []byte               `json:"adminCaCertificate,omitempty"`
	AdminFingerprint   string               `json:"adminFingerprint,omitempty"`
	AdminListen        string               `json:"adminListen,omitempty"`
	AdminDevice        *adminapi.Device     `json:"adminDevice,omitempty"`
	AdminDevices       []adminapi.Device    `json:"adminDevices,omitempty"`
	PowerSnapshot      *power.Snapshot      `json:"powerSnapshot,omitempty"`
	PowerDevice        *power.Device        `json:"powerDevice,omitempty"`
	PowerEnergyMiliJ   uint64               `json:"powerEnergyMillijoules,omitempty"`
}

type AdminEnrollmentRequest struct {
	Label     string
	CSR       []byte
	PublicKey []byte
}

type AdminEnrollment struct {
	Certificate   []byte
	CACertificate []byte
	Fingerprint   string
	Listen        string
	Device        adminapi.Device
}

// StatusInfo is the status plus details of the binary owned by the service.
// The fields are optional so older service responses remain readable.
type StatusInfo struct {
	Status            supervisor.Status
	Binary            string
	Version           string // llama-swap version
	PackstringVersion string // Packstring service version; empty from older services
}

// LogLine is a durable llama-swap or service event with its service sequence.
// The GUI uses the original time when it imports the line into its own store.
type LogLine struct {
	Seq    int64     `json:"seq"`
	Time   time.Time `json:"time"`
	Source string    `json:"source"`
	Level  string    `json:"level,omitempty"`
	Text   string    `json:"text"`
}

// ErrUnavailable means the installed service process did not accept a pipe
// connection. It is distinct from a command failure returned by the service.
var ErrUnavailable = errors.New("service unavailable")

// EncodeMessage encodes one complete wire message.
func EncodeMessage(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b)+1 > maxMessageSize {
		return nil, fmt.Errorf("service message is too large")
	}
	return append(b, '\n'), nil
}

// DecodeMessage decodes one complete wire message.
func DecodeMessage(b []byte, v any) error {
	if len(b) == 0 || len(b) > maxMessageSize {
		return errors.New("invalid service message size")
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("decode service message: %w", err)
	}
	return nil
}

// ReadMessage reads one newline-delimited message from r.
func ReadMessage(r *bufio.Reader, v any) error {
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		b = append(b, part...)
		if len(b) > maxMessageSize {
			return errors.New("invalid service message size")
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
	return DecodeMessage(b[:len(b)-1], v)
}

// WriteMessage writes one complete wire message.
func WriteMessage(w io.Writer, v any) error {
	b, err := EncodeMessage(v)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// Transport is implemented by the Windows named-pipe adapter and by tests.
type Transport interface {
	Call(context.Context, Request) (Response, error)
}

// TransportFunc adapts a function to Transport.
type TransportFunc func(context.Context, Request) (Response, error)

func (f TransportFunc) Call(ctx context.Context, req Request) (Response, error) {
	return f(ctx, req)
}

// Client is the pure request/response client used by the GUI.
type Client struct {
	transport Transport
	sequence  atomic.Uint64
}

func NewClient(t Transport) *Client { return &Client{transport: t} }

func (c *Client) call(ctx context.Context, action Action, lines int, cfg *Config) (Response, error) {
	if c == nil || c.transport == nil {
		return Response{}, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: action, Lines: lines, Config: cfg}
	return c.callRequest(ctx, req)
}

func (c *Client) callRequest(ctx context.Context, req Request) (Response, error) {
	if c == nil || c.transport == nil {
		return Response{}, ErrUnavailable
	}
	resp, err := c.transport.Call(ctx, req)
	if err != nil {
		return Response{}, err
	}
	if resp.Version != ProtocolVersion || resp.ID != req.ID {
		return Response{}, errors.New("invalid service response")
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "service command failed"
		}
		return Response{}, errors.New(resp.Error)
	}
	return resp, nil
}

func (c *Client) Status(ctx context.Context) (supervisor.Status, error) {
	info, err := c.StatusInfo(ctx)
	if err != nil {
		return supervisor.Status{}, err
	}
	return info.Status, nil
}

// StatusInfo returns the service-owned binary details along with its status.
func (c *Client) StatusInfo(ctx context.Context) (StatusInfo, error) {
	r, err := c.call(ctx, ActionStatus, 0, nil)
	if err != nil {
		return StatusInfo{}, err
	}
	if r.Status == nil {
		return StatusInfo{}, errors.New("service response has no status")
	}
	status := *r.Status
	status.RestoreState, status.RestoreMessage, status.RestoreCount = r.RestoreState, r.RestoreMessage, r.RestoreCount
	return StatusInfo{Status: status, Binary: r.Binary, Version: r.ServiceVersion, PackstringVersion: r.PackstringVersion}, nil
}

func (c *Client) Start(ctx context.Context) error {
	_, err := c.call(ctx, ActionStart, 0, nil)
	return err
}
func (c *Client) Stop(ctx context.Context) error {
	_, err := c.call(ctx, ActionStop, 0, nil)
	return err
}
func (c *Client) Restart(ctx context.Context) error {
	_, err := c.call(ctx, ActionRestart, 0, nil)
	return err
}

func (c *Client) Logs(ctx context.Context, n int) ([]string, error) {
	r, err := c.call(ctx, ActionLogs, n, nil)
	if err != nil {
		return nil, err
	}
	return r.Logs, nil
}

// LinesSince returns durable service lines after seq. Request.Lines carries
// the sequence for compatibility with the existing request shape.
func (c *Client) LinesSince(ctx context.Context, seq int64) ([]LogLine, int64, error) {
	if seq < 0 || uint64(seq) > uint64(^uint(0)>>1) {
		return nil, seq, errors.New("service log sequence is out of range")
	}
	r, err := c.call(ctx, ActionLinesSince, int(seq), nil)
	if err != nil {
		return nil, seq, err
	}
	return r.Lines, r.NextSeq, nil
}

func (c *Client) Reload(ctx context.Context, cfg Config) error {
	_, err := c.call(ctx, ActionReload, 0, &cfg)
	return err
}

// SyncRunning tells the service to record the current /running response now.
// The GUI uses it after an intentional unload, before the next poll interval.
func (c *Client) SyncRunning(ctx context.Context) error {
	_, err := c.call(ctx, ActionSyncRunning, 0, nil)
	return err
}

// ApplyGateway sends gateway settings and returns the service's real listener
// status. A nil config only asks for the current status.
func (c *Client) ApplyGateway(ctx context.Context, cfg *GatewayConfig) (GatewayStatus, error) {
	var r Response
	var err error
	if cfg == nil {
		r, err = c.call(ctx, ActionGateway, 0, nil)
	} else {
		if c == nil || c.transport == nil {
			return GatewayStatus{}, ErrUnavailable
		}
		req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionGateway, Gateway: cfg}
		resp, callErr := c.transport.Call(ctx, req)
		if callErr != nil {
			return GatewayStatus{}, callErr
		}
		if resp.Version != ProtocolVersion || resp.ID != req.ID {
			return GatewayStatus{}, errors.New("invalid service response")
		}
		if !resp.OK {
			if resp.Error == "" {
				resp.Error = "service command failed"
			}
			return GatewayStatus{}, errors.New(resp.Error)
		}
		r = resp
	}
	if err != nil {
		return GatewayStatus{}, err
	}
	if r.Gateway == nil {
		return GatewayStatus{}, errors.New("service response has no gateway status")
	}
	return *r.Gateway, nil
}

func (c *Client) GatewayStatus(ctx context.Context) (GatewayStatus, error) {
	return c.ApplyGateway(ctx, nil)
}

func (c *Client) SetGaming(ctx context.Context, enabled bool) (GatewayStatus, error) {
	if c == nil || c.transport == nil {
		return GatewayStatus{}, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionGaming, Gaming: &GamingConfig{Enabled: enabled}}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return GatewayStatus{}, err
	}
	if r.Gateway == nil {
		return GatewayStatus{}, errors.New("service response has no gaming status")
	}
	return *r.Gateway, nil
}

func (c *Client) GamingStatus(ctx context.Context) (GatewayStatus, error) {
	if c == nil || c.transport == nil {
		return GatewayStatus{}, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionGaming}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return GatewayStatus{}, err
	}
	if r.Gateway == nil {
		return GatewayStatus{}, errors.New("service response has no gaming status")
	}
	return *r.Gateway, nil
}

// ListDevices asks the service for the raw llama-server device listing. The
// caller parses it so GUI and service probes share the same parser.
func (c *Client) ListDevices(ctx context.Context, binary string, env []string) (string, error) {
	if c == nil || c.transport == nil {
		return "", ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionListDevices, Binary: binary, Env: env}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return "", err
	}
	return r.DeviceOutput, nil
}

// LlamaServerProcesses asks the service for the llama-server processes it
// owns. The service filters by its llama-swap process tree.
func (c *Client) LlamaServerProcesses(ctx context.Context) ([]LlamaServerProcess, error) {
	if c == nil || c.transport == nil {
		return nil, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionListProcesses}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	return r.Processes, nil
}

func (c *Client) AdminEnroll(ctx context.Context, enrollment AdminEnrollmentRequest) (AdminEnrollment, error) {
	if c == nil || c.transport == nil {
		return AdminEnrollment{}, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionAdminEnroll,
		AdminLabel: enrollment.Label, AdminCSR: enrollment.CSR, AdminPublicKey: enrollment.PublicKey}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return AdminEnrollment{}, err
	}
	if r.AdminDevice == nil {
		return AdminEnrollment{}, errors.New("service response has no admin device")
	}
	return AdminEnrollment{Certificate: r.AdminCertificate, CACertificate: r.AdminCACertificate, Fingerprint: r.AdminFingerprint,
		Listen: r.AdminListen, Device: *r.AdminDevice}, nil
}

func (c *Client) AdminDevices(ctx context.Context) ([]adminapi.Device, error) {
	if c == nil || c.transport == nil {
		return nil, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionAdminDevices}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	return append([]adminapi.Device(nil), r.AdminDevices...), nil
}

func (c *Client) AdminRevoke(ctx context.Context, id string) error {
	if c == nil || c.transport == nil {
		return ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionAdminRevoke, AdminDeviceID: id}
	_, err := c.callRequest(ctx, req)
	return err
}

func (c *Client) PowerStatus(ctx context.Context) (power.Snapshot, error) {
	if c == nil || c.transport == nil {
		return power.Snapshot{}, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionPowerStatus}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return power.Snapshot{}, err
	}
	if r.PowerSnapshot == nil {
		return power.Snapshot{}, errors.New("service response has no power snapshot")
	}
	return *r.PowerSnapshot, nil
}

func (c *Client) SetPower(ctx context.Context, req power.SetRequest) (power.Device, error) {
	if c == nil || c.transport == nil {
		return power.Device{}, ErrUnavailable
	}
	wire := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionPowerSet, PowerRequest: &req}
	r, err := c.callRequest(ctx, wire)
	if err != nil {
		return power.Device{}, err
	}
	if r.PowerDevice == nil {
		return power.Device{}, errors.New("service response has no power device")
	}
	return *r.PowerDevice, nil
}

func (c *Client) RestorePower(ctx context.Context, id gpu.Identity) error {
	if c == nil || c.transport == nil {
		return ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionPowerRestore, PowerIdentity: id}
	_, err := c.callRequest(ctx, req)
	return err
}

func (c *Client) PowerEnergy(ctx context.Context, id gpu.Identity) (uint64, error) {
	if c == nil || c.transport == nil {
		return 0, ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionPowerEnergy, PowerIdentity: id}
	r, err := c.callRequest(ctx, req)
	if err != nil {
		return 0, err
	}
	return r.PowerEnergyMiliJ, nil
}

func (c *Client) SetPowerAutomatic(ctx context.Context, enabled bool) error {
	if c == nil || c.transport == nil {
		return ErrUnavailable
	}
	req := Request{Version: ProtocolVersion, ID: fmt.Sprintf("%d", c.sequence.Add(1)), Action: ActionPowerAutomatic, PowerAutomatic: &enabled}
	_, err := c.callRequest(ctx, req)
	return err
}
