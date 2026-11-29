//go:build !linux

package admincontrol

import (
	"context"
	"encoding/json"
	"errors"
)

type Server struct{}

func NewServer(string, any, int) (*Server, error) {
	return nil, errors.New("Linux control socket is not supported on this OS")
}
func (s *Server) Listen() error {
	return errors.New("Linux control socket is not supported on this OS")
}
func (s *Server) Serve(context.Context) error {
	return errors.New("Linux control socket is not supported on this OS")
}
func (s *Server) Close() error                                    { return nil }
func (s *Server) SetHost(string, func() (json.RawMessage, error)) {}

type Client struct{ Socket string }

func (c Client) Call(context.Context, Request) (Response, error) {
	return Response{}, errors.New("Linux control socket is not supported on this OS")
}
