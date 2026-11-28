package server

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"remoterun/internal/wire"
)

var errOutsideRoot = errors.New("path is outside the configured root")

// resolvePath makes raw absolute and enforces settings.root.
func (s *Server) resolvePath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("path is required")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	root := s.cfg.Settings.Root
	if root == "" {
		return abs, nil
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return "", errOutsideRoot
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errOutsideRoot
	}
	return abs, nil
}

func pathError(err error) *wire.Error {
	switch {
	case errors.Is(err, errOutsideRoot):
		return wire.NewError(wire.CodePermissionDenied, "%v", err)
	case errors.Is(err, fs.ErrNotExist):
		return wire.NewError(wire.CodeNotFound, "%v", err)
	case errors.Is(err, fs.ErrPermission):
		return wire.NewError(wire.CodePermissionDenied, "%v", err)
	default:
		return wire.NewError(wire.CodeInternal, "%v", err)
	}
}
