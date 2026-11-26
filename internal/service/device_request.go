package service

import (
	"errors"
	"strings"
)

func validateDeviceRequest(binary string) error {
	if !isAbsWindows(binary) {
		return errors.New("device probe needs an absolute llama-server.exe path")
	}
	base := binary[strings.LastIndexAny(binary, `\/`)+1:]
	if !strings.EqualFold(base, "llama-server.exe") {
		return errors.New("device probe only allows llama-server.exe")
	}
	return nil
}
