//go:build !darwin || !cgo

package credentialstore

import "context"

func localKey(context.Context, bool) ([]byte, error) {
	return nil, ErrUnavailable
}
