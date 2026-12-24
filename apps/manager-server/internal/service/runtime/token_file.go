package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// BoundedFileRuntimeTokenSource reads a Runtime Supervisor transport token from
// a verified regular file without following symlinks, blocking on FIFOs/devices
// (or FIFO parent directories), or reading beyond maxRuntimeTokenBytes.
type BoundedFileRuntimeTokenSource struct {
	path string
}

// NewBoundedFileRuntimeTokenSource returns a RuntimeTokenSource backed by
// bounded regular-file reads at path.
func NewBoundedFileRuntimeTokenSource(path string) *BoundedFileRuntimeTokenSource {
	return &BoundedFileRuntimeTokenSource{path: strings.TrimSpace(path)}
}

func (s *BoundedFileRuntimeTokenSource) Token(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.path == "" {
		return "", errors.New("Runtime transport token path is empty")
	}
	data, err := readBoundedRegularTokenFile(s.path)
	if err != nil {
		return "", fmt.Errorf("read Runtime transport token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("Runtime transport token file is empty")
	}
	return token, nil
}
