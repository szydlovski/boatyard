// Package settings is what code shared by Boatyard and Boatyard Bridge needs
// from their databases: named values, sealed at rest.
package settings

import (
	"context"
	"errors"
)

// ErrNotFound says that a value was never set.
var ErrNotFound = errors.New("not found")

// Store keeps named values.
type Store interface {
	Setting(ctx context.Context, key string) ([]byte, error)
	SetSetting(ctx context.Context, key string, value []byte) error // nil deletes
}
