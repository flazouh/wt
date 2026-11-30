//go:build !darwin

package gitwt

import (
	"errors"
	"io/fs"
)

func clone(_, _ string) error { return errors.ErrUnsupported }

func cloneable(fs.FileInfo) bool { return false }
