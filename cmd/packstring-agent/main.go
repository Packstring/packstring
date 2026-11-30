package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/admincontrol"
	"github.com/packstring/packstring/internal/agentruntime"
	"gopkg.in/yaml.v3"
)

var agentVersion = "dev"

const defaultConfigPath = "/etc/packstring-agent/agent.yaml"

type fileConfig struct {
	LlamaSwapURL    string `yaml:"llamaSwapURL"`
	LlamaSwapConfig string `yaml:"llamaSwapConfig"`
	AdminListen     string `yaml:"adminListen"`
	StateDir        string `yaml:"stateDir"`
	ControlSocket   string `yaml:"controlSocket"`
	InferenceURL    string `yaml:"inferenceURL"`
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, input io.Reader, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: packstring-agent {serve|enroll|devices|grant|revoke|status|version}")
	}
	switch args[0] {
	case "version":
		if len(args) != 1 {
			return errors.New("version takes no arguments")
		}
		_, err := fmt.Fprintln(output, agentVersion)
		return err
	case "serve":
		return runServe(args[1:])
	case "enroll":
		return runEnroll(args[1:], input, output)
	case "devices":
		return runDevices(args[1:], output)
	case "revoke":
		return runRevoke(args[1:], output)
	case "grant":
		return runGrant(args[1:], output)
	case "status":
		return runStatus(args[1:], output)
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func runServe(args []string) error {
	cfg, err := parseConfigFlags("serve", args, true)
	if err != nil {
		return err
	}
	cfg.AgentVersion = agentVersion
	runtime, err := agentruntime.New(cfg)
	if err != nil {
		return err
	}
	defer runtime.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runtime.Serve(ctx)
}

func runEnroll(args []string, input io.Reader, output io.Writer) error {
	fs := flag.NewFlagSet("enroll", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	label := fs.String("label", "", "device label")
	socket := fs.String("socket", agentruntime.DefaultControlSocket, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := adminapi.ValidateLabel(*label); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(input, 1<<20))
	if err != nil {
		return fmt.Errorf("read enrollment key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return errors.New("enrollment input is not PEM")
	}
	request := admincontrol.Request{Version: admincontrol.ProtocolVersion, ID: "cli", Action: "admin-enroll", AdminLabel: *label}
	switch block.Type {
	case "CERTIFICATE REQUEST", "NEW CERTIFICATE REQUEST":
		request.AdminCSR = block.Bytes
	case "PUBLIC KEY":
		if _, err := x509.ParsePKIXPublicKey(block.Bytes); err != nil {
			return fmt.Errorf("parse public key: %w", err)
		}
		request.AdminPublicKey = block.Bytes
	default:
		return fmt.Errorf("unsupported enrollment PEM type %q", block.Type)
	}
	response, err := (admincontrol.Client{Socket: *socket}).Call(context.Background(), request)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(response)
}

func runDevices(args []string, output io.Writer) error {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", agentruntime.DefaultControlSocket, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	response, err := (admincontrol.Client{Socket: *socket}).Call(context.Background(), admincontrol.Request{Version: admincontrol.ProtocolVersion, ID: "cli", Action: "admin-devices"})
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(response.AdminDevices)
}

func runRevoke(args []string, output io.Writer) error {
	fs := flag.NewFlagSet("revoke", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", agentruntime.DefaultControlSocket, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return errors.New("revoke needs a device ID")
	}
	response, err := (admincontrol.Client{Socket: *socket}).Call(context.Background(), admincontrol.Request{Version: admincontrol.ProtocolVersion, ID: "cli", Action: "admin-revoke", AdminDeviceID: fs.Arg(0)})
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(response)
}

// runGrant sets a paired device's scope: "control" lets it load, unload and
// swap models; "view" takes that away again.
func runGrant(args []string, output io.Writer) error {
	fs := flag.NewFlagSet("grant", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", agentruntime.DefaultControlSocket, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 || strings.TrimSpace(fs.Arg(0)) == "" {
		return errors.New("usage: packstring-agent grant <device-id> {view|control}")
	}
	if !adminapi.ValidScope(fs.Arg(1)) {
		return fmt.Errorf("scope must be %q or %q", adminapi.ScopeView, adminapi.ScopeControl)
	}
	response, err := (admincontrol.Client{Socket: *socket}).Call(context.Background(), admincontrol.Request{Version: admincontrol.ProtocolVersion, ID: "cli", Action: "admin-scope", AdminDeviceID: fs.Arg(0), AdminScope: fs.Arg(1)})
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(response.AdminDevice)
}

// runStatus asks the running agent for its snapshots over the control
// socket, so it never writes into the agent's state as another user.
func runStatus(args []string, output io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", agentruntime.DefaultControlSocket, "control socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("status takes no arguments")
	}
	response, err := (admincontrol.Client{Socket: *socket}).Call(context.Background(), admincontrol.Request{Version: admincontrol.ProtocolVersion, ID: "cli", Action: "host-contract"})
	if err != nil {
		return fmt.Errorf("ask the running agent (is packstring-agent.service running?): %w", err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, response.HostContract, "", "  "); err != nil {
		return err
	}
	pretty.WriteByte('\n')
	_, err = output.Write(pretty.Bytes())
	return err
}

func parseConfigFlags(name string, args []string, includeSocket bool) (agentruntime.Config, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", defaultConfigPath, "agent YAML config")
	llamaURL := fs.String("llama-swap-url", "", "llama-swap base URL")
	llamaConfig := fs.String("llama-swap-config", "", "llama-swap config path")
	adminListen := fs.String("admin-listen", "", "admin HTTPS listen address")
	stateDir := fs.String("state-dir", "", "agent state directory")
	inferenceURL := fs.String("inference-url", "", "OpenAI-compatible base URL to advertise (private IPv4 only)")
	socket := ""
	if includeSocket {
		fs.StringVar(&socket, "control-socket", "", "control socket")
	}
	if err := fs.Parse(args); err != nil {
		return agentruntime.Config{}, err
	}
	if fs.NArg() != 0 {
		return agentruntime.Config{}, fmt.Errorf("%s has unexpected arguments: %s", name, strings.Join(fs.Args(), " "))
	}
	cfg := agentruntime.Config{LlamaSwapURL: *llamaURL, LlamaSwapConfig: *llamaConfig, AdminListen: *adminListen, StateDir: *stateDir, ControlSocket: socket, InferenceURL: *inferenceURL}
	if *configPath == "" {
		return cfg, errors.New("config path is empty")
	}
	data, err := os.ReadFile(filepath.Clean(*configPath))
	if err == nil {
		var file fileConfig
		if err := yaml.Unmarshal(data, &file); err != nil {
			return cfg, fmt.Errorf("read agent config: %w", err)
		}
		if cfg.LlamaSwapURL == "" {
			cfg.LlamaSwapURL = file.LlamaSwapURL
		}
		if cfg.LlamaSwapConfig == "" {
			cfg.LlamaSwapConfig = file.LlamaSwapConfig
		}
		if cfg.AdminListen == "" {
			cfg.AdminListen = file.AdminListen
		}
		if cfg.StateDir == "" {
			cfg.StateDir = file.StateDir
		}
		if cfg.ControlSocket == "" {
			cfg.ControlSocket = file.ControlSocket
		}
		if cfg.InferenceURL == "" {
			cfg.InferenceURL = file.InferenceURL
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return cfg, err
	}
	return cfg, nil
}
