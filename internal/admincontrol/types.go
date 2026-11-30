// Package admincontrol defines the additive local admin message shape.
package admincontrol

import (
	"encoding/json"

	"github.com/packstring/packstring/internal/adminapi"
)

const ProtocolVersion = 1

type Request struct {
	Version        int    `json:"version"`
	ID             string `json:"id"`
	Action         string `json:"action"`
	AdminLabel     string `json:"adminLabel,omitempty"`
	AdminCSR       []byte `json:"adminCsr,omitempty"`
	AdminPublicKey []byte `json:"adminPublicKey,omitempty"`
	AdminDeviceID  string `json:"adminDeviceId,omitempty"`
	// AdminScope is the scope "admin-scope" gives AdminDeviceID.
	AdminScope string `json:"adminScope,omitempty"`
}

type Response struct {
	Version            int               `json:"version"`
	ID                 string            `json:"id"`
	OK                 bool              `json:"ok"`
	Error              string            `json:"error,omitempty"`
	AdminCertificate   []byte            `json:"adminCertificate,omitempty"`
	AdminCACertificate []byte            `json:"adminCaCertificate,omitempty"`
	AdminFingerprint   string            `json:"adminFingerprint,omitempty"`
	AdminDevice        *adminapi.Device  `json:"adminDevice,omitempty"`
	AdminDevices       []adminapi.Device `json:"adminDevices,omitempty"`
	// AdminHostID comes with an enrolment so a client can file the
	// credentials under the host without a second request.
	AdminHostID string `json:"adminHostId,omitempty"`
	// HostContract answers "host-contract": the running agent's snapshots.
	HostContract json.RawMessage `json:"hostContract,omitempty"`
}
