package credentialstore

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
)

func loadLegacy(ctx context.Context, where Location) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", ErrUnavailable
	}
	out, err := exec.CommandContext(ctx, "security", "find-generic-password", "-s", where.Service, "-a", where.Account, "-w").Output()
	if err != nil {
		return "", ErrUnavailable
	}
	value := strings.TrimSuffix(string(out), "\n")
	if value == "" {
		return "", ErrUnavailable
	}
	return value, nil
}

func deleteLegacy(ctx context.Context, where Location) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	out, err := exec.CommandContext(ctx, "security", "delete-generic-password", "-s", where.Service, "-a", where.Account).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "could not be found") {
		return errors.New("无法删除钥匙串凭据")
	}
	return nil
}
