//go:build !linux

package agentruntime

import (
	"context"
	"errors"

	"github.com/packstring/packstring/internal/hostagent"
	"github.com/packstring/packstring/internal/logstore"
)

type Config struct {
	LlamaSwapURL, LlamaSwapConfig, AdminListen, StateDir, ControlSocket, AgentVersion, InferenceURL string
}

const DefaultControlSocket = ""

type Runtime struct{}

func New(Config) (*Runtime, error) {
	return nil, errors.New("packstring-agent is supported on Linux only")
}
func NewAgent(Config) (*hostagent.Agent, *logstore.Store, error) {
	return nil, nil, errors.New("packstring-agent is supported on Linux only")
}
func (*Runtime) Serve(context.Context) error {
	return errors.New("packstring-agent is supported on Linux only")
}
func (*Runtime) Close() {}
